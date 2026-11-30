package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestHelperProcess is the command dev runs in these tests: the test binary
// itself, started again with TAILCOVE_DEV_HELPER set. What it does is named
// after its own --.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("TAILCOVE_DEV_HELPER") != "1" {
		return
	}

	args := os.Args
	for len(args) > 0 && args[0] != "--" {
		args = args[1:]
	}

	if len(args) < 2 {
		os.Exit(3)
	}

	switch args[1] {
	case "print":
		// print OUT ERR CODE: OUT on stdout, ERR on stderr, then exit with CODE.
		fmt.Fprint(os.Stdout, args[2])
		fmt.Fprint(os.Stderr, args[3])

		code, _ := strconv.Atoi(args[4])
		os.Exit(code)
	case "cat":
		_, _ = io.Copy(os.Stdout, os.Stdin)
	case "wait":
		fmt.Fprintln(os.Stdout, "ready")
		time.Sleep(30 * time.Second)
		os.Exit(4)
	}

	os.Exit(0)
}

// helper is the command line that runs TestHelperProcess with these words.
func helper(t *testing.T, words ...string) []string {
	t.Helper()
	t.Setenv("TAILCOVE_DEV_HELPER", "1")

	return append([]string{os.Args[0], "-test.run=^TestHelperProcess$", "--"}, words...)
}

// devAPI is a fake API whose POST /sources/dev answers with a source whose
// ingest address is the same fake server, so the lines land in POST /logs.
func devAPI(t *testing.T, h *harness, status int) *fakeAPI {
	t.Helper()

	api := newFakeAPI(t)
	h.useAPI(api.server)

	api.handle("POST /sources/dev", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, status, map[string]any{"data": map[string]string{
			"id":           "src_01jbx5q8k7m3n2p4r6s8t0v1w3",
			"name":         "dev · test-host · my-app",
			"ingest_token": "dev-ingest-token",
			"ingest_url":   api.server.URL,
			"tail_url":     "https://tailcove.dev/sources/src_01jbx5q8k7m3n2p4r6s8t0v1w3/tail",
			"expires_at":   "2026-12-01T12:00:00Z",
		}})
	})

	api.handle("POST /logs", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	})

	return api
}

// sentLines is every line posted to the fake ingest endpoint.
func sentLines(t *testing.T, api *fakeAPI) []map[string]any {
	t.Helper()

	var all []map[string]any

	for _, request := range api.got(http.MethodPost, "/logs") {
		if got := request.header.Get("Authorization"); got != "Bearer dev-ingest-token" {
			t.Fatalf("the lines were sent with %q", got)
		}

		var batch []map[string]any
		if err := json.Unmarshal(request.body, &batch); err != nil {
			t.Fatalf("not a JSON array: %v", err)
		}

		all = append(all, batch...)
	}

	return all
}

func TestDevAsksForTheSourceOfThisDirectory(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusCreated} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			h := newHarness(t)
			h.app.Dir = filepath.Join(t.TempDir(), "my-app")
			if err := os.Mkdir(h.app.Dir, 0o755); err != nil {
				t.Fatal(err)
			}
			api := devAPI(t, h, status)

			code := h.run(append([]string{"dev", "--"}, helper(t, "print", "hello\n", "", "0")...)...)
			if code != exitOK {
				t.Fatalf("exit code %d, stderr:\n%s", code, h.err.String())
			}

			requests := api.got(http.MethodPost, "/sources/dev")
			if len(requests) != 1 {
				t.Fatalf("POST /sources/dev %d times", len(requests))
			}

			var body map[string]string
			if err := json.Unmarshal(requests[0].body, &body); err != nil {
				t.Fatal(err)
			}

			if body["device_name"] != "test-host" || body["project"] != "my-app" || len(body) != 2 {
				t.Fatalf("body %v", body)
			}

			if got := requests[0].header.Get("Authorization"); got != "Bearer api-token" {
				t.Fatalf("Authorization %q", got)
			}

			mustContain(t, "stderr", h.err.String(),
				"Logs go to dev · test-host · my-app (deleted 24 hours after the last run): https://tailcove.dev/sources/src_01jbx5q8k7m3n2p4r6s8t0v1w3/tail")

			if len(h.opened) != 1 || h.opened[0] != "https://tailcove.dev/sources/src_01jbx5q8k7m3n2p4r6s8t0v1w3/tail" {
				t.Fatalf("opened %v", h.opened)
			}
		})
	}
}

func TestDevProjectFlagAndNoOpen(t *testing.T) {
	h := newHarness(t)
	api := devAPI(t, h, http.StatusOK)

	code := h.run(append([]string{"dev", "--project", "api", "--no-open", "--"}, helper(t, "print", "", "", "0")...)...)
	if code != exitOK {
		t.Fatalf("exit code %d, stderr:\n%s", code, h.err.String())
	}

	var body map[string]string
	if err := json.Unmarshal(api.got(http.MethodPost, "/sources/dev")[0].body, &body); err != nil {
		t.Fatal(err)
	}

	if body["project"] != "api" {
		t.Fatalf("project %q", body["project"])
	}

	if len(h.opened) != 0 {
		t.Fatalf("opened %v with --no-open", h.opened)
	}
}

func TestDevPassesOutputThroughAndSendsEveryLine(t *testing.T) {
	h := newHarness(t)
	api := devAPI(t, h, http.StatusCreated)

	stdout := "Server started on :3000\nGET / 200 password=hunter2\nno newline at the end"
	stderr := "ERROR: database is down\n\x1b[33mWARN\x1b[0m cache is cold\n"

	code := h.run(append([]string{"dev", "--"}, helper(t, "print", stdout, stderr, "0")...)...)
	if code != exitOK {
		t.Fatalf("exit code %d, stderr:\n%s", code, h.err.String())
	}

	if h.out.String() != stdout {
		t.Fatalf("stdout %q", h.out.String())
	}

	mustContain(t, "stderr", h.err.String(), stderr)

	lines := sentLines(t, api)
	if len(lines) != 5 {
		t.Fatalf("sent %d lines: %v", len(lines), lines)
	}

	byMessage := map[string]map[string]any{}
	for _, line := range lines {
		byMessage[line["message"].(string)] = line

		if line["host"] != "test-host" {
			t.Fatalf("host %v", line["host"])
		}
	}

	check := func(message, level, stream string) {
		t.Helper()

		line, ok := byMessage[message]
		if !ok {
			t.Fatalf("%q wasn't sent: %v", message, lines)
		}

		if line["level"] != level {
			t.Fatalf("%q has level %v, want %s", message, line["level"], level)
		}

		if context, _ := line["context"].(map[string]any); context["stream"] != stream {
			t.Fatalf("%q has context %v, want stream %s", message, line["context"], stream)
		}
	}

	check("Server started on :3000", "info", "stdout")
	check("no newline at the end", "info", "stdout")
	check("ERROR: database is down", "error", "stderr")
	check("WARN cache is cold", "warning", "stderr")

	for message := range byMessage {
		if strings.Contains(message, "hunter2") {
			t.Fatalf("a secret was sent: %q", message)
		}
	}
}

func TestDevLevelFlag(t *testing.T) {
	h := newHarness(t)
	api := devAPI(t, h, http.StatusOK)

	code := h.run(append([]string{"dev", "--level", "debug", "--"}, helper(t, "print", "ERROR: still debug\n", "", "0")...)...)
	if code != exitOK {
		t.Fatalf("exit code %d, stderr:\n%s", code, h.err.String())
	}

	lines := sentLines(t, api)
	if len(lines) != 1 || lines[0]["level"] != "debug" {
		t.Fatalf("sent %v", lines)
	}
}

func TestDevRejectsAnUnknownLevel(t *testing.T) {
	h := newHarness(t)

	if code := h.run("dev", "--level", "loud", "--", "true"); code != exitUsage {
		t.Fatalf("exit code %d", code)
	}

	mustContain(t, "stderr", h.err.String(), `--level "loud" isn't a level`)
}

func TestDevPassesTheExitCodeBack(t *testing.T) {
	h := newHarness(t)
	devAPI(t, h, http.StatusOK)

	code := h.run(append([]string{"dev", "--"}, helper(t, "print", "", "failed\n", "7")...)...)
	if code != 7 {
		t.Fatalf("exit code %d, want 7; stderr:\n%s", code, h.err.String())
	}

	mustNotContain(t, "stderr", h.err.String(), "tailcove: ")
}

func TestDevPassesStdinThrough(t *testing.T) {
	h := newHarness(t)
	h.app.Stdin = strings.NewReader("typed in\n")
	devAPI(t, h, http.StatusOK)

	if code := h.run(append([]string{"dev", "--"}, helper(t, "cat")...)...); code != exitOK {
		t.Fatalf("exit code %d, stderr:\n%s", code, h.err.String())
	}

	if h.out.String() != "typed in\n" {
		t.Fatalf("stdout %q", h.out.String())
	}
}

func TestDevNeedsACommandAfterTheSeparator(t *testing.T) {
	for _, args := range [][]string{{"dev", "npm", "run", "dev"}, {"dev"}, {"dev", "--project", "api", "--"}} {
		h := newHarness(t)

		if code := h.run(args...); code != exitUsage {
			t.Fatalf("%v: exit code %d", args, code)
		}

		mustContain(t, "stderr", h.err.String(), "tailcove help dev")
	}
}

func TestDevStopsWhenTheAPIRefusesTheSource(t *testing.T) {
	h := newHarness(t)
	api := newFakeAPI(t)
	h.useAPI(api.server)

	api.handle("POST /sources/dev", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusUnprocessableEntity, apiErrorBody("validation_failed", "You can have 3 dev sources at a time; delete one first."))
	})

	code := h.run(append([]string{"dev", "--"}, helper(t, "print", "ran\n", "", "0")...)...)
	if code != exitFailure {
		t.Fatalf("exit code %d", code)
	}

	mustContain(t, "stderr", h.err.String(), "You can have 3 dev sources at a time; delete one first.")

	if h.out.String() != "" {
		t.Fatalf("the command ran: %q", h.out.String())
	}
}

func TestDevRunsTheCommandWhenTheAPIIsDown(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()

	h := newHarness(t)
	h.useAPI(down)

	code := h.run(append([]string{"dev", "--"}, helper(t, "print", "ran\n", "", "0")...)...)
	if code != exitOK {
		t.Fatalf("exit code %d, stderr:\n%s", code, h.err.String())
	}

	if h.out.String() != "ran\n" {
		t.Fatalf("stdout %q", h.out.String())
	}

	mustContain(t, "stderr", h.err.String(), "tailcove dev: logs won't be sent to Tailcove (can't reach", "running the command anyway")

	if len(h.opened) != 0 {
		t.Fatalf("opened %v", h.opened)
	}
}

func TestDevRunsTheCommandWhenTheLoginIsRefused(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusServiceUnavailable} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			h := newHarness(t)
			api := newFakeAPI(t)
			h.useAPI(api.server)

			api.handle("POST /sources/dev", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, status, apiErrorBody("nope", "No."))
			})

			code := h.run(append([]string{"dev", "--"}, helper(t, "print", "ran\n", "", "0")...)...)
			if code != exitOK {
				t.Fatalf("exit code %d, stderr:\n%s", code, h.err.String())
			}

			if h.out.String() != "ran\n" {
				t.Fatalf("stdout %q", h.out.String())
			}

			mustContain(t, "stderr", h.err.String(), "logs won't be sent to Tailcove", fmt.Sprintf("HTTP %d", status))
		})
	}
}

func TestDevRunsTheCommandWhenNotLoggedIn(t *testing.T) {
	h := newHarness(t)

	code := h.run(append([]string{"dev", "--"}, helper(t, "print", "ran\n", "", "0")...)...)
	if code != exitOK {
		t.Fatalf("exit code %d, stderr:\n%s", code, h.err.String())
	}

	mustContain(t, "stderr", h.err.String(), "logs won't be sent to Tailcove (you're not logged in: run tailcove login")
}

func TestDevCommandNotFound(t *testing.T) {
	h := newHarness(t)
	devAPI(t, h, http.StatusOK)

	if code := h.run("dev", "--", "tailcove-no-such-command"); code != exitNotFound {
		t.Fatalf("exit code %d", code)
	}

	mustContain(t, "stderr", h.err.String(), "can't run tailcove-no-such-command")
}

func TestDevForwardsSignalsToTheCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signals are passed on only on Unix")
	}

	h := newHarness(t)
	devAPI(t, h, http.StatusOK)

	done := make(chan int, 1)
	args := append([]string{"dev", "--"}, helper(t, "wait")...)

	go func() { done <- h.run(args...) }()

	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(h.out.String(), "ready") {
		if time.Now().After(deadline) {
			t.Fatalf("the command didn't start; stderr:\n%s", h.err.String())
		}

		time.Sleep(10 * time.Millisecond)
	}

	if !h.app.Signal(os.Interrupt) {
		t.Fatal("the signal wasn't taken while the command ran")
	}

	select {
	case code := <-done:
		if code != 130 {
			t.Fatalf("exit code %d, want 130 (128 + SIGINT)", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the command didn't stop")
	}

	if h.app.Signal(os.Interrupt) {
		t.Fatal("a signal was taken after the command ended")
	}
}

func TestRoughDuration(t *testing.T) {
	cases := map[time.Duration]string{
		30 * time.Second:   "a minute",
		30 * time.Minute:   "30 minutes",
		24 * time.Hour:     "24 hours",
		7 * 24 * time.Hour: "7 days",
	}

	for d, want := range cases {
		if got := roughDuration(d); got != want {
			t.Fatalf("roughDuration(%s) = %q, want %q", d, got, want)
		}
	}
}
