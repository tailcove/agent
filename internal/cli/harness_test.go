package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncBuffer is a bytes.Buffer that pipe's reader goroutine and the test can
// share.
type syncBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buffer.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buffer.String()
}

// harness is an App wired to fakes: a clock that moves only when the command
// sleeps, an environment of its own, recorded browser opens and commands.
type harness struct {
	t   *testing.T
	app *App
	out *syncBuffer
	err *syncBuffer

	mu     sync.Mutex
	env    map[string]string
	clock  time.Time
	waits  []time.Duration
	opened []string
	execs  [][]string
	// onSleep runs at every sleep, with the number of sleeps so far; tests use
	// it to stop a command that would otherwise run forever (tail).
	onSleep func(n int)
	cancel  context.CancelFunc
}

func newHarness(t *testing.T) *harness {
	t.Helper()

	h := &harness{
		t:     t,
		out:   &syncBuffer{},
		err:   &syncBuffer{},
		env:   map[string]string{"XDG_CONFIG_HOME": t.TempDir()},
		clock: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC),
	}

	h.app = &App{
		Version:  "1.2.3",
		Stdin:    strings.NewReader(""),
		Stdout:   h.out,
		Stderr:   h.err,
		Getenv:   h.getenv,
		Now:      h.now,
		Sleep:    h.sleep,
		HTTP:     newHTTPClient(),
		Hostname: func() (string, error) { return "test-host", nil },
		HomeDir:  func() (string, error) { return "/home/test", nil },
		Dir:      t.TempDir(),
		GOOS:     "linux",
		OpenURL: func(page string) error {
			h.mu.Lock()
			defer h.mu.Unlock()

			h.opened = append(h.opened, page)

			return nil
		},
		Exec: func(_ context.Context, _ string, name string, args ...string) error {
			h.mu.Lock()
			defer h.mu.Unlock()

			h.execs = append(h.execs, append([]string{name}, args...))

			return nil
		},
		Git: func(context.Context, string, ...string) (string, error) {
			return "", errors.New("not a git repository")
		},
		timing: timing{
			tailInterval:   time.Second,
			pipeFlushAge:   time.Hour,
			pipeGrace:      50 * time.Millisecond,
			pipeFinalFlush: 2 * time.Second,
			pipeBackoff:    time.Millisecond,
			pipeRequest:    2 * time.Second,
			devRegister:    10 * time.Second,
			devDrain:       2 * time.Second,
			deployPoll:     10 * time.Second,
			retryBase:      time.Second,
			uploadBackoff:  time.Second,
		},
	}

	return h
}

func (h *harness) getenv(key string) string {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.env[key]
}

func (h *harness) setenv(key, value string) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.env[key] = value
}

func (h *harness) now() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.clock
}

func (h *harness) sleep(ctx context.Context, d time.Duration) error {
	h.mu.Lock()
	h.waits = append(h.waits, d)
	h.clock = h.clock.Add(d)
	n := len(h.waits)
	hook := h.onSleep
	h.mu.Unlock()

	if hook != nil {
		hook(n)
	}

	return ctx.Err()
}

func (h *harness) sleeps() []time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()

	return append([]time.Duration(nil), h.waits...)
}

// run runs the command line and returns the exit code. A command that a test
// stops through cancel ends as if Ctrl-C was pressed.
func (h *harness) run(args ...string) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h.mu.Lock()
	h.cancel = cancel
	h.mu.Unlock()

	return h.app.Main(ctx, args)
}

// stop is Ctrl-C.
func (h *harness) stop() {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.cancel != nil {
		h.cancel()
	}
}

// useAPI points the App at a fake API with a token from the environment.
func (h *harness) useAPI(server *httptest.Server) {
	h.setenv("TAILCOVE_API_URL", server.URL)
	h.setenv("TAILCOVE_API_TOKEN", "api-token")
}

// fakeAPI is a Tailcove API: handlers by "METHOD /path" (under /api/v1), and
// every request it got.
type fakeAPI struct {
	t        *testing.T
	server   *httptest.Server
	mu       sync.Mutex
	handlers map[string]http.HandlerFunc
	requests []recorded
}

type recorded struct {
	method string
	path   string
	query  map[string][]string
	header http.Header
	body   []byte
}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()

	api := &fakeAPI{t: t, handlers: map[string]http.HandlerFunc{}}

	api.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))

		api.mu.Lock()
		api.requests = append(api.requests, recorded{method: r.Method, path: r.URL.Path, query: r.URL.Query(), header: r.Header.Clone(), body: body})
		handler := api.handlers[r.Method+" "+strings.TrimPrefix(r.URL.Path, "/api/v1")]
		api.mu.Unlock()

		if handler == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]string{"code": "not_found", "message": "Resource not found."}})

			return
		}

		handler(w, r)
	}))

	t.Cleanup(api.server.Close)

	return api
}

func (f *fakeAPI) handle(route string, handler http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.handlers[route] = handler
}

func (f *fakeAPI) got(method, path string) []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()

	var matched []recorded

	for _, request := range f.requests {
		if request.method == method && request.path == "/api/v1"+path {
			matched = append(matched, request)
		}
	}

	return matched
}

// sources answers GET /sources with these sources.
func (f *fakeAPI) sources(listed ...sourceInfo) {
	f.handle("GET /sources", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"data": listed})
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func apiErrorBody(code, message string) map[string]any {
	return map[string]any{"error": map[string]string{"code": code, "message": message}}
}

// logLine is a row of GET /sources/{source}/logs.
func logLine(ts, level, host, message string) map[string]string {
	return map[string]string{"source_id": "src_1", "ts": ts, "level": level, "host": host, "message": message}
}

func mustContain(t *testing.T, what, text string, wants ...string) {
	t.Helper()

	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Fatalf("%s doesn't contain %q:\n%s", what, want, text)
		}
	}
}

func mustNotContain(t *testing.T, what, text string, unwanted ...string) {
	t.Helper()

	for _, word := range unwanted {
		if strings.Contains(text, word) {
			t.Fatalf("%s contains %q:\n%s", what, word, text)
		}
	}
}
