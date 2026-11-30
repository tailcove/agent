package cli

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// manyLines answers a page of n lines numbered from first, and a cursor while
// lines remain of total.
func manyLines(first, total int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		start := first

		if cursor := r.URL.Query().Get("cursor"); cursor != "" {
			start, _ = strconv.Atoi(strings.TrimPrefix(cursor, "after-"))
		}

		var lines []map[string]string

		for i := start; i < start+limit && i < total; i++ {
			lines = append(lines, logLine(fmt.Sprintf("2026-11-30 11:%02d:%02d.000", 59-i/60%60, 59-i%60), "info", "web-1", fmt.Sprintf("line %d", i)))
		}

		next := ""
		if start+limit < total {
			next = fmt.Sprintf("after-%d", start+limit)
		}

		page(next, lines...)(w, r)
	}
}

func TestSearchFollowsTheCursorUpToTheLimit(t *testing.T) {
	api := newFakeAPI(t)
	api.handle("GET /sources/src_1/logs", manyLines(0, 2000))

	h := newHarness(t)
	h.useAPI(api.server)

	if code := h.run("search", "src_1", "--limit", "750", "--utc"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	lines := strings.Split(strings.TrimSpace(h.out.String()), "\n")
	if len(lines) != 750 || !strings.HasSuffix(lines[0], "line 0") || !strings.HasSuffix(lines[749], "line 749") {
		t.Fatalf("printed %d lines, first %q last %q", len(lines), lines[0], lines[len(lines)-1])
	}

	if !strings.HasPrefix(lines[0], "2026-11-30 11:59:59.000 INFO  web-1 ") {
		t.Fatalf("line format: %q", lines[0])
	}

	requests := api.got("GET", "/sources/src_1/logs")
	if len(requests) != 2 {
		t.Fatalf("%d requests", len(requests))
	}

	if first := requests[0].query; first["limit"][0] != "500" || first["from"][0] != "2026-11-30T11:00:00.000Z" || first["to"][0] != "2026-11-30T12:00:00.000Z" || first["cursor"] != nil {
		t.Fatalf("first page: %v", first)
	}

	if second := requests[1].query; second["limit"][0] != "250" || second["cursor"][0] != "after-500" || second["from"] != nil {
		t.Fatalf("second page: %v", second)
	}

	mustContain(t, "stderr", h.err.String(), "Showing the newest 750; there are more")
}

func TestSearchStopsWhenTheResultsEnd(t *testing.T) {
	api := newFakeAPI(t)
	api.handle("GET /sources/src_1/logs", manyLines(0, 120))

	h := newHarness(t)
	h.useAPI(api.server)

	if code := h.run("search", "src_1", "--limit", "1000", "--json"); code != exitOK {
		t.Fatalf("exit %d", code)
	}

	lines := strings.Split(strings.TrimSpace(h.out.String()), "\n")
	if len(lines) != 120 || !strings.HasPrefix(lines[0], `{"host":"web-1","level":"info","message":"line 0"`) {
		t.Fatalf("printed %d: %q", len(lines), lines[0])
	}

	mustNotContain(t, "stderr", h.err.String(), "there are more")
}

func TestSearchTimeWindows(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name string
		args []string
		from string
		to   string
		err  string
	}{
		{name: "the last hour", from: "2026-11-30T11:00:00.000Z", to: "2026-11-30T12:00:00.000Z"},
		{name: "--since 2d", args: []string{"--since", "2d"}, from: "2026-11-28T12:00:00.000Z", to: "2026-11-30T12:00:00.000Z"},
		{name: "--since 15m", args: []string{"--since", "15m"}, from: "2026-11-30T11:45:00.000Z", to: "2026-11-30T12:00:00.000Z"},
		{name: "--from and --to in UTC", args: []string{"--utc", "--from", "2026-11-30T09:00", "--to", "2026-11-30 10:30:15"}, from: "2026-11-30T09:00:00.000Z", to: "2026-11-30T10:30:15.000Z"},
		{name: "an RFC 3339 time keeps its zone", args: []string{"--from", "2026-11-30T09:00:00+02:00"}, from: "2026-11-30T07:00:00.000Z", to: "2026-11-30T12:00:00.000Z"},
		{name: "--from as a duration ago", args: []string{"--from", "3h", "--to", "1h"}, from: "2026-11-30T09:00:00.000Z", to: "2026-11-30T11:00:00.000Z"},
		{name: "--to alone is an hour before it", args: []string{"--to", "2h"}, from: "2026-11-30T09:00:00.000Z", to: "2026-11-30T10:00:00.000Z"},
		{name: "both kinds", args: []string{"--since", "1h", "--to", "2h"}, err: "not both"},
		{name: "backwards", args: []string{"--from", "1h", "--to", "2h"}, err: "after --to"},
		{name: "not a duration", args: []string{"--since", "soon"}, err: "isn't a duration"},
		{name: "not a time", args: []string{"--from", "yesterday"}, err: "isn't a time"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t)
			api.handle("GET /sources/src_1/logs", page(""))

			h := newHarness(t)
			h.clock = now
			h.useAPI(api.server)

			code := h.run(append([]string{"search", "src_1"}, tc.args...)...)

			if tc.err != "" {
				if code != exitUsage {
					t.Fatalf("exit %d", code)
				}

				mustContain(t, "stderr", h.err.String(), tc.err)

				return
			}

			requests := api.got("GET", "/sources/src_1/logs")
			if code != exitOK || len(requests) != 1 {
				t.Fatalf("exit %d, %d requests: %s", code, len(requests), h.err.String())
			}

			if q := requests[0].query; q["from"][0] != tc.from || q["to"][0] != tc.to {
				t.Fatalf("from %v to %v", q["from"], q["to"])
			}
		})
	}
}

func TestSearchWithNoResultsSaysSo(t *testing.T) {
	api := newFakeAPI(t)
	api.sources(sourceInfo{ID: "src_1", Name: "web"})
	api.handle("GET /sources/src_1/logs", page(""))

	h := newHarness(t)
	h.useAPI(api.server)

	// One source: every argument is the query.
	if code := h.run("search", "level:error", `route:"GET /health"`); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	if q := api.got("GET", "/sources/src_1/logs")[0].query["q"][0]; q != `level:error route:"GET /health"` {
		t.Fatalf("the query was %q", q)
	}

	mustContain(t, "stderr", h.err.String(), "No lines matched")

	if h.out.String() != "" {
		t.Fatalf("stdout: %q", h.out.String())
	}
}

func TestDurations(t *testing.T) {
	good := map[string]time.Duration{"30s": 30 * time.Second, "15m": 15 * time.Minute, "1h30m": 90 * time.Minute, "2d": 48 * time.Hour, "1w": 7 * 24 * time.Hour}

	for text, want := range good {
		if got, err := parseDuration(text); err != nil || got != want {
			t.Fatalf("%q: %v %v", text, got, err)
		}
	}

	for _, text := range []string{"", "0", "0d", "-1h", "d", "2x", "1.5d", "999999999d"} {
		if _, err := parseDuration(text); err == nil {
			t.Fatalf("%q was accepted", text)
		}
	}
}
