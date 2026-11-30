package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCommitSHAComesFromTheFlagCIOrGit(t *testing.T) {
	cases := []struct {
		name  string
		flag  string
		env   map[string]string
		git   string
		want  string
		err   string
		noted string
	}{
		{name: "the flag", flag: "ABCDEF1234567", env: map[string]string{"GITHUB_SHA": "1111111"}, want: "abcdef1234567"},
		{name: "a flag that isn't a sha", flag: "main", err: "isn't a commit sha"},
		{name: "GitHub before GitLab", env: map[string]string{"GITHUB_SHA": "aaaaaaaaaa", "CI_COMMIT_SHA": "bbbbbbbbbb"}, want: "aaaaaaaaaa"},
		{name: "a CI variable that isn't a sha is skipped", env: map[string]string{"GITHUB_SHA": "refs/heads/main", "CI_COMMIT_SHA": "bbbbbbbbbb"}, want: "bbbbbbbbbb", noted: "GITHUB_SHA isn't a commit sha"},
		{name: "Bitbucket", env: map[string]string{"BITBUCKET_COMMIT": "cccccccccc"}, want: "cccccccccc"},
		{name: "CircleCI", env: map[string]string{"CIRCLE_SHA1": "dddddddddd"}, want: "dddddddddd"},
		{name: "Vercel", env: map[string]string{"VERCEL_GIT_COMMIT_SHA": "eeeeeeeeee"}, want: "eeeeeeeeee"},
		{name: "git", git: "f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0", want: "f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0"},
		{name: "nothing"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)

			for key, value := range tc.env {
				h.setenv(key, value)
			}

			h.app.Git = func(_ context.Context, _ string, args ...string) (string, error) {
				if tc.git == "" || strings.Join(args, " ") != "rev-parse HEAD" {
					return "", errors.New("not a git repository")
				}

				return tc.git, nil
			}

			got, err := h.app.commitSHA(context.Background(), tc.flag)

			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("wanted %q, got %q %v", tc.err, got, err)
				}

				return
			}

			if err != nil || got != tc.want {
				t.Fatalf("got %q %v", got, err)
			}

			if tc.noted != "" {
				mustContain(t, "stderr", h.err.String(), tc.noted)
			}
		})
	}
}

// deployAPI records a deploy of src_1 as dep_1, and answers GET of it with
// checks, one per poll (the last repeats); a nil check is a deploy without one.
func deployAPI(t *testing.T, checks ...map[string]any) *fakeAPI {
	t.Helper()

	api := newFakeAPI(t)

	api.handle("POST /sources/src_1/deploys", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)

		writeJSON(w, http.StatusCreated, map[string]any{"data": map[string]any{
			"id": "dep_1", "sourceId": "src_1", "kind": "deploy", "version": body["version"], "commitSha": body["commit_sha"],
		}})
	})

	if checks != nil {
		answers := make([]http.HandlerFunc, len(checks))

		for i, check := range checks {
			deploy := map[string]any{"id": "dep_1", "sourceId": "src_1", "version": "v1"}
			if check != nil {
				deploy["check"] = check
			}

			answers[i] = func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusOK, map[string]any{"data": deploy})
			}
		}

		api.handle("GET /sources/src_1/deploys/dep_1", scripted(answers...))
	}

	return api
}

func check(status string) map[string]any {
	result := map[string]any{"status": status, "checked_at": nil, "summary": nil, "url": "https://tailcove.dev/sources/src_1/deploys/dep_1"}

	if status != "pending" {
		result["checked_at"] = "2026-11-30T12:20:00Z"
		result["summary"] = map[string]any{"errors_before_per_minute": 0.4, "errors_after_per_minute": 3.125, "new_patterns": 2, "new_issues": 1}
	}

	return result
}

func TestDeployWaitExitsByTheVerdict(t *testing.T) {
	cases := []struct {
		status string
		code   int
		shown  string
	}{
		{status: "healthy", code: exitOK, shown: "Deploy check: healthy"},
		{status: "regressed", code: exitFailure, shown: "Deploy check: regressed"},
		{status: "no_data", code: exitOK, shown: "Deploy check: no data"},
		{status: "skipped", code: exitOK, shown: "Deploy check: skipped"},
		{status: "inconclusive", code: exitOK, shown: "Deploy check: inconclusive"},
	}

	for _, tc := range cases {
		t.Run(tc.status, func(t *testing.T) {
			api := deployAPI(t, check("pending"), check("pending"), check(tc.status))
			h := newHarness(t)
			h.useAPI(api.server)

			code := h.run("deploy", "--source", "src_1", "--sha", "ABC1234DEF", "--env", "production", "--description", "Fix the checkout", "--wait")
			if code != tc.code {
				t.Fatalf("exit %d, want %d: %s", code, tc.code, h.err.String())
			}

			mustContain(t, "stdout", h.out.String(), tc.shown, "Errors per minute: 0.4 before, 3.13 after", "New patterns: 2, new issues: 1", "Report: https://tailcove.dev/sources/src_1/deploys/dep_1")
			mustContain(t, "stderr", h.err.String(), "Recorded deploy abc1234 of src_1. Waiting up to 20m0s")

			posted := api.got("POST", "/sources/src_1/deploys")
			if len(posted) != 1 || string(posted[0].body) != `{"commit_sha":"abc1234def","description":"Fix the checkout","environment":"production","version":"abc1234"}` {
				t.Fatalf("posted %s", posted[0].body)
			}

			if waits := h.sleeps(); len(waits) != 2 || waits[0] != 10*time.Second {
				t.Fatalf("waits %v", waits)
			}
		})
	}
}

func TestDeployWaitGivesUpAtTheTimeout(t *testing.T) {
	api := deployAPI(t, check("pending"))
	h := newHarness(t)
	h.useAPI(api.server)

	if code := h.run("deploy", "--source", "src_1", "--version", "v2.0.0", "--wait", "--timeout", "30s"); code != exitFailure {
		t.Fatalf("exit %d", code)
	}

	mustContain(t, "stderr", h.err.String(), "didn't finish within 30s", "https://tailcove.dev/sources/src_1/deploys/dep_1")

	if total := sum(h.sleeps()); total != 30*time.Second {
		t.Fatalf("waited %s", total)
	}

	if polls := len(api.got("GET", "/sources/src_1/deploys/dep_1")); polls != 4 {
		t.Fatalf("%d polls, want 4 (at 0, 10, 20 and 30 seconds)", polls)
	}
}

func TestDeployWaitRidesOutRateLimitsAndOutages(t *testing.T) {
	api := deployAPI(t)
	api.handle("GET /sources/src_1/deploys/dep_1", scripted(
		status(http.StatusTooManyRequests, "Retry-After", "70"),
		status(http.StatusBadGateway),
		status(http.StatusBadGateway),
		status(http.StatusBadGateway),
		func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": "dep_1", "check": check("healthy")}})
		},
	))

	h := newHarness(t)
	h.useAPI(api.server)

	if code := h.run("deploy", "--source", "src_1", "--version", "v1", "--wait"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	// A Retry-After longer than call waits for is still honoured before the next poll.
	if waits := h.sleeps(); len(waits) == 0 || waits[0] != 70*time.Second {
		t.Fatalf("waits %v", waits)
	}

	mustContain(t, "stderr", h.err.String(), "the API asks to slow down (HTTP 429); still waiting", "Tailcove answered HTTP 502")
	mustContain(t, "stdout", h.out.String(), "Deploy check: healthy")
}

func TestDeployWaitOnATailcoveWithoutDeployChecks(t *testing.T) {
	for name, api := range map[string]*fakeAPI{
		"no check in the answer": deployAPI(t, nil),
		"no page for one deploy": deployAPI(t),
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.useAPI(api.server)

			if code := h.run("deploy", "--source", "src_1", "--version", "v1", "--wait"); code != exitOK {
				t.Fatalf("exit %d: %s", code, h.err.String())
			}

			mustContain(t, "stderr", h.err.String(), "doesn't run deploy checks yet")
		})
	}
}

func TestDeployWithoutWaiting(t *testing.T) {
	api := deployAPI(t)
	h := newHarness(t)
	h.useAPI(api.server)
	h.setenv("GITHUB_SHA", "0123456789abcdef0123456789abcdef01234567")

	if code := h.run("deploy", "--source", "src_1", "--version", "v1.2.3", "--rollback"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	if got := h.out.String(); got != "Recorded rollback v1.2.3 (0123456) of src_1.\n" {
		t.Fatalf("stdout %q", got)
	}

	posted := api.got("POST", "/sources/src_1/deploys")
	if string(posted[0].body) != `{"commit_sha":"0123456789abcdef0123456789abcdef01234567","kind":"rollback","version":"v1.2.3"}` {
		t.Fatalf("posted %s", posted[0].body)
	}

	if posted[0].header.Get("Idempotency-Key") == "" {
		t.Fatal("the deploy was posted without an Idempotency-Key, so a retry could record it twice")
	}

	h = newHarness(t)
	h.useAPI(api.server)

	if code := h.run("deploy", "--source", "src_1", "--version", "v9", "--json"); code != exitOK || !strings.HasPrefix(h.out.String(), `{"commitSha":"","id":"dep_1"`) {
		t.Fatalf("exit %d: %q", code, h.out.String())
	}
}

func TestDeployNeedsAVersionOrACommit(t *testing.T) {
	h := newHarness(t)

	if code := h.run("deploy", "--source", "src_1"); code != exitUsage {
		t.Fatalf("exit %d", code)
	}

	mustContain(t, "stderr", h.err.String(), "--version")

	h = newHarness(t)

	if code := h.run("deploy", "--source", "src_1", "--version", "v1", "--timeout", "never"); code != exitUsage {
		t.Fatalf("exit %d", code)
	}
}

func TestDeployExplainsAMissingAbility(t *testing.T) {
	api := newFakeAPI(t)
	api.handle("POST /sources/src_1/deploys", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusForbidden, apiErrorBody("forbidden", "Invalid ability provided."))
	})

	h := newHarness(t)
	h.useAPI(api.server)

	if code := h.run("deploy", "--source", "src_1", "--version", "v1"); code != exitFailure {
		t.Fatalf("exit %d", code)
	}

	mustContain(t, "stderr", h.err.String(), "deploys:write")
}

func TestDecimal(t *testing.T) {
	for value, want := range map[float64]string{0: "0", 0.4: "0.4", 3.125: "3.13", 10: "10", 120.5: "120.5", 0.001: "0"} {
		if got := decimal(value); got != want {
			t.Fatalf("decimal(%v) = %q, want %q", value, got, want)
		}
	}
}

func TestDeployFindsThePullRequestOfACIRun(t *testing.T) {
	event := filepath.Join(t.TempDir(), "event.json")
	if err := os.WriteFile(event, []byte(`{"pull_request":{"number":482,"head":{"sha":"ABCDEF0123456789ABCDEF0123456789ABCDEF01","ref":"fix-login"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		env  map[string]string
		want pullRequestInfo
	}{
		{name: "GitHub Actions on a pull request", env: map[string]string{"GITHUB_EVENT_NAME": "pull_request", "GITHUB_EVENT_PATH": event, "GITHUB_SHA": "1111111111"}, want: pullRequestInfo{number: 482, head: "abcdef0123456789abcdef0123456789abcdef01", branch: "fix-login"}},
		{name: "GitHub Actions on a push is no pull request", env: map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_EVENT_PATH": event}},
		{name: "GitLab merge request", env: map[string]string{"CI_MERGE_REQUEST_IID": "17", "CI_MERGE_REQUEST_SOURCE_BRANCH_NAME": "feature", "CI_MERGE_REQUEST_SOURCE_BRANCH_SHA": "abcabcabca"}, want: pullRequestInfo{number: 17, head: "abcabcabca", branch: "feature"}},
		{name: "Bitbucket", env: map[string]string{"BITBUCKET_PR_ID": "9", "BITBUCKET_BRANCH": "b"}, want: pullRequestInfo{number: 9, branch: "b"}},
		{name: "CircleCI", env: map[string]string{"CIRCLE_PULL_REQUEST": "https://github.com/acme/web/pull/55", "CIRCLE_BRANCH": "c"}, want: pullRequestInfo{number: 55, branch: "c"}},
		{name: "Vercel", env: map[string]string{"VERCEL_GIT_PULL_REQUEST_ID": "3", "VERCEL_GIT_COMMIT_REF": "v"}, want: pullRequestInfo{number: 3, branch: "v"}},
		{name: "Vercel without a pull request", env: map[string]string{"VERCEL_GIT_PULL_REQUEST_ID": ""}},
		{name: "nothing"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)

			for key, value := range tc.env {
				h.setenv(key, value)
			}

			if got := h.app.ciPullRequest(); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestDeployUsesThePullRequestHeadNotGitHubsMergeCommit(t *testing.T) {
	event := filepath.Join(t.TempDir(), "event.json")
	if err := os.WriteFile(event, []byte(`{"pull_request":{"number":482,"head":{"sha":"abcdef0123456789abcdef0123456789abcdef01","ref":"fix-login"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	api := deployAPI(t)
	h := newHarness(t)
	h.useAPI(api.server)
	h.setenv("GITHUB_EVENT_NAME", "pull_request")
	h.setenv("GITHUB_EVENT_PATH", event)
	h.setenv("GITHUB_SHA", "0123456789abcdef0123456789abcdef01234567")

	if code := h.run("deploy", "--source", "src_1", "--version", "pr-482", "--env", "preview"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	posted := api.got("POST", "/sources/src_1/deploys")
	want := `{"branch":"fix-login","commit_sha":"abcdef0123456789abcdef0123456789abcdef01","environment":"preview","pull_request":482,"version":"pr-482"}`
	if string(posted[0].body) != want {
		t.Fatalf("posted %s", posted[0].body)
	}

	if got := h.out.String(); !strings.Contains(got, "pr-482 (abcdef0) for PR #482") {
		t.Fatalf("stdout %q", got)
	}
}

func TestDeployPullRequestAndBranchFlags(t *testing.T) {
	api := deployAPI(t)
	h := newHarness(t)
	h.useAPI(api.server)

	if code := h.run("deploy", "--source", "src_1", "--version", "v1", "--pull-request", "#12", "--branch", "topic"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	posted := api.got("POST", "/sources/src_1/deploys")
	if string(posted[0].body) != `{"branch":"topic","pull_request":12,"version":"v1"}` {
		t.Fatalf("posted %s", posted[0].body)
	}

	h = newHarness(t)
	h.useAPI(api.server)

	if code := h.run("deploy", "--source", "src_1", "--version", "v1", "--pull-request", "main"); code != exitUsage || !strings.Contains(h.err.String(), "isn't a pull request number") {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}
}
