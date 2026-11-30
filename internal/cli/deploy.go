package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// deployInfo is a deploy as the API shows it, with the deploy check.
type deployInfo struct {
	ID          string       `json:"id"`
	Version     string       `json:"version"`
	Kind        string       `json:"kind"`
	Environment string       `json:"environment"`
	CommitSha   string       `json:"commitSha"`
	Check       *deployCheck `json:"check"`
}

// deployCheck is the verdict on a deploy: pending until it has run, then
// healthy, regressed, no_data or skipped.
type deployCheck struct {
	Status    string        `json:"status"`
	CheckedAt string        `json:"checked_at"`
	Summary   *checkSummary `json:"summary"`
	URL       string        `json:"url"`
}

type checkSummary struct {
	ErrorsBefore float64 `json:"errors_before_per_minute"`
	ErrorsAfter  float64 `json:"errors_after_per_minute"`
	NewPatterns  int     `json:"new_patterns"`
	NewIssues    int     `json:"new_issues"`
}

// commitShaPattern is what the API takes as a commit.
var commitShaPattern = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)

// ciCommitVariables are where CI systems put the commit being built, in the
// order they are read: GitHub Actions, GitLab, Bitbucket, CircleCI, Vercel.
var ciCommitVariables = []string{"GITHUB_SHA", "CI_COMMIT_SHA", "BITBUCKET_COMMIT", "CIRCLE_SHA1", "VERCEL_GIT_COMMIT_SHA"}

func (a *App) deploy(ctx context.Context, g globals, args []string) error {
	fs := newFlags("deploy", &g)
	named := fs.String("source", "", "")
	version := fs.String("version", "", "")
	sha := fs.String("sha", "", "")
	environment := fs.String("env", "", "")
	description := fs.String("description", "", "")
	rollback := fs.Bool("rollback", false, "")
	wait := fs.Bool("wait", false, "")
	timeoutText := fs.String("timeout", "20m", "")
	asJSON := fs.Bool("json", false, "")

	if _, done, err := a.parse(fs, &g, args, 0); done || err != nil {
		return err
	}

	timeout, err := parseDuration(*timeoutText)
	if err != nil {
		return usageError("deploy", "--timeout: %v", err)
	}

	commit, err := a.commitSHA(ctx, *sha)
	if err != nil {
		return err
	}

	name := strings.TrimSpace(*version)
	if name == "" {
		if commit == "" {
			return usageError("deploy", "pass --version: there's no commit (--sha, a CI variable or git) to name the deploy after")
		}

		name = commit[:7]
	}

	s, err := a.session(g)
	if err != nil {
		return err
	}

	c, err := s.client(a)
	if err != nil {
		return err
	}

	if err := c.mayWrite("deploys:write"); err != nil {
		return err
	}

	source, _, err := a.resolveSource(ctx, c, "deploy", *named, nil)
	if err != nil {
		return err
	}

	body := map[string]any{"version": name}

	if commit != "" {
		body["commit_sha"] = commit
	}

	if *environment != "" {
		body["environment"] = *environment
	}

	if *description != "" {
		body["description"] = *description
	}

	if *rollback {
		body["kind"] = "rollback"
	}

	var created data[json.RawMessage]

	err = c.call(ctx, http.MethodPost, "/sources/"+url.PathEscape(source.ID)+"/deploys", nil, body, &created)
	if err != nil {
		return notFound(c.explain(err, "deploys:write"), source)
	}

	var recorded deployInfo
	if err := json.Unmarshal(created.Data, &recorded); err != nil || recorded.ID == "" {
		return failure("the deploy was recorded, but the answer doesn't say which it is")
	}

	what := "deploy"
	if *rollback {
		what = "rollback"
	}

	label := name
	if commit != "" && !strings.HasPrefix(commit, strings.ToLower(name)) {
		label += " (" + commit[:7] + ")"
	}

	if !*wait {
		if *asJSON {
			return writeCompactJSON(a.Stdout, created.Data)
		}

		fmt.Fprintf(a.Stdout, "Recorded %s %s of %s.\n", what, label, source.label())

		if recorded.Check != nil && recorded.Check.URL != "" {
			fmt.Fprintf(a.Stdout, "Its check: %s\n", recorded.Check.URL)
		}

		return nil
	}

	a.notice("Recorded %s %s of %s. Waiting up to %s for the deploy check.", what, label, source.label(), timeout)

	final, raw, err := a.waitForCheck(ctx, c, source.ID, recorded.ID, timeout)
	if err != nil {
		return err
	}

	if final.Check == nil {
		a.notice("tailcove: %s doesn't run deploy checks yet, so there's nothing to wait for.", webBase(s.api))

		if *asJSON {
			return writeCompactJSON(a.Stdout, raw)
		}

		return nil
	}

	if *asJSON {
		if err := writeCompactJSON(a.Stdout, raw); err != nil {
			return err
		}
	} else {
		a.printVerdict(final.Check)
	}

	switch final.Check.Status {
	case "regressed":
		return quietFailure()
	case "healthy", "no_data", "skipped":
		return nil
	}

	a.notice("tailcove: the check says %q, which this version of tailcove doesn't know; it isn't treated as a regression.", final.Check.Status)

	return nil
}

// waitForCheck polls the deploy until its check is no longer pending, or the
// timeout passes. A deploy without a check (a Tailcove that doesn't run them
// yet) comes back with a nil Check.
func (a *App) waitForCheck(ctx context.Context, c *client, sourceID, deployID string, timeout time.Duration) (deployInfo, json.RawMessage, error) {
	path := "/sources/" + url.PathEscape(sourceID) + "/deploys/" + url.PathEscape(deployID)
	started := a.Now()
	deadline := started.Add(timeout)
	lastWord := started
	checkURL := ""

	for {
		var got data[json.RawMessage]

		err := c.call(ctx, http.MethodGet, path, nil, nil, &got)
		pause := a.timing.deployPoll

		var refused *apiError

		switch {
		case err == nil:
			var info deployInfo
			if json.Unmarshal(got.Data, &info) != nil {
				return deployInfo{}, nil, failure("the answer about deploy %s isn't what tailcove expects", deployID)
			}

			if info.Check == nil || info.Check.Status != "pending" {
				return info, got.Data, nil
			}

			checkURL = firstNonEmpty(info.Check.URL, checkURL)
		case errors.As(err, &refused) && refused.status == http.StatusNotFound:
			// The deploy was just made, so the page that shows one is what's missing.
			return deployInfo{ID: deployID}, json.RawMessage(`{"id":` + string(mustJSON(deployID)) + `}`), nil
		case errors.As(err, &refused) && (refused.cause != nil || refused.status >= 500 || refused.status == http.StatusTooManyRequests):
			// call has already tried again; a CI gate keeps waiting until its
			// timeout, and never asks again before a Retry-After.
			a.notice("tailcove: %s; still waiting", refused.retryReason())

			pause = max(pause, refused.retryAfter)
		default:
			return deployInfo{}, nil, c.explain(err, "deploys:read")
		}

		now := a.Now()
		if !now.Before(deadline) {
			text := fmt.Sprintf("the deploy check didn't finish within %s", timeout)
			if checkURL != "" {
				text += "; it will show at " + checkURL
			}

			return deployInfo{}, nil, failure("%s", text)
		}

		if now.Sub(lastWord) >= 2*time.Minute {
			a.notice("Still waiting for the deploy check (%s so far).", now.Sub(started).Round(time.Second))

			lastWord = now
		}

		if err := a.Sleep(ctx, min(pause, deadline.Sub(now))); err != nil {
			return deployInfo{}, nil, err
		}
	}
}

func (a *App) printVerdict(check *deployCheck) {
	verdicts := map[string]string{
		"healthy":   "healthy",
		"regressed": "regressed",
		"no_data":   "no data (nothing to compare the deploy against)",
		"skipped":   "skipped",
	}

	fmt.Fprintf(a.Stdout, "Deploy check: %s\n", orDefault(verdicts[check.Status], check.Status))

	if summary := check.Summary; summary != nil {
		fmt.Fprintf(a.Stdout, "  Errors per minute: %s before, %s after\n", decimal(summary.ErrorsBefore), decimal(summary.ErrorsAfter))
		fmt.Fprintf(a.Stdout, "  New patterns: %d, new issues: %d\n", summary.NewPatterns, summary.NewIssues)
	}

	if check.URL != "" {
		fmt.Fprintf(a.Stdout, "  Report: %s\n", check.URL)
	}
}

// commitSHA is the commit being deployed: --sha, a CI system's variable, or
// the checkout's HEAD. A CI variable that isn't a sha is skipped with a word.
func (a *App) commitSHA(ctx context.Context, given string) (string, error) {
	if given = strings.TrimSpace(given); given != "" {
		if !commitShaPattern.MatchString(given) {
			return "", usageError("deploy", "--sha %q isn't a commit sha (7 to 64 hex characters)", given)
		}

		return strings.ToLower(given), nil
	}

	for _, name := range ciCommitVariables {
		value := strings.TrimSpace(a.Getenv(name))
		if value == "" {
			continue
		}

		if commitShaPattern.MatchString(value) {
			return strings.ToLower(value), nil
		}

		a.notice("tailcove: %s isn't a commit sha, so it's not used", name)
	}

	if a.Git == nil {
		return "", nil
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	head, err := a.Git(ctx, a.Dir, "rev-parse", "HEAD")
	if err != nil || !commitShaPattern.MatchString(head) {
		return "", nil
	}

	return strings.ToLower(head), nil
}

// decimal shows a rate with at most two decimals and no trailing zeros.
func decimal(value float64) string {
	rounded := math.Round(value*100) / 100
	if rounded == 0 {
		return "0"
	}

	return strconv.FormatFloat(rounded, 'f', -1, 64)
}
