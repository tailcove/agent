package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// deviceFlow is a fake of the device login endpoints: POST /cli/device starts
// it, and POST /cli/token answers with answers, one per poll (the last one
// repeats).
func deviceFlow(t *testing.T, answers ...func(w http.ResponseWriter)) *fakeAPI {
	t.Helper()

	api := newFakeAPI(t)

	api.handle("POST /cli/device", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)

		if body["device_name"] != "test-host" {
			t.Errorf("device_name %q", body["device_name"])
		}

		if r.Header.Get("Authorization") != "" {
			t.Error("the device request carried a token")
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"device_code":               "device-secret",
			"user_code":                 "ABCD-EFGH",
			"verification_uri":          api.server.URL + "/cli/activate",
			"verification_uri_complete": api.server.URL + "/cli/activate?code=ABCD-EFGH",
			"expires_in":                600,
			"interval":                  5,
		})
	})

	var polls atomic.Int32

	api.handle("POST /cli/token", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)

		if body["device_code"] != "device-secret" {
			t.Errorf("device_code %q", body["device_code"])
		}

		n := int(polls.Add(1))
		answers[min(n, len(answers))-1](w)
	})

	return api
}

func pending(w http.ResponseWriter) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": "authorization_pending"})
}

func slowDown(w http.ResponseWriter) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": "slow_down"})
}

func approved(w http.ResponseWriter) {
	writeJSON(w, http.StatusOK, map[string]any{
		"token":      "new-api-token",
		"token_type": "Bearer",
		"abilities":  []string{"sources:read", "logs:read"},
		"team":       map[string]string{"id": "team_01", "name": "Acme"},
		"user":       map[string]string{"id": "usr_01", "name": "Ada Lovelace"},
	})
}

func TestLoginPollsHonouringSlowDownAndSavesThePrivateConfig(t *testing.T) {
	api := deviceFlow(t, pending, slowDown, pending, approved)
	h := newHarness(t)

	if code := h.run("login", "--api", api.server.URL); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	// 5s, then 10s for this and every later poll after the slow_down.
	want := []time.Duration{5 * time.Second, 5 * time.Second, 10 * time.Second, 10 * time.Second}
	if got := h.sleeps(); len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] || got[3] != want[3] {
		t.Fatalf("waits %v, want %v", got, want)
	}

	mustContain(t, "stderr", h.err.String(), "ABCD-EFGH", api.server.URL+"/cli/activate", "Opening it in your browser")
	mustContain(t, "stdout", h.out.String(), "Logged in to Acme as Ada Lovelace")

	if len(h.opened) != 1 || h.opened[0] != api.server.URL+"/cli/activate?code=ABCD-EFGH" {
		t.Fatalf("opened %v", h.opened)
	}

	path, _ := configPath(h.getenv, "linux", h.app.HomeDir)

	cfg, err := loadConfig(path)
	if err != nil || cfg.Token != "new-api-token" || cfg.API != api.server.URL+"/api/v1" || cfg.Team.ID != "team_01" || cfg.User.Name != "Ada Lovelace" || strings.Join(cfg.Abilities, ",") != "sources:read,logs:read" {
		t.Fatalf("saved %+v (%v)", cfg, err)
	}

	if info, _ := os.Stat(path); runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("the config is %o", info.Mode().Perm())
	}

	mustNotContain(t, "the output", h.out.String()+h.err.String(), "new-api-token", "device-secret")

	// The saved login is what the next command uses.
	api.sources(sourceInfo{ID: "src_1", Name: "web"})

	h2 := newHarness(t)
	h2.setenv("XDG_CONFIG_HOME", h.getenv("XDG_CONFIG_HOME"))

	if code := h2.run("whoami"); code != exitOK {
		t.Fatalf("whoami exit %d: %s", code, h2.err.String())
	}

	mustContain(t, "whoami", h2.out.String(), "Team: Acme (team_01)", "User: Ada Lovelace (usr_01)", "sees 1 source")

	if got := api.got("GET", "/sources"); len(got) != 1 || got[0].header.Get("Authorization") != "Bearer new-api-token" {
		t.Fatalf("whoami didn't use the saved token: %+v", got)
	}
}

func TestLoginSlowsDownForBothShapesOfSlowDown(t *testing.T) {
	throttled := func(w http.ResponseWriter) {
		w.Header().Set("Retry-After", "30")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "slow_down", "error_description": "Too many attempts.", "interval": 8})
	}

	api := deviceFlow(t, pending, throttled, slowDown, approved)
	h := newHarness(t)

	if code := h.run("login", "--api", api.server.URL); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	// 5s; the 429 makes the interval 10s (5 + 5, more than its 8) and the next
	// wait its 30s Retry-After; the 400 makes it 15s.
	want := []time.Duration{5 * time.Second, 5 * time.Second, 30 * time.Second, 15 * time.Second}
	if got := h.sleeps(); len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] || got[3] != want[3] {
		t.Fatalf("waits %v, want %v", got, want)
	}

	if strings.Contains(h.err.String(), "slow") {
		t.Fatalf("slowing down is part of the flow, not news:\n%s", h.err.String())
	}

	// An interval the server names that is longer than 5 more seconds wins.
	h = newHarness(t)
	api = deviceFlow(t, func(w http.ResponseWriter) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "slow_down", "interval": 20})
	}, approved)

	if code := h.run("login", "--api", api.server.URL); code != exitOK {
		t.Fatalf("exit %d", code)
	}

	if got := h.sleeps(); len(got) != 2 || got[1] != 20*time.Second {
		t.Fatalf("waits %v", got)
	}
}

func TestLoginStopsWhenDeniedOrExpired(t *testing.T) {
	cases := []struct {
		name   string
		answer func(w http.ResponseWriter)
		want   string
	}{
		{name: "denied", answer: func(w http.ResponseWriter) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "access_denied"})
		}, want: "denied"},
		{name: "expired", answer: func(w http.ResponseWriter) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "expired_token"})
		}, want: "expired"},
		{name: "never approved", answer: pending, want: "expired before it was approved"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := deviceFlow(t, tc.answer)
			h := newHarness(t)

			if code := h.run("login", "--api", api.server.URL); code != exitFailure {
				t.Fatalf("exit %d", code)
			}

			mustContain(t, "stderr", h.err.String(), tc.want)

			path, _ := configPath(h.getenv, "linux", h.app.HomeDir)
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("a failed login saved a config")
			}

			// The code lives 600 seconds: polling stops by then.
			if total := sum(h.sleeps()); total > 605*time.Second {
				t.Fatalf("polled for %s", total)
			}
		})
	}
}

func TestLoginKeepsPollingThroughAnOutageAndWithoutABrowser(t *testing.T) {
	outage := func(w http.ResponseWriter) { w.WriteHeader(http.StatusBadGateway) }
	api := deviceFlow(t, outage, outage, approved)
	h := newHarness(t)
	h.app.OpenURL = func(string) error { return errors.New("no browser") }

	if code := h.run("login", "--api", api.server.URL); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	mustContain(t, "stderr", h.err.String(), "open the page yourself", "still trying")

	if strings.Count(h.err.String(), "still trying") != 1 {
		t.Fatalf("the outage was reported more than once:\n%s", h.err.String())
	}

	h = newHarness(t)
	api = deviceFlow(t, approved)

	if code := h.run("login", "--no-browser", "--api", api.server.URL); code != exitOK || len(h.opened) != 0 {
		t.Fatalf("exit %d, opened %v", code, h.opened)
	}
}

func TestLoginOnATailcoveWithoutDeviceLogin(t *testing.T) {
	api := newFakeAPI(t)
	h := newHarness(t)

	if code := h.run("login", "--api", api.server.URL); code != exitFailure {
		t.Fatalf("exit %d", code)
	}

	mustContain(t, "stderr", h.err.String(), "TAILCOVE_API_TOKEN")
}

func TestLogoutForgetsTheToken(t *testing.T) {
	h := newHarness(t)
	path, _ := configPath(h.getenv, "linux", h.app.HomeDir)

	if code := h.run("logout"); code != exitOK || !strings.Contains(h.out.String(), "not logged in") {
		t.Fatalf("exit %d: %s", code, h.out.String())
	}

	_ = saveConfig(path, Config{API: "https://tailcove.dev/api/v1", Token: "saved", Team: &Named{Name: "Acme"}})

	h.out = &syncBuffer{}
	h.app.Stdout = h.out

	if code := h.run("logout"); code != exitOK {
		t.Fatalf("exit %d", code)
	}

	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the config is still there")
	}

	mustContain(t, "stdout", h.out.String(), "https://tailcove.dev/settings/api-tokens")

	// Another Tailcove's address is kept for the next login.
	_ = saveConfig(path, Config{API: "http://localhost/api/v1", Token: "saved"})

	if code := h.run("logout"); code != exitOK {
		t.Fatalf("exit %d", code)
	}

	if cfg, _ := loadConfig(path); cfg.Token != "" || cfg.API != "http://localhost/api/v1" {
		t.Fatalf("after logout: %+v", cfg)
	}
}

func TestWhoamiWithAnEnvironmentToken(t *testing.T) {
	api := newFakeAPI(t)
	api.handle("GET /sources", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusForbidden, apiErrorBody("forbidden", "Invalid ability provided."))
	})

	h := newHarness(t)
	h.useAPI(api.server)

	if code := h.run("whoami"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	mustContain(t, "stdout", h.out.String(), "Token: from TAILCOVE_API_TOKEN", "may not list sources")

	api.handle("GET /sources", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusUnauthorized, apiErrorBody("unauthenticated", "Unauthenticated."))
	})

	h = newHarness(t)
	h.useAPI(api.server)

	if code := h.run("whoami"); code != exitFailure {
		t.Fatalf("exit %d", code)
	}

	mustContain(t, "stderr", h.err.String(), "tailcove login")
}

func sum(waits []time.Duration) time.Duration {
	var total time.Duration

	for _, wait := range waits {
		total += wait
	}

	return total
}
