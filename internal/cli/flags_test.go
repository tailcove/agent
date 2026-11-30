package cli

import (
	"reflect"
	"strings"
	"testing"
)

func TestFlagsMayComeAfterArgumentsAndQueriesKeepTheirMinus(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		positional []string
		json       bool
		limit      int
		err        string
	}{
		{name: "flag after the source", args: []string{"api", "--json"}, positional: []string{"api"}, json: true, limit: 100},
		{name: "flag first", args: []string{"--json", "api", "level:error"}, positional: []string{"api", "level:error"}, json: true, limit: 100},
		{name: "a negated query term", args: []string{"api", "level:error", "-host:canary"}, positional: []string{"api", "level:error", "-host:canary"}, limit: 100},
		{name: "a number with a minus", args: []string{"api", "-5"}, positional: []string{"api", "-5"}, limit: 100},
		{name: "everything after -- is the query", args: []string{"api", "--", "--verbose", "-timeout"}, positional: []string{"api", "--verbose", "-timeout"}, limit: 100},
		{name: "a value after its flag", args: []string{"--limit", "50", "api"}, positional: []string{"api"}, limit: 50},
		{name: "a value after an equals sign", args: []string{"api", "--limit=7"}, positional: []string{"api"}, limit: 7},
		{name: "single dash works too", args: []string{"-limit", "3"}, limit: 3},
		{name: "an unknown flag", args: []string{"--jsn"}, err: "unknown flag --jsn"},
		{name: "a word that could be a flag", args: []string{"api", "-timeout"}, err: "goes after --"},
		{name: "a flag without its value", args: []string{"api", "--limit"}, err: "needs a value"},
		{name: "a value that isn't a number", args: []string{"--limit", "many"}, err: "invalid value"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var g globals

			fs := newFlags("search", &g)
			asJSON := fs.Bool("json", false, "")
			limit := fs.Int("limit", 100, "")

			positional, err := parseFlags(fs, tc.args)

			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("wanted an error with %q, got %v", tc.err, err)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(positional, tc.positional) || *asJSON != tc.json || *limit != tc.limit {
				t.Fatalf("positional %q json %v limit %d", positional, *asJSON, *limit)
			}
		})
	}
}

func TestGlobalFlagsWorkBeforeAndAfterTheCommandAndBeatTheEnvironment(t *testing.T) {
	api := newFakeAPI(t)
	api.sources(sourceInfo{ID: "src_1", Name: "web", Platform: "node"})

	for _, args := range [][]string{
		{"--api", api.server.URL, "--token", "flag-token", "sources"},
		{"sources", "--api=" + api.server.URL, "--token", "flag-token"},
	} {
		h := newHarness(t)
		h.setenv("TAILCOVE_API_URL", "https://elsewhere.example")
		h.setenv("TAILCOVE_API_TOKEN", "env-token")

		if code := h.run(args...); code != exitOK {
			t.Fatalf("%q exited %d: %s", args, code, h.err.String())
		}
	}

	requests := api.got("GET", "/sources")
	if len(requests) != 2 {
		t.Fatalf("%d requests reached the API given with --api", len(requests))
	}

	for _, request := range requests {
		if request.header.Get("Authorization") != "Bearer flag-token" {
			t.Fatalf("sent %q, not the --token", request.header.Get("Authorization"))
		}
	}
}

func TestUsageErrorsExitWithTwoAndNameTheHelp(t *testing.T) {
	cases := [][]string{
		{"frobnicate"},
		{"tail", "--nope"},
		{"search", "--since", "1h", "--from", "2h"},
		{"search", "--limit", "0"},
		{"login", "extra"},
		{"sourcemaps"},
		{"--api"},
		{},
	}

	for _, args := range cases {
		h := newHarness(t)

		if code := h.run(args...); code != exitUsage {
			t.Fatalf("%q exited %d, not 2; stderr:\n%s", args, code, h.err.String())
		}
	}
}

func TestHelpIsShortAndExitsZero(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"-h"}, {"--help"}, {"help", "deploy"}, {"deploy", "--help"}, {"tail", "-h"}, {"sourcemaps", "upload", "-h"}} {
		h := newHarness(t)

		if code := h.run(args...); code != exitOK {
			t.Fatalf("%q exited %d", args, code)
		}

		if lines := strings.Count(h.out.String(), "\n"); lines == 0 || lines > 40 {
			t.Fatalf("%q printed %d lines of help", args, lines)
		}
	}

	for name := range commandHelp {
		if !strings.HasPrefix(commandHelp[name], "Usage: ") {
			t.Fatalf("the help of %s doesn't start with its usage", name)
		}
	}
}

func TestVersion(t *testing.T) {
	for _, args := range [][]string{{"version"}, {"--version"}} {
		h := newHarness(t)

		if code := h.run(args...); code != exitOK || !strings.HasPrefix(h.out.String(), "tailcove 1.2.3 (linux/") {
			t.Fatalf("%q: exit %d, %q", args, code, h.out.String())
		}
	}
}
