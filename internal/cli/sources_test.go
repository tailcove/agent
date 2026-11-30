package cli

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestSourcesListsIdNameAndPlatform(t *testing.T) {
	api := newFakeAPI(t)
	api.sources(
		sourceInfo{ID: "src_01jbx5q8k7m3n2p4r6s8t0v1w3", Name: "checkout-api", Platform: "laravel"},
		sourceInfo{ID: "src_02", Name: "web", Platform: ""},
	)

	h := newHarness(t)
	h.useAPI(api.server)

	if code := h.run("sources"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	lines := strings.Split(strings.TrimSpace(h.out.String()), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "ID") || !strings.Contains(lines[1], "src_01jbx5q8k7m3n2p4r6s8t0v1w3  checkout-api  laravel") || !strings.HasSuffix(lines[2], "-") {
		t.Fatalf("table:\n%s", h.out.String())
	}

	h = newHarness(t)
	h.useAPI(api.server)

	if code := h.run("sources", "--json"); code != exitOK {
		t.Fatalf("exit %d", code)
	}

	if lines := strings.Split(strings.TrimSpace(h.out.String()), "\n"); len(lines) != 2 || !strings.HasPrefix(lines[0], `{"id":"src_01jbx5q8k7m3n2p4r6s8t0v1w3"`) {
		t.Fatalf("json:\n%s", h.out.String())
	}
}

func TestResolveSourceByIdNameOrTheOnlyOne(t *testing.T) {
	several := []sourceInfo{
		{ID: "src_a", Name: "checkout-api", Platform: "laravel"},
		{ID: "src_b", Name: "Web", Platform: "browser"},
		{ID: "src_c", Name: "twin"},
		{ID: "src_d", Name: "twin"},
	}

	cases := []struct {
		name    string
		listed  []sourceInfo
		named   string
		args    []string
		want    string
		rest    []string
		listing bool
		err     string
	}{
		{name: "an id needs no listing", listed: several, args: []string{"src_zzz", "level:error"}, want: "src_zzz", rest: []string{"level:error"}},
		{name: "--source with an id", listed: several, named: "src_q", args: []string{"x"}, want: "src_q", rest: []string{"x"}},
		{name: "an exact name", listed: several, args: []string{"checkout-api", "timeout"}, want: "src_a", rest: []string{"timeout"}, listing: true},
		{name: "a name in another case", listed: several, args: []string{"web"}, want: "src_b", rest: []string{}, listing: true},
		{name: "--source by name", listed: several, named: "checkout-api", args: []string{"level:error"}, want: "src_a", rest: []string{"level:error"}, listing: true},
		{name: "the only source", listed: several[:1], args: []string{"level:error", "timeout"}, want: "src_a", rest: []string{"level:error", "timeout"}, listing: true},
		{name: "the only source, no arguments", listed: several[:1], want: "src_a", rest: nil, listing: true},
		{name: "two sources with the name", listed: several, args: []string{"twin"}, err: "2 sources are named", listing: true},
		{name: "no such name", listed: several, args: []string{"nope"}, err: `no source is named "nope"`, listing: true},
		{name: "--source that doesn't exist", listed: several, named: "nope", err: `no source is named "nope"`, listing: true},
		{name: "several and none named", listed: several, err: "which source?", listing: true},
		{name: "no sources at all", listed: nil, args: []string{"level:error"}, err: "no sources yet", listing: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t)
			api.sources(tc.listed...)

			h := newHarness(t)
			c := h.app.newClient(api.server.URL+"/api/v1", "t", "config")

			source, rest, err := h.app.resolveSource(context.Background(), c, "tail", tc.named, tc.args)

			if listed := len(api.got("GET", "/sources")) > 0; listed != tc.listing {
				t.Fatalf("listed the sources: %v", listed)
			}

			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("wanted %q, got %v", tc.err, err)
				}

				return
			}

			if err != nil || source.ID != tc.want || (len(rest) != 0 || len(tc.rest) != 0) && !reflect.DeepEqual(rest, tc.rest) {
				t.Fatalf("source %q rest %q (%v)", source.ID, rest, err)
			}
		})
	}
}

func TestEvery429IsSaid(t *testing.T) {
	api := newFakeAPI(t)
	api.handle("GET /sources", scripted(status(http.StatusTooManyRequests, "Retry-After", "1"), func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"data": []sourceInfo{{ID: "src_1", Name: "web"}}})
	}))

	h := newHarness(t)
	h.useAPI(api.server)

	if code := h.run("sources"); code != exitOK {
		t.Fatalf("exit %d", code)
	}

	mustContain(t, "stderr", h.err.String(), "HTTP 429", "trying again in 1s")
}

func TestATokenThatMayNotListSourcesIsToldToUseTheId(t *testing.T) {
	api := newFakeAPI(t)
	api.handle("GET /sources", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusForbidden, apiErrorBody("forbidden", "Invalid ability provided."))
	})

	h := newHarness(t)
	h.useAPI(api.server)

	if code := h.run("deploy", "--source", "checkout-api", "--version", "v1"); code != exitFailure {
		t.Fatalf("exit %d", code)
	}

	mustContain(t, "stderr", h.err.String(), `to find "checkout-api" by name`, "src_")
}
