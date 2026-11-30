package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"
)

// deviceGrant is the answer to POST /cli/device (RFC 8628, section 3.2).
type deviceGrant struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

// grantedToken is the answer to POST /cli/token once the login is approved.
type grantedToken struct {
	Token     string   `json:"token"`
	TokenType string   `json:"token_type"`
	Abilities []string `json:"abilities"`
	Team      *Named   `json:"team"`
	User      *Named   `json:"user"`
}

// slowDownStep is how much longer every later poll waits after a slow_down
// (RFC 8628, section 3.5).
const slowDownStep = 5 * time.Second

func (a *App) login(ctx context.Context, g globals, args []string) error {
	fs := newFlags("login", &g)
	noBrowser := fs.Bool("no-browser", false, "")

	if _, done, err := a.parse(fs, &g, args, 0); done || err != nil {
		return err
	}

	s, err := a.session(g)
	if err != nil {
		return err
	}

	if s.cfgErr != nil {
		return failure("%v", s.cfgErr)
	}

	c := a.newClient(s.api, "", "")

	var started struct {
		deviceGrant
		Data *deviceGrant `json:"data"`
	}

	if err := c.call(ctx, http.MethodPost, "/cli/device", nil, map[string]string{"device_name": a.hostname()}, &started); err != nil {
		var refused *apiError
		if errors.As(err, &refused) && (refused.status == http.StatusNotFound || refused.status == http.StatusMethodNotAllowed) {
			return failure("%s doesn't offer logging in from the command line yet: make a token under Settings, API tokens and set TAILCOVE_API_TOKEN", webBase(s.api))
		}

		return err
	}

	grant := started.deviceGrant
	if started.Data != nil {
		grant = *started.Data
	}

	if grant.DeviceCode == "" || grant.UserCode == "" || !isWebPage(grant.VerificationURI) {
		return failure("the answer from %s isn't a login code tailcove understands", webBase(s.api))
	}

	page := grant.VerificationURI
	if isWebPage(grant.VerificationURIComplete) {
		page = grant.VerificationURIComplete
	}

	a.notice("To log in, open this page and check that it shows the same code:\n\n    %s\n    Code: %s\n", page, grant.UserCode)

	switch {
	case *noBrowser || a.OpenURL == nil:
	case a.OpenURL(page) != nil:
		a.notice("(No browser could be opened here; open the page yourself, on any device.)")
	default:
		a.notice("Opening it in your browser.")
	}

	a.notice("Waiting for you to approve it (Ctrl-C to stop).")

	token, err := a.pollForToken(ctx, c, grant)
	if err != nil {
		return err
	}

	cfg := s.cfg
	cfg.API, cfg.Token, cfg.Team, cfg.User, cfg.Abilities = s.api, token.Token, token.Team, token.User, token.Abilities

	if err := saveConfig(s.cfgPath, cfg); err != nil {
		return failure("logged in, but couldn't save the token: %v", err)
	}

	who := "Logged in"
	if token.Team != nil && token.Team.Name != "" {
		who += " to " + token.Team.Name
	}

	if token.User != nil && token.User.Name != "" {
		who += " as " + token.User.Name
	}

	fmt.Fprintf(a.Stdout, "%s. The token is saved in %s.\n", who, s.cfgPath)

	if a.Getenv("TAILCOVE_API_TOKEN") != "" {
		a.notice("TAILCOVE_API_TOKEN is set, and is used instead of this login until you unset it.")
	}

	return nil
}

// pollForToken asks for the token every interval until the login is approved,
// denied or expired. A slow_down (400, or a 429 when the endpoint throttles)
// makes every later wait 5 seconds longer, or as long as the interval it names,
// and the next poll never comes before its Retry-After. An answer that doesn't
// come is retried quietly until the code expires.
func (a *App) pollForToken(ctx context.Context, c *client, grant deviceGrant) (grantedToken, error) {
	interval := time.Duration(grant.Interval) * time.Second
	if interval < time.Second {
		interval = 5 * time.Second
	}

	lifetime := time.Duration(grant.ExpiresIn) * time.Second
	if lifetime <= 0 {
		lifetime = 10 * time.Minute
	}

	deadline := a.Now().Add(lifetime)
	wait := interval
	warned := false

	for {
		if err := a.Sleep(ctx, wait); err != nil {
			return grantedToken{}, err
		}

		if a.Now().After(deadline) {
			return grantedToken{}, failure("the code expired before it was approved: run tailcove login again")
		}

		wait = interval

		var answer struct {
			grantedToken
			Data *grantedToken `json:"data"`
		}

		err := c.do(ctx, http.MethodPost, "/cli/token", nil, mustJSON(map[string]string{"device_code": grant.DeviceCode}), "application/json", nil, &answer)
		if err == nil {
			token := answer.grantedToken
			if answer.Data != nil {
				token = *answer.Data
			}

			if token.Token == "" {
				return grantedToken{}, failure("the login was approved, but the answer holds no token")
			}

			return token, nil
		}

		var refused *apiError
		if !errors.As(err, &refused) {
			return grantedToken{}, err
		}

		switch {
		case refused.code == "authorization_pending":
		case refused.code == "slow_down" || refused.status == http.StatusTooManyRequests:
			interval = max(interval+slowDownStep, refused.interval)
			wait = max(interval, refused.retryAfter)
		case refused.code == "access_denied":
			return grantedToken{}, failure("the login was denied on the activation page")
		case refused.code == "expired_token":
			return grantedToken{}, failure("the code expired (or was already used): run tailcove login again")
		case refused.cause != nil || refused.status >= 500:
			if !warned {
				a.notice("tailcove: %s; still trying until the code expires", refused.retryReason())

				warned = true
			}
		default:
			return grantedToken{}, err
		}
	}
}

func (a *App) logout(_ context.Context, g globals, args []string) error {
	fs := newFlags("logout", &g)

	if _, done, err := a.parse(fs, &g, args, 0); done || err != nil {
		return err
	}

	s, err := a.session(g)
	if err != nil {
		return err
	}

	if s.cfgErr != nil || s.cfg.Token == "" {
		fmt.Fprintln(a.Stdout, "You're not logged in on this machine.")

		return nil
	}

	api := s.savedAPI()
	cfg := s.cfg
	cfg.Token, cfg.Team, cfg.User, cfg.Abilities = "", nil, nil, nil

	// Another Tailcove's address is kept, so the next login goes there again.
	if api == defaultAPI {
		err = os.Remove(s.cfgPath)
	} else {
		err = saveConfig(s.cfgPath, cfg)
	}

	if err != nil {
		return failure("couldn't forget the token: %v", err)
	}

	fmt.Fprintf(a.Stdout, "Logged out. The token is no longer saved here, but it works until you revoke it at %s/settings/api-tokens.\n", webBase(api))

	return nil
}

func (a *App) whoami(ctx context.Context, g globals, args []string) error {
	fs := newFlags("whoami", &g)

	if _, done, err := a.parse(fs, &g, args, 0); done || err != nil {
		return err
	}

	s, err := a.session(g)
	if err != nil {
		return err
	}

	c, err := s.client(a)
	if err != nil {
		return err
	}

	if s.tokenFrom == "config" {
		fmt.Fprintf(a.Stdout, "Team: %s\nUser: %s\n", describe(s.cfg.Team), describe(s.cfg.User))

		if s.readOnly() {
			fmt.Fprintln(a.Stdout, "Role: read-only (this login can't make sources, record deploys or upload source maps)")
		}
	} else {
		fmt.Fprintf(a.Stdout, "Token: from %s\n", s.tokenFrom)
	}

	fmt.Fprintf(a.Stdout, "Tailcove: %s\n", webBase(s.api))

	var listed data[[]sourceInfo]

	err = c.call(ctx, http.MethodGet, "/sources", nil, nil, &listed)

	var refused *apiError

	switch {
	case err == nil:
		fmt.Fprintf(a.Stdout, "The token works and sees %s.\n", plural(len(listed.Data), "source"))
	case errors.As(err, &refused) && refused.status == http.StatusForbidden:
		fmt.Fprintln(a.Stdout, "The token works, but may not list sources.")
	default:
		return err
	}

	return nil
}

func describe(named *Named) string {
	if named == nil {
		return "unknown"
	}

	if named.ID == "" {
		return named.Name
	}

	return fmt.Sprintf("%s (%s)", named.Name, named.ID)
}

func isWebPage(page string) bool {
	u, err := url.Parse(page)

	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}
