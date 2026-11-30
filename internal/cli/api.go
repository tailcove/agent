package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const defaultAPI = "https://tailcove.dev/api/v1"

// maxAnswer bounds what is read of one answer: a page of 500 lines of at most
// 64 KiB each, with room to spare.
const maxAnswer = 64 << 20

func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		// A redirect means the address is not the API's (http to https, a www
		// host): say so rather than follow it with the token or turn a POST into
		// a GET.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// normalizeAPI turns what was given as the API (https://tailcove.dev,
// https://tailcove.dev/api/v1/, http://localhost) into the base its endpoints
// hang off: /api/v1 added to a bare host, no trailing slash.
func normalizeAPI(raw string) (string, error) {
	u, err := parseServiceURL(raw)
	if err != nil {
		return "", err
	}

	if strings.Trim(u.Path, "/") == "" {
		u.Path = "/api/v1"
	}

	u.Path = strings.TrimRight(u.Path, "/")

	return u.String(), nil
}

// normalizeIngest is the same for an ingest endpoint: a bare host gets
// /api/v1/logs, a full URL is kept.
func normalizeIngest(raw string) (string, error) {
	u, err := parseServiceURL(raw)
	if err != nil {
		return "", err
	}

	if strings.Trim(u.Path, "/") == "" {
		u.Path = "/api/v1/logs"
	}

	return u.String(), nil
}

// parseServiceURL accepts an http or https address. Plain http only reaches
// this machine (localhost, a .localhost or .test name, a loopback address):
// anywhere else a token would cross the network unencrypted.
func parseServiceURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)

	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("%q isn't an http or https address", raw)
	}

	if u.User != nil {
		return nil, fmt.Errorf("%q has a user name or password in it; leave it out", u.Redacted())
	}

	if u.Scheme == "http" && !isLocalHost(u.Hostname()) {
		return nil, fmt.Errorf("refusing plain http to %s: the token would cross the network unencrypted, use https", u.Host)
	}

	u.RawQuery, u.Fragment, u.RawFragment = "", "", ""

	return u, nil
}

func isLocalHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))

	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".test") {
		return true
	}

	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}

// webBase is the site that goes with an API base: https://tailcove.dev for
// https://tailcove.dev/api/v1. Live tail, settings and report links hang off it.
func webBase(api string) string {
	u, err := url.Parse(api)
	if err != nil {
		return strings.TrimSuffix(api, "/api/v1")
	}

	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/api/v1")

	return strings.TrimRight(u.String(), "/")
}

// ingestEndpoint is where lines go for an API base: Tailcove's own ingest host
// for tailcove.dev, the same host for any other Tailcove (one app serves both).
func ingestEndpoint(api string) string {
	u, err := url.Parse(api)
	if err == nil && (u.Hostname() == "tailcove.dev" || u.Hostname() == "www.tailcove.dev") {
		return "https://ingest.tailcove.dev/api/v1/logs"
	}

	return webBase(api) + "/api/v1/logs"
}

// session is what a command knows about where to send requests and with which
// token, from the flags, the environment and the saved login, in that order.
type session struct {
	api       string
	token     string
	tokenFrom string // "--token", "TAILCOVE_API_TOKEN" or "config"

	cfgPath string
	cfgErr  error
	cfg     Config
}

func (a *App) session(g globals) (*session, error) {
	s := &session{}

	s.cfgPath, s.cfgErr = configPath(a.Getenv, a.GOOS, a.HomeDir)
	if s.cfgErr == nil {
		cfg, err := loadConfig(s.cfgPath)
		if err != nil {
			return nil, failure("%v", err)
		}

		s.cfg = cfg
	}

	raw := firstNonEmpty(g.api, a.Getenv("TAILCOVE_API_URL"), s.cfg.API, defaultAPI)

	api, err := normalizeAPI(raw)
	if err != nil {
		return nil, usageError("", "the API address: %v", err)
	}

	s.api = api

	switch {
	case g.token != "":
		s.token, s.tokenFrom = g.token, "--token"
	case a.Getenv("TAILCOVE_API_TOKEN") != "":
		s.token, s.tokenFrom = a.Getenv("TAILCOVE_API_TOKEN"), "TAILCOVE_API_TOKEN"
	case s.cfg.Token != "" && s.savedAPI() == api:
		// The saved token only ever goes to the Tailcove it was made by.
		s.token, s.tokenFrom = s.cfg.Token, "config"
	}

	return s, nil
}

// savedAPI is the API the saved login belongs to.
func (s *session) savedAPI() string {
	if s.cfg.API == "" {
		return defaultAPI
	}

	api, err := normalizeAPI(s.cfg.API)
	if err != nil {
		return s.cfg.API
	}

	return api
}

// client is an API client with the session's token; without one, the error
// says how to get one.
func (s *session) client(a *App) (*client, error) {
	if s.token == "" {
		if s.cfg.Token != "" {
			return nil, failure("the saved login is for %s, not %s: run tailcove login --api %s", webBase(s.savedAPI()), webBase(s.api), webBase(s.api))
		}

		return nil, failure("you're not logged in: run tailcove login (or set TAILCOVE_API_TOKEN)")
	}

	c := a.newClient(s.api, s.token, s.tokenFrom)

	if s.tokenFrom == "config" {
		c.abilities = s.cfg.Abilities
	}

	return c, nil
}

func (a *App) newClient(base, token, tokenFrom string) *client {
	return &client{app: a, base: base, token: token, tokenFrom: tokenFrom}
}

type client struct {
	app       *App
	base      string
	token     string
	tokenFrom string
	abilities []string // the saved login's, when that is the token
}

// apiError is an answer the API refused, or a request that never got one.
type apiError struct {
	status     int
	code       string
	message    string
	details    map[string][]string
	retryAfter time.Duration
	location   string
	tokenFrom  string
	host       string
	interval   time.Duration // the device flow's "interval" in a slow_down
	cause      error         // set when no answer came back
	hint       string        // what the command knows about why, added to the message
	plain      string        // when set, the whole message (a refusal the command explains better)
}

func (e *apiError) Error() string {
	if e.plain != "" {
		return e.plain
	}

	text := e.text()

	if e.hint != "" {
		text += "; " + e.hint
	}

	return text
}

func (e *apiError) text() string {
	if e.cause != nil {
		return fmt.Sprintf("can't reach %s (%v)", e.host, e.cause)
	}

	switch {
	case e.status == http.StatusUnauthorized:
		switch e.tokenFrom {
		case "TAILCOVE_API_TOKEN":
			return "the token in TAILCOVE_API_TOKEN was refused (HTTP 401): check it, or unset it and run tailcove login"
		case "--token":
			return "the token given with --token was refused (HTTP 401): check it, or run tailcove login"
		}

		return "your login no longer works (HTTP 401): run tailcove login"
	case e.status == http.StatusForbidden:
		return fmt.Sprintf("the API refused this (HTTP 403): %s", orDefault(e.message, "the token may not do it"))
	case e.status == http.StatusNotFound:
		return "not found (HTTP 404)"
	case e.status == http.StatusRequestEntityTooLarge:
		return fmt.Sprintf("too large (HTTP 413): %s", orDefault(e.message, "the API takes smaller files"))
	case e.status == http.StatusUnprocessableEntity || e.status == http.StatusBadRequest:
		return e.validationText()
	case e.status == http.StatusTooManyRequests && e.code == "limit_reached":
		return fmt.Sprintf("%s (HTTP 429)", orDefault(e.message, "a limit was reached"))
	case e.status == http.StatusTooManyRequests:
		if e.retryAfter > 0 {
			return fmt.Sprintf("too many requests (HTTP 429): try again in %s", e.retryAfter)
		}

		return "too many requests (HTTP 429): try again in a minute"
	case e.status >= 500:
		return fmt.Sprintf("Tailcove answered HTTP %d: try again in a minute", e.status)
	case e.status >= 300 && e.status < 400:
		return fmt.Sprintf("the API answered with a redirect to %q (HTTP %d): use that address with --api", e.location, e.status)
	}

	return fmt.Sprintf("the API answered HTTP %d: %s", e.status, orDefault(e.message, "no reason given"))
}

// retryReason is why a request is being sent again, without the advice the
// full message gives, for a notice that already says what happens next.
func (e *apiError) retryReason() string {
	switch {
	case e.cause != nil:
		return fmt.Sprintf("can't reach %s (%v)", e.host, e.cause)
	case e.status == http.StatusTooManyRequests:
		return "the API asks to slow down (HTTP 429)"
	case e.status >= 500:
		return fmt.Sprintf("Tailcove answered HTTP %d", e.status)
	}

	return e.text()
}

// validationText is the message and the field messages of a 422, once each.
func (e *apiError) validationText() string {
	fallback := fmt.Sprintf("the API refused the request (HTTP %d)", e.status)
	if e.code != "" {
		fallback = fmt.Sprintf("the API refused the request (HTTP %d: %s)", e.status, e.code)
	}

	parts := []string{orDefault(e.message, fallback)}

	for _, field := range sortedKeys(e.details) {
		for _, message := range e.details[field] {
			if message != e.message {
				parts = append(parts, message)
			}
		}
	}

	return strings.Join(parts, " ")
}

// do sends one request. A 2xx answer is decoded into out (when out isn't nil);
// anything else is an *apiError.
func (c *client) do(ctx context.Context, method, path string, query url.Values, body []byte, contentType string, header http.Header, out any) error {
	target := c.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}

	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}

	request, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return err
	}

	for name, values := range header {
		request.Header[name] = values
	}

	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", c.app.userAgent())

	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}

	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}

	response, err := c.app.HTTP.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		return &apiError{cause: plainNetworkError(err), host: request.URL.Host}
	}

	defer response.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(response.Body, maxAnswer))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		return &apiError{cause: plainNetworkError(err), host: request.URL.Host}
	}

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return c.errorFrom(response, raw)
	}

	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}

	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("the answer from %s isn't what tailcove expects (%v)", request.URL.Host, err)
	}

	return nil
}

func (c *client) errorFrom(response *http.Response, raw []byte) *apiError {
	e := &apiError{
		status:     response.StatusCode,
		retryAfter: parseRetryAfter(response.Header.Get("Retry-After")),
		location:   response.Header.Get("Location"),
		tokenFrom:  c.tokenFrom,
		host:       response.Request.URL.Host,
	}

	// The API's errors are {"error": {"code", "message", "details"}}; the
	// device flow's are OAuth's {"error": "slow_down", "error_description",
	// "interval"}; the ingest endpoint's are {"message": ...}.
	var body struct {
		Error       json.RawMessage `json:"error"`
		Message     string          `json:"message"`
		Description string          `json:"error_description"`
		Interval    int             `json:"interval"`
	}

	if json.Unmarshal(raw, &body) != nil {
		return e
	}

	e.message = body.Message

	if body.Interval > 0 {
		e.interval = time.Duration(min(body.Interval, 3600)) * time.Second
	}

	if len(body.Error) == 0 {
		return e
	}

	var code string
	if json.Unmarshal(body.Error, &code) == nil {
		e.code = code
		e.message = firstNonEmpty(e.message, body.Description)

		return e
	}

	var detailed struct {
		Code    string              `json:"code"`
		Message string              `json:"message"`
		Details map[string][]string `json:"details"`
	}

	if json.Unmarshal(body.Error, &detailed) == nil {
		e.code, e.details = detailed.Code, detailed.Details
		e.message = firstNonEmpty(detailed.Message, e.message)
	}

	return e
}

// call is do with the retries any request can afford: a 429 waits for its
// Retry-After, and a 5xx or a request that got no answer is tried twice more
// after a growing wait. A write carries an Idempotency-Key, which the API uses
// to answer a repeated write with the first answer instead of doing it twice.
func (c *client) call(ctx context.Context, method, path string, query url.Values, body any, out any) error {
	var encoded []byte
	contentType := ""

	if body != nil {
		var err error

		if encoded, err = json.Marshal(body); err != nil {
			return err
		}

		contentType = "application/json"
	}

	var header http.Header
	if method != http.MethodGet {
		header = http.Header{"Idempotency-Key": {idempotencyKey()}}
	}

	for attempt := 1; ; attempt++ {
		err := c.do(ctx, method, path, query, encoded, contentType, header, out)

		var refused *apiError
		if err == nil || !errors.As(err, &refused) {
			return err
		}

		wait, again := c.app.retryWait(refused, attempt)
		if !again {
			return err
		}

		// Every 429 is said, so a wait never looks like a hang; an outage only
		// when the wait is long enough to notice.
		if refused.status == http.StatusTooManyRequests || wait >= 5*time.Second {
			c.app.notice("tailcove: %s; trying again in %s", refused.retryReason(), roundDuration(wait))
		}

		if err := c.app.Sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// retryWait says whether a refused request is worth sending again, and after
// how long.
func (a *App) retryWait(refused *apiError, attempt int) (time.Duration, bool) {
	base := a.timing.retryBase

	switch {
	case refused.status == http.StatusTooManyRequests && refused.code != "limit_reached":
		if attempt > 3 {
			return 0, false
		}

		wait := refused.retryAfter
		if wait <= 0 {
			wait = base << attempt
		}

		// A wait of minutes is a limit to report, not to sit through.
		return wait, wait <= time.Minute
	case refused.cause != nil || refused.status >= 500:
		if attempt >= 3 {
			return 0, false
		}

		return base << (attempt - 1), true
	}

	return 0, false
}

func (a *App) userAgent() string {
	return fmt.Sprintf("tailcove-cli/%s (%s/%s)", a.Version, a.GOOS, runtime.GOARCH)
}

// data is the API's {"data": ...} envelope.
type data[T any] struct {
	Data T `json:"data"`
}

// parseRetryAfter reads the delta-seconds form, at most an hour.
func parseRetryAfter(value string) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || seconds <= 0 {
		return 0
	}

	return time.Duration(min(seconds, 3600)) * time.Second
}

// plainNetworkError drops the method and URL Go puts around a network error:
// the message names the host already.
func plainNetworkError(err error) error {
	var urlError *url.Error
	if errors.As(err, &urlError) {
		return urlError.Err
	}

	return err
}

func idempotencyKey() string {
	var random [16]byte

	_, _ = rand.Read(random[:])

	return "tailcove-cli-" + hex.EncodeToString(random[:])
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}

	return ""
}

func orDefault(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}

	return value
}

func roundDuration(d time.Duration) time.Duration {
	if d >= time.Second {
		return d.Round(time.Second)
	}

	return d.Round(time.Millisecond)
}
