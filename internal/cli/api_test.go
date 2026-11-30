package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAPIAddresses(t *testing.T) {
	cases := []struct {
		raw    string
		api    string
		web    string
		ingest string
		err    string
	}{
		{raw: "https://tailcove.dev", api: "https://tailcove.dev/api/v1", web: "https://tailcove.dev", ingest: "https://ingest.tailcove.dev/api/v1/logs"},
		{raw: "https://tailcove.dev/api/v1/", api: "https://tailcove.dev/api/v1", web: "https://tailcove.dev", ingest: "https://ingest.tailcove.dev/api/v1/logs"},
		{raw: " https://logs.example.com/ ", api: "https://logs.example.com/api/v1", web: "https://logs.example.com", ingest: "https://logs.example.com/api/v1/logs"},
		{raw: "http://localhost", api: "http://localhost/api/v1", web: "http://localhost", ingest: "http://localhost/api/v1/logs"},
		{raw: "http://127.0.0.1:8080/api/v1", api: "http://127.0.0.1:8080/api/v1", web: "http://127.0.0.1:8080", ingest: "http://127.0.0.1:8080/api/v1/logs"},
		{raw: "http://tailcove.test", api: "http://tailcove.test/api/v1", web: "http://tailcove.test", ingest: "http://tailcove.test/api/v1/logs"},
		{raw: "http://[::1]:80", api: "http://[::1]:80/api/v1", web: "http://[::1]:80", ingest: "http://[::1]:80/api/v1/logs"},
		{raw: "http://tailcove.dev", err: "plain http"},
		{raw: "http://10.0.0.5", err: "plain http"},
		{raw: "ftp://tailcove.dev", err: "isn't an http"},
		{raw: "tailcove.dev", err: "isn't an http"},
		{raw: "https://ada:secret@tailcove.dev", err: "password"},
	}

	for _, tc := range cases {
		api, err := normalizeAPI(tc.raw)

		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("%q: wanted an error with %q, got %q %v", tc.raw, tc.err, api, err)
			}

			if strings.Contains(tc.raw, "secret") && strings.Contains(err.Error(), "secret") {
				t.Fatalf("the error repeats the password: %v", err)
			}

			continue
		}

		if err != nil || api != tc.api || webBase(api) != tc.web || ingestEndpoint(api) != tc.ingest {
			t.Fatalf("%q: api %q web %q ingest %q (%v)", tc.raw, api, webBase(api), ingestEndpoint(api), err)
		}
	}

	if endpoint, err := normalizeIngest("https://ingest.example.com"); err != nil || endpoint != "https://ingest.example.com/api/v1/logs" {
		t.Fatalf("a bare ingest host gets the path: %q %v", endpoint, err)
	}

	if endpoint, err := normalizeIngest("https://ingest.example.com/custom/logs"); err != nil || endpoint != "https://ingest.example.com/custom/logs" {
		t.Fatalf("a full ingest URL is kept: %q %v", endpoint, err)
	}
}

func TestTheSavedTokenOnlyGoesToItsOwnTailcove(t *testing.T) {
	h := newHarness(t)

	path, _ := configPath(h.getenv, "linux", h.app.HomeDir)
	if err := saveConfig(path, Config{API: "https://tailcove.dev/api/v1", Token: "saved"}); err != nil {
		t.Fatal(err)
	}

	s, err := h.app.session(globals{})
	if err != nil || s.token != "saved" || s.tokenFrom != "config" {
		t.Fatalf("the saved login wasn't used: %+v %v", s, err)
	}

	s, err = h.app.session(globals{api: "https://other.example"})
	if err != nil || s.token != "" {
		t.Fatalf("the saved token would go to another host: %q %v", s.token, err)
	}

	if _, err := s.client(h.app); err == nil || !strings.Contains(err.Error(), "tailcove login --api https://other.example") {
		t.Fatalf("the error should say how to log in there: %v", err)
	}

	h.setenv("TAILCOVE_API_TOKEN", "from-env")

	if s, _ := h.app.session(globals{}); s.token != "from-env" || s.tokenFrom != "TAILCOVE_API_TOKEN" {
		t.Fatalf("TAILCOVE_API_TOKEN must win over the saved login: %+v", s)
	}
}

func TestRefusedRequestsSayWhatToDo(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		header    map[string]string
		tokenFrom string
		want      []string
	}{
		{name: "saved login refused", status: 401, body: `{"error":{"code":"unauthenticated","message":"Unauthenticated."}}`, tokenFrom: "config", want: []string{"run tailcove login", "401"}},
		{name: "env token refused", status: 401, body: `{"error":{"code":"unauthenticated"}}`, tokenFrom: "TAILCOVE_API_TOKEN", want: []string{"TAILCOVE_API_TOKEN", "tailcove login"}},
		{name: "flag token refused", status: 401, body: `{}`, tokenFrom: "--token", want: []string{"--token", "tailcove login"}},
		{name: "forbidden", status: 403, body: `{"error":{"code":"forbidden","message":"Invalid ability provided."}}`, want: []string{"HTTP 403", "Invalid ability provided."}},
		{name: "validation", status: 422, body: `{"error":{"code":"validation_failed","message":"The from date must not be after the to date.","details":{"from":["The from date must not be after the to date."],"q":["The query has an unclosed parenthesis."]}}}`, want: []string{"The from date must not be after the to date. The query has an unclosed parenthesis."}},
		{name: "a limit", status: 429, body: `{"error":{"code":"limit_reached","message":"This source has recorded as many deploys as it may in 24 hours."}}`, want: []string{"as many deploys"}},
		{name: "a redirect", status: 301, header: map[string]string{"Location": "https://tailcove.dev/api/v1/sources"}, want: []string{"redirect", "https://tailcove.dev/api/v1/sources"}},
		{name: "an outage", status: 503, body: `<html>`, want: []string{"HTTP 503"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for name, value := range tc.header {
					w.Header().Set(name, value)
				}

				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			h := newHarness(t)
			err := h.app.newClient(server.URL+"/api/v1", "t", tc.tokenFrom).do(context.Background(), http.MethodGet, "/sources", nil, nil, "", nil, nil)

			if err == nil {
				t.Fatal("no error")
			}

			mustContain(t, "the error", err.Error(), tc.want...)
		})
	}

	h := newHarness(t)
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()

	err := h.app.newClient(server.URL+"/api/v1", "secret-token", "config").do(context.Background(), http.MethodGet, "/sources", nil, nil, "", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "can't reach 127.0.0.1") || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("a closed server: %v", err)
	}
}

func TestCallRetriesOutagesAndRateLimitsButNotLimits(t *testing.T) {
	var calls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			w.Header().Set("Retry-After", "7")
			writeJSON(w, http.StatusTooManyRequests, apiErrorBody("rate_limited", "Too many requests."))
		default:
			if r.Header.Get("Idempotency-Key") == "" {
				t.Error("a write was sent without an Idempotency-Key")
			}

			writeJSON(w, http.StatusCreated, map[string]any{"data": map[string]string{"id": "dep_1"}})
		}
	}))
	defer server.Close()

	h := newHarness(t)

	var out data[map[string]string]
	if err := h.app.newClient(server.URL+"/api/v1", "t", "config").call(context.Background(), http.MethodPost, "/sources/src_1/deploys", nil, map[string]string{"version": "v1"}, &out); err != nil {
		t.Fatal(err)
	}

	if out.Data["id"] != "dep_1" || calls.Load() != 3 {
		t.Fatalf("got %v after %d calls", out, calls.Load())
	}

	if waits := h.sleeps(); len(waits) != 2 || waits[0] != time.Second || waits[1] != 7*time.Second {
		t.Fatalf("waits %v: wanted 1s, then the 7s Retry-After", waits)
	}

	mustContain(t, "stderr", h.err.String(), "trying again in 7s")

	limited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "30")
		writeJSON(w, http.StatusTooManyRequests, apiErrorBody("limit_reached", "This source has recorded as many deploys as it may in 24 hours."))
	}))
	defer limited.Close()

	h = newHarness(t)
	if err := h.app.newClient(limited.URL+"/api/v1", "t", "config").call(context.Background(), http.MethodPost, "/x", nil, map[string]string{}, nil); err == nil || len(h.sleeps()) != 0 {
		t.Fatalf("a limit must not be waited out: %v, waits %v", err, h.sleeps())
	}
}
