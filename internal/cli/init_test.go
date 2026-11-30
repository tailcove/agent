package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()

	for name, content := range files {
		path := filepath.Join(dir, name)

		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDetectProject(t *testing.T) {
	cases := []struct {
		name     string
		files    map[string]string
		kind     string
		evidence string
		install  []string
	}{
		{name: "Laravel, which has a package.json too", files: map[string]string{"composer.json": `{"require":{"php":"^8.2","laravel/framework":"^11.0"}}`, "package.json": `{"devDependencies":{"vite":"^5"}}`}, kind: "laravel", evidence: "composer.json", install: []string{"composer", "require", "tailcove/laravel"}},
		{name: "PHP without Laravel gets the agent", files: map[string]string{"composer.json": `{"require":{"monolog/monolog":"^3"}}`}, kind: "agent"},
		{name: "Flutter", files: map[string]string{"pubspec.yaml": "name: shop\ndependencies:\n  flutter:\n    sdk: flutter\n"}, kind: "flutter", evidence: "pubspec.yaml", install: []string{"flutter", "pub", "add", "tailcove_flutter"}},
		{name: "Dart without Flutter gets the agent", files: map[string]string{"pubspec.yaml": "name: tool\n"}, kind: "agent"},
		{name: "React Native with yarn", files: map[string]string{"package.json": `{"dependencies":{"react":"18.3.1","react-native":"0.76.0"}}`, "yarn.lock": ""}, kind: "react-native", evidence: "package.json", install: []string{"yarn", "add", "@tailcove/react-native"}},
		{name: "Expo with npm", files: map[string]string{"package.json": `{"dependencies":{"expo":"~52.0.0"}}`, "package-lock.json": "{}"}, kind: "react-native", evidence: "package.json", install: []string{"npm", "install", "@tailcove/react-native"}},
		{name: "an Express server with pnpm", files: map[string]string{"package.json": `{"dependencies":{"express":"^4","react":"18"}}`, "pnpm-lock.yaml": ""}, kind: "node", evidence: "package.json", install: []string{"pnpm", "add", "@tailcove/node"}},
		{name: "a plain Node script", files: map[string]string{"package.json": `{"name":"worker"}`}, kind: "node", evidence: "package.json", install: []string{"npm", "install", "@tailcove/node"}},
		{name: "Vite and React with bun", files: map[string]string{"package.json": `{"dependencies":{"react":"18","react-dom":"18"},"devDependencies":{"vite":"5"}}`, "bun.lockb": ""}, kind: "browser", evidence: "package.json", install: []string{"bun", "add", "@tailcove/browser"}},
		{name: "packageManager names pnpm", files: map[string]string{"package.json": `{"packageManager":"pnpm@9.1.0","dependencies":{"vue":"3"}}`}, kind: "browser", evidence: "package.json", install: []string{"pnpm", "add", "@tailcove/browser"}},
		{name: "Django with a front end build", files: map[string]string{"requirements.txt": "django\n", "package.json": `{"devDependencies":{"vite":"5"}}`}, kind: "python", evidence: "requirements.txt", install: []string{"pip", "install", "tailcove"}},
		{name: "Poetry", files: map[string]string{"pyproject.toml": "[tool.poetry]\n", "poetry.lock": ""}, kind: "python", evidence: "pyproject.toml", install: []string{"poetry", "add", "tailcove"}},
		{name: "uv", files: map[string]string{"pyproject.toml": "[project]\n", "uv.lock": ""}, kind: "python", evidence: "pyproject.toml", install: []string{"uv", "add", "tailcove"}},
		{name: "Pipenv", files: map[string]string{"Pipfile": "[packages]\n"}, kind: "python", evidence: "Pipfile", install: []string{"pipenv", "install", "tailcove"}},
		{name: "nothing at all", files: map[string]string{}, kind: "agent"},
		{name: "a broken package.json", files: map[string]string{"package.json": "{nope"}, kind: "agent"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, tc.files)

			got := detectProject(dir)
			if got.name != tc.kind || got.evidence != tc.evidence || !reflect.DeepEqual(got.install, tc.install) {
				t.Fatalf("got %s (%q) %q", got.name, got.evidence, got.install)
			}
		})
	}

	if _, err := chosenProject(t.TempDir(), "cobol"); err == nil {
		t.Fatal("an unknown --platform was accepted")
	}

	if got, _ := chosenProject(t.TempDir(), "docker"); got.name != "agent" || got.kind.platform != "docker" {
		t.Fatalf("--platform docker is %s", got.name)
	}
}

func TestEnvTokenIsReadTheWayDotenvFilesWriteIt(t *testing.T) {
	cases := []struct {
		content string
		value   string
		present bool
	}{
		{content: "APP_NAME=Shop\n"},
		{content: "TAILCOVE_TOKEN=abc123\n", value: "abc123", present: true},
		{content: "export TAILCOVE_TOKEN=\"abc 123\" \n", value: "abc 123", present: true},
		{content: "TAILCOVE_TOKEN='abc'\r\n", value: "abc", present: true},
		{content: "TAILCOVE_TOKEN=abc # mine\n", value: "abc", present: true},
		{content: "A=1\nTAILCOVE_TOKEN=\nB=2\n", present: true},
		{content: "# TAILCOVE_TOKEN=abc\n"},
		{content: "MY_TAILCOVE_TOKEN=abc\n"},
	}

	for _, tc := range cases {
		path := filepath.Join(t.TempDir(), ".env")
		_ = os.WriteFile(path, []byte(tc.content), 0o600)

		value, present, err := readEnvToken(path)
		if err != nil || value != tc.value || present != tc.present {
			t.Fatalf("%q: %q %v %v", tc.content, value, present, err)
		}
	}

	if value, present, err := readEnvToken(filepath.Join(t.TempDir(), "missing")); value != "" || present || err != nil {
		t.Fatal("a missing .env has no token")
	}
}

// initAPI is a Tailcove that lists listed, makes a source with the given token
// when asked, and takes the test line.
func initAPI(t *testing.T, token string, listed ...sourceInfo) *fakeAPI {
	t.Helper()

	api := newFakeAPI(t)
	api.sources(listed...)

	api.handle("POST /sources", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)

		writeJSON(w, http.StatusCreated, map[string]any{"data": map[string]any{
			"id": "src_new", "name": body["name"], "platform": body["platform"], "ingestToken": token,
		}})
	})

	api.handle("POST /logs", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusAccepted, map[string]any{"accepted": 1, "flagged": false})
	})

	return api
}

func projectDir(t *testing.T, files map[string]string) string {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "shop")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	writeFiles(t, dir, files)

	return dir
}

const initToken = "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789wxyz"

func TestInitWithYesMakesTheSourceInstallsAndWritesTheToken(t *testing.T) {
	api := initAPI(t, initToken)
	h := newHarness(t)
	h.useAPI(api.server)
	h.app.Dir = projectDir(t, map[string]string{
		"composer.json": `{"require":{"laravel/framework":"^11.0"}}`,
		".env":          "APP_NAME=Shop",
	})

	if code := h.run("init", "--yes"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	made := api.got("POST", "/sources")
	if len(made) != 1 || string(made[0].body) != `{"name":"shop","platform":"laravel"}` {
		t.Fatalf("made %+v", made)
	}

	if len(h.execs) != 1 || strings.Join(h.execs[0], " ") != "composer require tailcove/laravel" {
		t.Fatalf("ran %v", h.execs)
	}

	env, _ := os.ReadFile(filepath.Join(h.app.Dir, ".env"))
	if string(env) != "APP_NAME=Shop\nTAILCOVE_TOKEN="+initToken+"\n" {
		t.Fatalf(".env is %q", env)
	}

	test := api.got("POST", "/logs")
	if len(test) != 1 || test[0].header.Get("Authorization") != "Bearer "+initToken || !strings.Contains(string(test[0].body), "tailcove init") {
		t.Fatalf("the test line: %+v", test)
	}

	mustContain(t, "stdout", h.out.String(),
		"This looks like a Laravel app (composer.json).",
		"Made the source shop (src_new).",
		"The client installs with: composer require tailcove/laravel",
		"Added TAILCOVE_TOKEN=AbCd…wxyz to .env.",
		"Sent a test line.",
		"Next, add LOG_STACK=single,tailcove",
		"/docs/sending-logs/laravel-package",
		"/sources/src_new/tail, or run: tailcove tail shop",
	)

	mustNotContain(t, "the output", h.out.String()+h.err.String(), initToken)
}

func TestInitAsksWhichSourceAndRunsNothingWithoutAYes(t *testing.T) {
	api := initAPI(t, initToken,
		sourceInfo{ID: "src_a", Name: "checkout-api", Platform: "laravel"},
		sourceInfo{ID: "src_b", Name: "shop", Platform: "node"},
	)

	h := newHarness(t)
	h.useAPI(api.server)
	h.app.StdinTTY = true
	h.app.Stdin = strings.NewReader("\nn\n")
	h.app.Dir = projectDir(t, map[string]string{"package.json": `{"dependencies":{"express":"^4"}}`})

	if code := h.run("init"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	mustContain(t, "stdout", h.out.String(),
		"This looks like a Node.js app (package.json).",
		"Which source should this project send to?",
		"  1) checkout-api (laravel)",
		"  2) shop (node)",
		`  3) a new node source named "shop"`,
		"Choose [2]: ",
		"Using the source shop.",
		"Run it now? [Y/n]",
		"Run it yourself when you're ready.",
		"/sources/src_b/settings",
	)

	if len(h.execs) != 0 || len(api.got("POST", "/sources")) != 0 || len(api.got("POST", "/logs")) != 0 {
		t.Fatalf("ran %v, made %d sources, sent %d test lines", h.execs, len(api.got("POST", "/sources")), len(api.got("POST", "/logs")))
	}

	if _, err := os.Stat(filepath.Join(h.app.Dir, ".env")); err == nil {
		t.Fatal(".env was written without a token to put in it")
	}
}

func TestInitNeverReplacesATokenInDotEnv(t *testing.T) {
	api := initAPI(t, initToken)
	h := newHarness(t)
	h.useAPI(api.server)
	h.app.Dir = projectDir(t, map[string]string{
		"requirements.txt": "flask\n",
		".env":             "TAILCOVE_TOKEN=the-one-already-here\n",
	})

	if code := h.run("init", "--yes", "--name", "flask-app"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	env, _ := os.ReadFile(filepath.Join(h.app.Dir, ".env"))

	if !strings.HasPrefix(string(env), "TAILCOVE_TOKEN=the-one-already-here\n# tailcove init made the source flask-app (src_new).") || !strings.Contains(string(env), "\n# TAILCOVE_TOKEN="+initToken+"\n") {
		t.Fatalf(".env is %q", env)
	}

	if got, _, _ := readEnvToken(filepath.Join(h.app.Dir, ".env")); got != "the-one-already-here" {
		t.Fatalf("the token in .env is now %q", got)
	}

	mustContain(t, "stdout", h.out.String(), "left as it is", "AbCd…wxyz")

	// An empty TAILCOVE_TOKEN= holds nothing to keep: it is filled in.
	h = newHarness(t)
	h.useAPI(api.server)
	h.app.Dir = projectDir(t, map[string]string{"requirements.txt": "", ".env": "A=1\nTAILCOVE_TOKEN=\r\nB=2\n"})

	if code := h.run("init", "--yes"); code != exitOK {
		t.Fatalf("exit %d", code)
	}

	if env, _ := os.ReadFile(filepath.Join(h.app.Dir, ".env")); string(env) != "A=1\nTAILCOVE_TOKEN="+initToken+"\r\nB=2\n" {
		t.Fatalf(".env is %q", env)
	}
}

func TestInitKeepsTheTokenOutOfBrowserAndMobileApps(t *testing.T) {
	for kind, files := range map[string]map[string]string{
		"browser":      {"package.json": `{"dependencies":{"react":"18"},"devDependencies":{"vite":"5"}}`},
		"react-native": {"package.json": `{"dependencies":{"react-native":"0.76.0"}}`},
		"flutter":      {"pubspec.yaml": "dependencies:\n  flutter:\n    sdk: flutter\n"},
	} {
		t.Run(kind, func(t *testing.T) {
			api := initAPI(t, initToken)
			h := newHarness(t)
			h.useAPI(api.server)
			h.app.Dir = projectDir(t, files)

			if code := h.run("init", "--yes"); code != exitOK {
				t.Fatalf("exit %d: %s", code, h.err.String())
			}

			if _, err := os.Stat(filepath.Join(h.app.Dir, ".env")); err == nil {
				t.Fatal("the ingest token was written for an app that ships to users")
			}

			if made := api.got("POST", "/sources"); len(made) != 1 || !strings.Contains(string(made[0].body), `"platform":"`+kind+`"`) {
				t.Fatalf("made %+v", made)
			}

			mustContain(t, "stdout", h.out.String(), "/sources/src_new/settings", "Sent a test line.")
		})
	}
}

func TestInitForTheAgentAndWhenTheInstallFails(t *testing.T) {
	api := initAPI(t, initToken)
	h := newHarness(t)
	h.useAPI(api.server)
	h.app.Dir = projectDir(t, nil)

	if code := h.run("init", "--yes"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	if made := api.got("POST", "/sources"); len(made) != 1 || string(made[0].body) != `{"name":"shop","platform":"docker"}` {
		t.Fatalf("made %+v", made)
	}

	if len(h.execs) != 0 {
		t.Fatalf("ran %v on a server that isn't this one", h.execs)
	}

	mustContain(t, "stdout", h.out.String(), "the agent is the way in", "install.sh | sudo TAILCOVE_TOKEN=your-source-token sh", "AbCd…wxyz; the whole token is in .env")
	mustNotContain(t, "stdout", h.out.String(), initToken)

	h = newHarness(t)
	h.useAPI(api.server)
	h.app.Dir = projectDir(t, map[string]string{"package.json": `{"name":"worker"}`})
	h.app.Exec = func(context.Context, string, string, ...string) error {
		return fmt.Errorf("exec: %q: %w", "npm", exec.ErrNotFound)
	}

	if code := h.run("init", "--yes"); code != exitFailure {
		t.Fatalf("exit %d", code)
	}

	mustContain(t, "stderr", h.err.String(), "npm isn't installed here")

	// The rest of the setup still happened.
	if got, _, _ := readEnvToken(filepath.Join(h.app.Dir, ".env")); got != initToken {
		t.Fatalf("the token in .env is %q", got)
	}
}

func TestInitWarnsWhenGitWouldCommitTheToken(t *testing.T) {
	api := initAPI(t, initToken)
	h := newHarness(t)
	h.useAPI(api.server)
	h.app.Dir = projectDir(t, map[string]string{"requirements.txt": ""})
	h.app.Git = func(_ context.Context, _ string, args ...string) (string, error) {
		if args[0] == "rev-parse" {
			return "true", nil
		}

		return "", fmt.Errorf("exit status 1")
	}

	if code := h.run("init", "--yes"); code != exitOK {
		t.Fatalf("exit %d", code)
	}

	mustContain(t, "stderr", h.err.String(), "add it to .gitignore")
}

func TestInitWithoutATerminalNeedsYes(t *testing.T) {
	h := newHarness(t)

	if code := h.run("init"); code != exitUsage {
		t.Fatalf("exit %d", code)
	}

	mustContain(t, "stderr", h.err.String(), "--yes")
}

func TestMaskToken(t *testing.T) {
	if got := maskToken(initToken); got != "AbCd…wxyz" {
		t.Fatal(got)
	}

	if got := maskToken("short"); got != "…" {
		t.Fatal(got)
	}
}
