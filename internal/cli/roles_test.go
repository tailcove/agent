package cli

import (
	"net/http"
	"strings"
	"testing"
)

// readOnlyLogin saves a login approved by a Viewer: read abilities only.
func readOnlyLogin(t *testing.T, h *harness, api *fakeAPI) {
	t.Helper()

	path, _ := configPath(h.getenv, "linux", h.app.HomeDir)

	err := saveConfig(path, Config{
		API: api.server.URL + "/api/v1", Token: "viewer-token",
		Team: &Named{ID: "team_1", Name: "Acme"}, User: &Named{ID: "usr_1", Name: "Vic"},
		Abilities: []string{"sources:read", "logs:read", "deploys:read"},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAReadOnlyLoginIsToldSoBeforeItWrites(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		files map[string]string
	}{
		{name: "deploy", args: []string{"deploy", "--source", "src_1", "--version", "v1", "--wait"}},
		{name: "sourcemaps", args: []string{"sourcemaps", "upload", "dist", "--source", "src_1", "--url-prefix", "/assets"}, files: map[string]string{"dist/app.js.map": "{}"}},
		{name: "init making a source", args: []string{"init", "--yes"}, files: map[string]string{"requirements.txt": ""}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := initAPI(t, initToken)
			h := newHarness(t)
			readOnlyLogin(t, h, api)
			h.app.Dir = projectDir(t, tc.files)

			if code := h.run(tc.args...); code != exitFailure {
				t.Fatalf("exit %d", code)
			}

			if got := strings.TrimSpace(h.err.String()); got != "tailcove: "+readOnlyRole {
				t.Fatalf("stderr:\n%s", h.err.String())
			}

			for _, write := range []string{"/sources", "/sources/src_1/deploys", "/sources/src_1/sourcemaps"} {
				if len(api.got("POST", write)) != 0 {
					t.Fatalf("a read-only login posted to %s", write)
				}
			}
		})
	}

	api := initAPI(t, initToken)
	api.sources(sourceInfo{ID: "src_1", Name: "web"})

	h := newHarness(t)
	readOnlyLogin(t, h, api)

	if code := h.run("whoami"); code != exitOK {
		t.Fatalf("whoami exit %d", code)
	}

	mustContain(t, "whoami", h.out.String(), "Role: read-only")
}

func TestAReadOnlyLoginPicksOnlyFromTheSourcesThere(t *testing.T) {
	api := initAPI(t, initToken, sourceInfo{ID: "src_a", Name: "checkout-api", Platform: "python"})

	h := newHarness(t)
	readOnlyLogin(t, h, api)
	h.app.StdinTTY = true
	h.app.Stdin = strings.NewReader("2\n\n")
	h.app.Dir = projectDir(t, map[string]string{"requirements.txt": ""})

	if code := h.run("init"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	mustContain(t, "stdout", h.out.String(), "  1) checkout-api (python)", "Choose [1]: ", "Pick a number from 1 to 1.", "Using the source checkout-api.")
	mustNotContain(t, "stdout", h.out.String(), "a new python source")

	if len(api.got("POST", "/sources")) != 0 {
		t.Fatal("a read-only login made a source")
	}
}

func TestARefusedWriteSaysWhatToDo(t *testing.T) {
	cases := []struct {
		name      string
		message   string
		tokenFrom string
		want      string
	}{
		{name: "a read-only role", message: "The token owner's role is read-only.", tokenFrom: "env", want: readOnlyRole},
		{name: "a role without access", message: "The token owner's role gives no access to this data.", tokenFrom: "env", want: "gives no access to its data; ask an owner or admin"},
		{name: "a CI token without the ability", message: "Invalid ability provided.", tokenFrom: "env", want: "the token in TAILCOVE_API_TOKEN doesn't have the deploys:write ability"},
		{name: "a --token without the ability", message: "Invalid ability provided.", tokenFrom: "flag", want: "the token given with --token doesn't have the deploys:write ability"},
		{name: "an older login without the ability", message: "Invalid ability provided.", tokenFrom: "config", want: readOnlyRole},
		{name: "anything else keeps the API's words", message: "Your plan allows 3 sources.", tokenFrom: "env", want: "Your plan allows 3 sources."},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t)
			api.handle("POST /sources/src_1/deploys", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusForbidden, apiErrorBody("forbidden", tc.message))
			})

			h := newHarness(t)
			args := []string{"deploy", "--source", "src_1", "--version", "v1"}

			switch tc.tokenFrom {
			case "env":
				h.useAPI(api.server)
			case "flag":
				args = append(args, "--api", api.server.URL, "--token", "ci-token")
			case "config":
				path, _ := configPath(h.getenv, "linux", h.app.HomeDir)
				_ = saveConfig(path, Config{API: api.server.URL + "/api/v1", Token: "old-login"})
			}

			if code := h.run(args...); code != exitFailure {
				t.Fatalf("exit %d", code)
			}

			if lines := strings.Count(strings.TrimSpace(h.err.String()), "\n"); lines != 0 {
				t.Fatalf("more than one line:\n%s", h.err.String())
			}

			mustContain(t, "stderr", h.err.String(), tc.want)
		})
	}
}

func TestASourcemapsUploadTheRoleRefusesIsOneLine(t *testing.T) {
	api := newFakeAPI(t)
	api.handle("POST /sources/src_1/sourcemaps", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusForbidden, apiErrorBody("forbidden", "The token owner's role is read-only."))
	})

	h := newHarness(t)
	h.useAPI(api.server)
	h.app.Dir = buildDir(t)

	if code := h.run("sourcemaps", "upload", "dist/assets", "--source", "src_1", "--url-prefix", "/assets"); code != exitFailure {
		t.Fatalf("exit %d", code)
	}

	if got := strings.TrimSpace(h.err.String()); got != "tailcove: "+readOnlyRole || h.out.String() != "" {
		t.Fatalf("stderr %q, stdout %q", got, h.out.String())
	}

	if len(api.got("POST", "/sources/src_1/sourcemaps")) != 1 {
		t.Fatal("kept uploading after the role was refused")
	}
}

func TestANotFoundSourceIsNamed(t *testing.T) {
	api := newFakeAPI(t)

	h := newHarness(t)
	h.useAPI(api.server)

	if code := h.run("search", "src_gone"); code != exitFailure {
		t.Fatalf("exit %d", code)
	}

	mustContain(t, "stderr", h.err.String(), "there's no source src_gone that this token can see (HTTP 404)")
}
