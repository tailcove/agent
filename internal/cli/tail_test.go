package cli

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// scripted answers the nth request with the nth answer (the last repeats).
func scripted(answers ...http.HandlerFunc) http.HandlerFunc {
	var n atomic.Int32

	return func(w http.ResponseWriter, r *http.Request) {
		i := int(n.Add(1))
		answers[min(i, len(answers))-1](w, r)
	}
}

// page answers with log lines (newest first) and a cursor ("" for none).
func page(cursor string, lines ...map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		var next any
		if cursor != "" {
			next = cursor
		}

		if lines == nil {
			lines = []map[string]string{}
		}

		writeJSON(w, http.StatusOK, map[string]any{"data": lines, "meta": map[string]any{"next_cursor": next}})
	}
}

func status(code int, header ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i+1 < len(header); i += 2 {
			w.Header().Set(header[i], header[i+1])
		}

		writeJSON(w, code, apiErrorBody("x", "y"))
	}
}

func TestTailPrintsOldestFirstOnceEachAcrossOverlappingPolls(t *testing.T) {
	api := newFakeAPI(t)
	api.handle("GET /sources/src_1/logs", scripted(
		// the backlog
		page("", logLine("2026-11-30 11:59:58.000", "error", "web-1", "three"), logLine("2026-11-30 11:59:57.000", "error", "web-1", "two"), logLine("2026-11-30 11:59:56.000", "error", "web-1", "one")),
		// the window overlaps what was printed
		page("", logLine("2026-11-30 12:00:00.000", "error", "web-1", "five"), logLine("2026-11-30 11:59:59.000", "error", "web-1", "four"), logLine("2026-11-30 11:59:58.000", "error", "web-1", "three")),
		// a second line identical to one already printed is a line of its own
		page("", logLine("2026-11-30 12:00:01.000", "error", "web-1", "six"), logLine("2026-11-30 12:00:00.000", "error", "web-1", "five"), logLine("2026-11-30 12:00:00.000", "error", "web-1", "five"), logLine("2026-11-30 11:59:59.000", "error", "web-1", "four")),
		status(http.StatusServiceUnavailable),
		status(http.StatusTooManyRequests, "Retry-After", "7"),
		page("", logLine("2026-11-30 12:00:09.000", "error", "web-1", "seven"), logLine("2026-11-30 12:00:01.000", "error", "web-1", "six")),
	))

	h := newHarness(t)
	h.useAPI(api.server)
	h.onSleep = func(n int) {
		if n == 5 {
			h.stop()
		}
	}

	if code := h.run("tail", "src_1", "level:error", "--utc"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	want := strings.Join([]string{
		"11:59:56.000 ERROR web-1 one",
		"11:59:57.000 ERROR web-1 two",
		"11:59:58.000 ERROR web-1 three",
		"11:59:59.000 ERROR web-1 four",
		"12:00:00.000 ERROR web-1 five",
		"12:00:00.000 ERROR web-1 five",
		"12:00:01.000 ERROR web-1 six",
		"12:00:09.000 ERROR web-1 seven",
	}, "\n") + "\n"

	if h.out.String() != want {
		t.Fatalf("printed:\n%s\nwant:\n%s", h.out.String(), want)
	}

	mustContain(t, "stderr", h.err.String(), "Tailing src_1 for level:error (Ctrl-C to stop)", "HTTP 503", "still trying", "waiting 7s", "connected again")

	if waits := h.sleeps(); len(waits) != 5 || waits[0] != time.Second || waits[2] != time.Second || waits[3] != 7*time.Second {
		t.Fatalf("waits %v", waits)
	}

	requests := api.got("GET", "/sources/src_1/logs")

	if first := requests[0].query; first["limit"][0] != "10" || first["from"][0] != "2026-11-30T11:00:00.000Z" || first["q"][0] != "level:error" {
		t.Fatalf("the backlog asked for %v", first)
	}

	// A poll starts no earlier than the newest line of the backlog, and reaches
	// a little past now.
	if poll := requests[1].query; poll["from"][0] != "2026-11-30T11:59:58.000Z" || poll["to"][0] != "2026-11-30T12:05:00.000Z" || poll["limit"][0] != "500" {
		t.Fatalf("the first poll asked for %v", poll)
	}
}

func TestTailCatchesUpFromTheLastPollThatWorked(t *testing.T) {
	api := newFakeAPI(t)
	api.handle("GET /sources/src_1/logs", scripted(
		page(""), // 12:00:00
		status(http.StatusTooManyRequests, "Retry-After", "30"), // 12:00:01
		page(""),                      // 12:00:31
		status(http.StatusBadGateway), // 12:00:32
		status(http.StatusTooManyRequests, "Retry-After", "40"),                                       // 12:00:33
		page("", logLine("2026-11-30 12:00:40.000", "warning", "web-1", "written during the outage")), // 12:01:13
	))

	h := newHarness(t)
	h.useAPI(api.server)
	h.onSleep = func(n int) {
		if n == 6 {
			h.stop()
		}
	}

	if code := h.run("tail", "src_1", "-n", "0", "--utc"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	// The last poll that worked began 12:00:31; the failed ones don't move the window.
	requests := api.got("GET", "/sources/src_1/logs")
	if from := requests[5].query["from"][0]; from != "2026-11-30T12:00:21.000Z" {
		t.Fatalf("after the outage the window began %s, not at 12:00:31 less the overlap", from)
	}

	mustContain(t, "stdout", h.out.String(), "12:00:40.000 WARN  web-1 written during the outage")
}

func TestTailFollowsPagesUntilItReachesLinesItPrinted(t *testing.T) {
	api := newFakeAPI(t)
	api.handle("GET /sources/src_1/logs", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("cursor") {
		case "":
			if len(api.got("GET", "/sources/src_1/logs")) == 1 {
				page("c2", logLine("2026-11-30 12:00:00.300", "info", "", "c"), logLine("2026-11-30 12:00:00.200", "info", "", "b"))(w, r)
			} else {
				page("c3", logLine("2026-11-30 12:00:00.400", "info", "", "d"), logLine("2026-11-30 12:00:00.300", "info", "", "c"))(w, r)
			}
		case "c2":
			page("", logLine("2026-11-30 12:00:00.100", "info", "", "a"))(w, r)
		default:
			t.Errorf("asked for page %q, which holds only lines already printed", r.URL.Query().Get("cursor"))
			page("")(w, r)
		}
	})

	h := newHarness(t)
	h.useAPI(api.server)
	h.onSleep = func(n int) {
		if n == 2 {
			h.stop()
		}
	}

	if code := h.run("tail", "src_1", "-n", "0", "--utc"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	if got := h.out.String(); got != "12:00:00.100 INFO  a\n12:00:00.200 INFO  b\n12:00:00.300 INFO  c\n12:00:00.400 INFO  d\n" {
		t.Fatalf("printed:\n%s", got)
	}
}

func TestTailColorsOnlyATerminalAndNeverWithNoColor(t *testing.T) {
	line := logLine("2026-11-30 11:59:59.000", "error", "web-1", "boom \x1b[1mbold\x1b[0m \x1b]0;pwned\x07 end")

	cases := []struct {
		name     string
		tty      bool
		noColor  string
		args     []string
		want     string
		unwanted string
	}{
		{name: "terminal", tty: true, want: "\x1b[31mERROR\x1b[0m \x1b[90mweb-1\x1b[0m boom bold \\x1b]0;pwned\\x07 end"},
		{name: "NO_COLOR", tty: true, noColor: "1", want: "ERROR web-1 boom bold", unwanted: "\x1b"},
		{name: "piped", tty: false, want: "ERROR web-1", unwanted: "\x1b"},
		{name: "json", tty: true, args: []string{"--json"}, want: `{"host":"web-1","level":"error","message":"boom \u001b[1mbold\u001b[0m \u001b]0;pwned\u0007 end","source_id":"src_1","ts":"2026-11-30 11:59:59.000"}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t)
			api.handle("GET /sources/src_1/logs", page("", line))

			h := newHarness(t)
			h.useAPI(api.server)
			h.app.StdoutTTY = tc.tty
			h.setenv("NO_COLOR", tc.noColor)
			h.onSleep = func(int) { h.stop() }

			if code := h.run(append([]string{"tail", "src_1", "-n", "1", "--utc"}, tc.args...)...); code != exitOK {
				t.Fatalf("exit %d: %s", code, h.err.String())
			}

			mustContain(t, "stdout", h.out.String(), tc.want)

			if tc.unwanted != "" {
				mustNotContain(t, "stdout", h.out.String(), tc.unwanted)
			}
		})
	}
}

func TestTailStopsOnAnAnswerThatWontChange(t *testing.T) {
	api := newFakeAPI(t)
	api.handle("GET /sources/src_1/logs", status(http.StatusUnauthorized))

	h := newHarness(t)
	h.useAPI(api.server)

	if code := h.run("tail", "src_1"); code != exitFailure {
		t.Fatalf("exit %d", code)
	}

	mustContain(t, "stderr", h.err.String(), "tailcove login")

	h = newHarness(t)
	h.useAPI(api.server)

	if code := h.run("tail", "src_1", "--lines", "501"); code != exitUsage {
		t.Fatalf("exit %d", code)
	}

	h = newHarness(t)
	h.useAPI(newFakeAPI(t).server)

	if code := h.run("tail", "src_gone"); code != exitFailure {
		t.Fatalf("exit %d", code)
	}

	mustContain(t, "stderr", h.err.String(), "there's no source src_gone that this token can see")
}

func TestTailSaysSoOnEvery429(t *testing.T) {
	api := newFakeAPI(t)
	api.handle("GET /sources/src_1/logs", scripted(page(""), status(http.StatusTooManyRequests, "Retry-After", "3"), page("")))

	h := newHarness(t)
	h.useAPI(api.server)
	h.onSleep = func(n int) {
		if n == 3 {
			h.stop()
		}
	}

	if code := h.run("tail", "src_1", "-n", "0"); code != exitOK {
		t.Fatalf("exit %d", code)
	}

	mustContain(t, "stderr", h.err.String(), "the API asks to slow down (HTTP 429); waiting 3s")

	if waits := h.sleeps(); waits[1] != 3*time.Second {
		t.Fatalf("waits %v", waits)
	}
}

func TestTailResolvesANameOnceAndKeepsTheQuery(t *testing.T) {
	api := newFakeAPI(t)
	api.sources(sourceInfo{ID: "src_9", Name: "checkout-api"}, sourceInfo{ID: "src_8", Name: "web"})
	api.handle("GET /sources/src_9/logs", page(""))

	h := newHarness(t)
	h.useAPI(api.server)
	h.app.timing.tailInterval = defaultTiming().tailInterval
	h.onSleep = func(n int) {
		if n == 3 {
			h.stop()
		}
	}

	if code := h.run("tail", "checkout-api", "level:error", "connection refused"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	if got := api.got("GET", "/sources/src_9/logs"); len(got) != 4 || got[0].query["q"][0] != `level:error "connection refused"` {
		t.Fatalf("the polls were %v", got)
	}

	// The API allows 60 requests a minute per token: a poll every 2 seconds,
	// and the name is looked up once, not on every poll.
	if waits := h.sleeps(); waits[0] != 2*time.Second || waits[2] != 2*time.Second {
		t.Fatalf("waits %v", waits)
	}

	if lookups := len(api.got("GET", "/sources")); lookups != 1 {
		t.Fatalf("the sources were listed %d times", lookups)
	}

	mustContain(t, "stderr", h.err.String(), "Tailing checkout-api for level:error \"connection refused\"")
}
