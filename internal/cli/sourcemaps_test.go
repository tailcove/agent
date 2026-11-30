package cli

import (
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func buildDir(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"dist/assets/app-3f9a1c.js.map":       `{"version":3,"file":"app-3f9a1c.js","mappings":"AAAA"}`,
		"dist/assets/app-3f9a1c.js":           "console.log(1)",
		"dist/assets/chunks/vendor.mjs.map":   `{"version":3,"mappings":"BBBB"}`,
		"dist/assets/server.cjs.map":          `{"version":3,"mappings":"CCCC"}`,
		"dist/assets/with space.js.map":       `{"version":3,"mappings":"DDDD"}`,
		"dist/assets/styles.css.map":          `{"version":3}`,
		"dist/assets/node_modules/dep.js.map": `{"version":3}`,
		"dist/assets/.cache/old.js.map":       `{"version":3}`,
		"dist/assets/.js.map":                 `{"version":3}`,
		"docs/readme.txt":                     "no maps here",
	})

	return dir
}

func TestFindSourceMapsMapsEachToItsURL(t *testing.T) {
	dir := filepath.Join(buildDir(t), "dist", "assets")

	maps, err := findSourceMaps(dir, "https://app.example.com/assets")
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		"app-3f9a1c.js.map":     "https://app.example.com/assets/app-3f9a1c.js",
		"chunks/vendor.mjs.map": "https://app.example.com/assets/chunks/vendor.mjs",
		"server.cjs.map":        "https://app.example.com/assets/server.cjs",
		"with space.js.map":     "https://app.example.com/assets/with%20space.js",
	}

	if len(maps) != len(want) {
		t.Fatalf("found %+v", maps)
	}

	for i, m := range maps {
		if want[m.rel] != m.url {
			t.Fatalf("%s maps to %q, want %q", m.rel, m.url, want[m.rel])
		}

		if i > 0 && maps[i-1].rel > m.rel {
			t.Fatal("not in a stable order")
		}
	}
}

func TestURLPrefix(t *testing.T) {
	good := map[string]string{
		"https://app.example.com/assets/": "https://app.example.com/assets",
		"http://localhost:5173":           "http://localhost:5173",
		"/assets/":                        "/assets",
		"/":                               "",
	}

	for text, want := range good {
		if got, err := urlPrefix(text); err != nil || got != want {
			t.Fatalf("%q: %q %v", text, got, err)
		}
	}

	for _, text := range []string{"", "app.example.com/assets", "ftp://x/y", "https://x/a?v=1", "assets"} {
		if _, err := urlPrefix(text); err == nil {
			t.Fatalf("%q was accepted", text)
		}
	}
}

// uploads is a fake of the source map endpoint: what each upload held, and an
// answer per file (by its url field) that the test can set.
type uploads struct {
	mu      sync.Mutex
	got     []map[string]string
	answers map[string][]http.HandlerFunc
}

func (u *uploads) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("not multipart: %v", err)

			return
		}

		file, header, err := r.FormFile("file")
		if err != nil {
			t.Errorf("no file: %v", err)

			return
		}

		content, _ := io.ReadAll(file)

		u.mu.Lock()
		u.got = append(u.got, map[string]string{
			"url": r.FormValue("url"), "release": r.FormValue("release"), "content": string(content),
			"filename": header.Filename, "type": header.Header.Get("Content-Type"), "key": r.Header.Get("Idempotency-Key"),
		})

		var answer http.HandlerFunc

		if queue := u.answers[r.FormValue("url")]; len(queue) > 0 {
			answer, u.answers[r.FormValue("url")] = queue[0], queue[1:]
		}
		u.mu.Unlock()

		if answer != nil {
			answer(w, r)

			return
		}

		writeJSON(w, http.StatusCreated, map[string]any{"id": "smap_1", "url_path": "/assets/x.js", "size": len(content)})
	}
}

func TestSourcemapsUploadSendsEachMapWithItsURL(t *testing.T) {
	api := newFakeAPI(t)
	fake := &uploads{}
	api.handle("POST /sources/src_1/sourcemaps", fake.handler(t))

	h := newHarness(t)
	h.useAPI(api.server)
	h.app.Dir = buildDir(t)

	if code := h.run("sourcemaps", "upload", "dist/assets", "--source", "src_1", "--url-prefix", "https://app.example.com/assets/", "--release", "abc123"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	if len(fake.got) != 4 {
		t.Fatalf("uploaded %d", len(fake.got))
	}

	first := fake.got[0]
	if first["url"] != "https://app.example.com/assets/app-3f9a1c.js" || first["release"] != "abc123" || first["filename"] != "app-3f9a1c.js.map" ||
		first["type"] != "application/json" || !strings.Contains(first["content"], `"mappings":"AAAA"`) || first["key"] == "" {
		t.Fatalf("the first upload: %v", first)
	}

	mustContain(t, "stdout", h.out.String(), "Uploaded 4 source maps (")
}

func TestSourcemapsUploadRetriesAndReportsWhatFailed(t *testing.T) {
	api := newFakeAPI(t)
	fake := &uploads{answers: map[string][]http.HandlerFunc{
		"/assets/app-3f9a1c.js":     {status(http.StatusBadGateway)},
		"/assets/chunks/vendor.mjs": {status(http.StatusTooManyRequests, "Retry-After", "3")},
		"/assets/server.cjs": {func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": map[string]any{"code": "validation_failed", "message": "The file is not a source map.", "details": map[string]any{"file": []string{"The file is not a source map."}}}})
		}},
	}}
	api.handle("POST /sources/src_1/sourcemaps", fake.handler(t))

	h := newHarness(t)
	h.useAPI(api.server)
	h.app.Dir = buildDir(t)

	if code := h.run("sourcemaps", "upload", "dist/assets", "--source", "src_1", "--url-prefix", "/assets"); code != exitFailure {
		t.Fatalf("exit %d", code)
	}

	// The 502 and the 429 were tried again; the map the API refused was not.
	if len(fake.got) != 6 {
		t.Fatalf("%d uploads", len(fake.got))
	}

	if fake.got[0]["key"] != fake.got[1]["key"] {
		t.Fatal("a retry of an upload had another Idempotency-Key")
	}

	if waits := h.sleeps(); len(waits) != 2 || waits[0] != time.Second || waits[1] != 3*time.Second {
		t.Fatalf("waits %v: wanted the backoff, then the Retry-After", waits)
	}

	mustContain(t, "stdout", h.out.String(), "Uploaded 3 source maps", "1 failed:", "server.cjs.map: The file is not a source map.")
}

func TestSourcemapsUploadStopsAtThePlanLimit(t *testing.T) {
	api := newFakeAPI(t)
	fake := &uploads{answers: map[string][]http.HandlerFunc{
		"/assets/app-3f9a1c.js": {func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusTooManyRequests, apiErrorBody("limit_reached", "Your plan keeps 50 source maps."))
		}},
	}}
	api.handle("POST /sources/src_1/sourcemaps", fake.handler(t))

	h := newHarness(t)
	h.useAPI(api.server)
	h.app.Dir = buildDir(t)

	if code := h.run("sourcemaps", "upload", "dist/assets", "--source", "src_1", "--url-prefix", "/assets"); code != exitFailure {
		t.Fatalf("exit %d", code)
	}

	if len(fake.got) != 1 || len(h.sleeps()) != 0 {
		t.Fatalf("%d uploads, waits %v", len(fake.got), h.sleeps())
	}

	mustContain(t, "stdout", h.out.String(), "Your plan keeps 50 source maps.", "3 more files not tried after that.")
}

func TestSourcemapsDryRunAndMistakes(t *testing.T) {
	h := newHarness(t)
	h.app.Dir = buildDir(t)

	// A dry run needs no login and sends nothing.
	if code := h.run("sourcemaps", "upload", "dist/assets", "--url-prefix", "https://cdn.example.com/a", "--dry-run"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	mustContain(t, "stdout", h.out.String(), "chunks/vendor.mjs.map -> https://cdn.example.com/a/chunks/vendor.mjs", "Would upload 4 source maps")

	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{args: []string{"sourcemaps", "upload", "dist/assets"}, code: exitUsage, want: "--url-prefix is needed"},
		{args: []string{"sourcemaps", "upload", "--url-prefix", "/a"}, code: exitUsage, want: "which directory"},
		{args: []string{"sourcemaps", "download", "dist"}, code: exitUsage, want: "sourcemaps upload DIR"},
		{args: []string{"sourcemaps", "upload", "nowhere", "--url-prefix", "/a"}, code: exitFailure, want: "isn't a directory"},
		{args: []string{"sourcemaps", "upload", "docs", "--url-prefix", "/a"}, code: exitFailure, want: "no .js.map"},
	} {
		h := newHarness(t)
		h.app.Dir = buildDir(t)

		if code := h.run(tc.args...); code != tc.code {
			t.Fatalf("%q exited %d", tc.args, code)
		}

		mustContain(t, "stderr", h.err.String(), tc.want)
	}
}
