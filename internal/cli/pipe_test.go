package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeIngest is the ingest endpoint: every batch it took, and the status it
// answers with.
type fakeIngest struct {
	server  *httptest.Server
	mu      sync.Mutex
	batches [][]map[string]any
	auths   []string
	calls   atomic.Int32
	status  atomic.Int32
	hang    chan struct{} // when set, requests wait for it to close
}

func newFakeIngest(t *testing.T, status int) *fakeIngest {
	t.Helper()

	f := &fakeIngest{}
	f.status.Store(int32(status))

	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)

		if f.hang != nil {
			select {
			case <-f.hang:
			case <-r.Context().Done():
			}

			return
		}

		if r.URL.Path != "/api/v1/logs" {
			t.Errorf("posted to %s", r.URL.Path)
		}

		decoder := json.NewDecoder(r.Body)
		decoder.UseNumber()

		var batch []map[string]any
		if err := decoder.Decode(&batch); err != nil {
			t.Errorf("not a JSON array: %v", err)
		}

		code := int(f.status.Load())

		if code >= 200 && code < 300 {
			f.mu.Lock()
			f.batches = append(f.batches, batch)
			f.auths = append(f.auths, r.Header.Get("Authorization"))
			f.mu.Unlock()
		}

		w.WriteHeader(code)
	}))

	t.Cleanup(f.server.Close)

	return f
}

func (f *fakeIngest) lines() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()

	var all []map[string]any

	for _, batch := range f.batches {
		all = append(all, batch...)
	}

	return all
}

func (f *fakeIngest) batchSizes() []int {
	f.mu.Lock()
	defer f.mu.Unlock()

	sizes := make([]int, len(f.batches))
	for i, batch := range f.batches {
		sizes[i] = len(batch)
	}

	return sizes
}

func pipeHarness(t *testing.T, ingest *fakeIngest, stdin io.Reader) *harness {
	t.Helper()

	h := newHarness(t)
	h.app.Stdin = stdin
	h.setenv("TAILCOVE_SOURCE_TOKEN", "ingest-token")

	if ingest != nil {
		h.setenv("TAILCOVE_ENDPOINT", ingest.server.URL)
	}

	return h
}

func TestPipePassesEverythingThroughAndSendsItInBatches(t *testing.T) {
	var input strings.Builder

	for i := 0; i < 1200; i++ {
		fmt.Fprintf(&input, "line %d\n", i)
	}

	input.WriteString("\n   \nERROR something broke\nthe last line has no newline")

	ingest := newFakeIngest(t, http.StatusAccepted)
	h := pipeHarness(t, ingest, strings.NewReader(input.String()))

	if code := h.run("pipe"); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}

	if h.out.String() != input.String() {
		t.Fatal("stdout is not stdin")
	}

	lines := ingest.lines()
	if len(lines) != 1202 {
		t.Fatalf("sent %d lines, want 1202 (blank ones are not sent)", len(lines))
	}

	for _, size := range ingest.batchSizes() {
		if size > pipeBatchLines {
			t.Fatalf("a batch of %d lines", size)
		}
	}

	for i := 0; i < 1200; i++ {
		if lines[i]["message"] != fmt.Sprintf("line %d", i) || lines[i]["level"] != "info" || lines[i]["host"] != "test-host" || lines[i]["ts"] == "" {
			t.Fatalf("line %d is %v", i, lines[i])
		}
	}

	if lines[1200]["message"] != "ERROR something broke" || lines[1200]["level"] != "error" {
		t.Fatalf("the error line is %v", lines[1200])
	}

	if lines[1201]["message"] != "the last line has no newline" {
		t.Fatalf("the last line is %v", lines[1201])
	}

	for _, auth := range ingest.auths {
		if auth != "Bearer ingest-token" {
			t.Fatalf("sent with %q", auth)
		}
	}
}

func TestPipeSendsALineOnceItIsOldEnoughWithoutWaitingForTheEnd(t *testing.T) {
	ingest := newFakeIngest(t, http.StatusAccepted)
	reader, writer := io.Pipe()

	h := pipeHarness(t, ingest, reader)
	h.app.timing.pipeFlushAge = 20 * time.Millisecond
	h.app.Now = time.Now // a line's age is measured on the real clock

	done := make(chan int)

	go func() { done <- h.run("pipe", "--level", "warn", "--host", "batch-7") }()

	fmt.Fprintln(writer, "first")

	if !eventually(func() bool { return len(ingest.lines()) == 1 }) {
		t.Fatal("the first line wasn't sent while the input stayed open")
	}

	fmt.Fprintln(writer, "second")
	writer.Close()

	if code := <-done; code != exitOK {
		t.Fatalf("exit %d", code)
	}

	lines := ingest.lines()
	if len(lines) != 2 || lines[0]["level"] != "warning" || lines[0]["host"] != "batch-7" || lines[1]["message"] != "second" {
		t.Fatalf("sent %v", lines)
	}
}

func TestPipeNeverFailsOrStallsWhenTailcoveIsDown(t *testing.T) {
	input := strings.Repeat("a line that goes nowhere\n", 600)

	closed := newFakeIngest(t, http.StatusAccepted)
	closed.server.Close()

	hanging := newFakeIngest(t, http.StatusAccepted)
	hanging.hang = make(chan struct{})
	t.Cleanup(func() { close(hanging.hang) })

	failing := newFakeIngest(t, http.StatusServiceUnavailable)

	for name, ingest := range map[string]*fakeIngest{"unreachable": closed, "hanging": hanging, "503": failing} {
		t.Run(name, func(t *testing.T) {
			h := pipeHarness(t, ingest, strings.NewReader(input))
			h.app.timing.pipeRequest = 50 * time.Millisecond
			h.app.timing.pipeFinalFlush = 300 * time.Millisecond

			started := time.Now()

			if code := h.run("pipe"); code != exitOK {
				t.Fatalf("exit %d", code)
			}

			if took := time.Since(started); took > 5*time.Second {
				t.Fatalf("the pipe was held up for %s", took)
			}

			if h.out.String() != input {
				t.Fatal("stdout lost lines while Tailcove was down")
			}

			mustContain(t, "stderr", h.err.String(), "can't send to Tailcove", "lines are dropped until it answers", "600 lines couldn't be sent")

			if strings.Count(h.err.String(), "can't send to Tailcove") != 1 {
				t.Fatalf("the outage was reported more than once:\n%s", h.err.String())
			}
		})
	}
}

func TestPipeSaysWhenTailcoveAnswersAgain(t *testing.T) {
	ingest := newFakeIngest(t, http.StatusServiceUnavailable)
	reader, writer := io.Pipe()

	h := pipeHarness(t, ingest, reader)
	h.app.timing.pipeFlushAge = 20 * time.Millisecond
	h.app.Now = time.Now

	done := make(chan int)

	go func() { done <- h.run("pipe") }()

	fmt.Fprintln(writer, "lost in the outage")

	if !eventually(func() bool { return strings.Contains(h.err.String(), "can't send to Tailcove (HTTP 503)") }) {
		t.Fatalf("the outage wasn't reported: %s", h.err.String())
	}

	ingest.status.Store(http.StatusAccepted)
	fmt.Fprintln(writer, "sent after it")

	if !eventually(func() bool { return len(ingest.lines()) == 1 }) {
		t.Fatal("nothing was sent once Tailcove answered")
	}

	writer.Close()

	if code := <-done; code != exitOK {
		t.Fatalf("exit %d", code)
	}

	mustContain(t, "stderr", h.err.String(), "sending again (1 line dropped meanwhile)", "1 line couldn't be sent")

	if ingest.lines()[0]["message"] != "sent after it" {
		t.Fatalf("sent %v", ingest.lines())
	}
}

func TestPipeStopsSendingWhenTheTokenIsRefused(t *testing.T) {
	ingest := newFakeIngest(t, http.StatusUnauthorized)
	h := pipeHarness(t, ingest, strings.NewReader(strings.Repeat("x\n", 1500)))

	if code := h.run("pipe"); code != exitOK {
		t.Fatalf("exit %d", code)
	}

	if calls := ingest.calls.Load(); calls != 1 {
		t.Fatalf("%d requests after the token was refused", calls)
	}

	mustContain(t, "stderr", h.err.String(), "ingest token was refused (HTTP 401)", "1500 lines couldn't be sent")
}

func TestPipeRetriesAFailedBatchBeforeGivingUp(t *testing.T) {
	ingest := newFakeIngest(t, http.StatusAccepted)

	var calls atomic.Int32

	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= 2 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)

			return
		}

		ingest.server.Config.Handler.ServeHTTP(w, r)
	}))
	defer flaky.Close()

	h := pipeHarness(t, nil, strings.NewReader("one\ntwo\n"))
	h.setenv("TAILCOVE_ENDPOINT", flaky.URL)

	if code := h.run("pipe"); code != exitOK {
		t.Fatalf("exit %d", code)
	}

	if len(ingest.lines()) != 2 || calls.Load() != 3 {
		t.Fatalf("sent %v after %d calls", ingest.lines(), calls.Load())
	}

	mustNotContain(t, "stderr", h.err.String(), "couldn't be sent")
}

func TestPipeFlushesWhenStoppedWhileTheInputIsOpen(t *testing.T) {
	ingest := newFakeIngest(t, http.StatusAccepted)
	reader, writer := io.Pipe()
	defer writer.Close()

	h := pipeHarness(t, ingest, reader)

	go func() {
		fmt.Fprintln(writer, "said before Ctrl-C")

		if eventually(func() bool { return h.out.String() == "said before Ctrl-C\n" }) {
			h.stop()
		}
	}()

	if code := h.run("pipe"); code != exitOK {
		t.Fatalf("exit %d", code)
	}

	if lines := ingest.lines(); len(lines) != 1 || lines[0]["message"] != "said before Ctrl-C" {
		t.Fatalf("sent %v", lines)
	}
}

func TestPipeKeepsSendingWhenStdoutGoesAway(t *testing.T) {
	ingest := newFakeIngest(t, http.StatusAccepted)
	h := pipeHarness(t, ingest, strings.NewReader("one\ntwo\nthree\n"))
	h.app.Stdout = failingWriter{}

	if code := h.run("pipe"); code != exitOK {
		t.Fatalf("exit %d", code)
	}

	if len(ingest.lines()) != 3 {
		t.Fatalf("sent %d lines", len(ingest.lines()))
	}

	mustContain(t, "stderr", h.err.String(), "can't write to stdout any more")
}

func TestPipeCutsAHugeLineForTailcoveButNotForStdout(t *testing.T) {
	huge := strings.Repeat("é", 50000) // 100 000 bytes
	ingest := newFakeIngest(t, http.StatusAccepted)
	h := pipeHarness(t, ingest, strings.NewReader(huge+"\nafter\n"))

	if code := h.run("pipe"); code != exitOK {
		t.Fatalf("exit %d", code)
	}

	if h.out.String() != huge+"\nafter\n" {
		t.Fatal("stdout lost part of the long line")
	}

	lines := ingest.lines()
	message, _ := lines[0]["message"].(string)

	if len(lines) != 2 || len(message) > pipeMaxLine || !strings.HasSuffix(message, truncationMark) || !strings.HasPrefix(message, "éé") || lines[1]["message"] != "after" {
		t.Fatalf("sent %d lines, the first %d bytes", len(lines), len(message))
	}
}

func TestPipeMasksSecretsUnlessTurnedOff(t *testing.T) {
	cases := []struct {
		name   string
		value  string
		code   int
		masked bool
	}{
		{name: "on by default", code: exitOK, masked: true},
		{name: "off", value: "false", code: exitOK},
		{name: "on", value: "1", code: exitOK, masked: true},
		{name: "a loose value", value: "nope", code: exitUsage},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ingest := newFakeIngest(t, http.StatusAccepted)
			h := pipeHarness(t, ingest, strings.NewReader("login password=hunter2 ok\n"))
			h.setenv("TAILCOVE_MASK_SECRETS", tc.value)

			if code := h.run("pipe"); code != tc.code {
				t.Fatalf("exit %d: %s", code, h.err.String())
			}

			if tc.code != exitOK {
				return
			}

			// What reaches the terminal is the program's own output.
			if h.out.String() != "login password=hunter2 ok\n" {
				t.Fatalf("stdout %q", h.out.String())
			}

			message, _ := ingest.lines()[0]["message"].(string)
			if tc.masked != !strings.Contains(message, "hunter2") {
				t.Fatalf("sent %q", message)
			}
		})
	}
}

func TestPipeNeedsAnIngestToken(t *testing.T) {
	h := pipeHarness(t, nil, strings.NewReader("x\n"))
	h.setenv("TAILCOVE_SOURCE_TOKEN", "")
	h.setenv("TAILCOVE_API_TOKEN", "an-api-token-is-not-an-ingest-token")

	if code := h.run("pipe"); code != exitUsage {
		t.Fatalf("exit %d", code)
	}

	mustContain(t, "stderr", h.err.String(), "TAILCOVE_SOURCE_TOKEN")

	h = pipeHarness(t, nil, strings.NewReader("x\n"))
	if code := h.run("pipe", "--level", "loud"); code != exitUsage {
		t.Fatalf("a made-up level: exit %d", code)
	}
}

func TestPipeUsesTheIngestEndpointOfTheAPI(t *testing.T) {
	h := newHarness(t)

	for _, tc := range []struct{ api, endpoint, want string }{
		{api: "", want: "https://ingest.tailcove.dev/api/v1/logs"},
		{api: "http://localhost", want: "http://localhost/api/v1/logs"},
		{api: "https://tailcove.dev", endpoint: "https://ingest.example.com", want: "https://ingest.example.com/api/v1/logs"},
	} {
		h.setenv("TAILCOVE_API_URL", tc.api)
		h.setenv("TAILCOVE_ENDPOINT", tc.endpoint)

		got, err := h.app.pipeEndpoint(globals{}, "")
		if err != nil || got != tc.want {
			t.Fatalf("api %q endpoint %q: %q %v", tc.api, tc.endpoint, got, err)
		}
	}
}

func TestPipeEntries(t *testing.T) {
	at := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	p := &piper{host: "test-host"}

	cases := []struct {
		name  string
		level string
		line  pipeLine
		want  map[string]any
	}{
		{
			name: "plain text",
			line: pipeLine{text: "WARN disk 91% full", at: at},
			want: map[string]any{"message": "WARN disk 91% full", "level": "warning", "host": "test-host", "ts": "2026-11-30T12:00:00Z"},
		},
		{
			name: "terminal colors are dropped",
			line: pipeLine{text: "\x1b[31mERROR\x1b[0m boom", at: at},
			want: map[string]any{"message": "ERROR boom", "level": "error", "host": "test-host", "ts": "2026-11-30T12:00:00Z"},
		},
		{
			name: "pino keeps its fields",
			line: pipeLine{text: `{"level":30,"time":1764504000000,"pid":7,"hostname":"api-1","msg":"user signed up","user_id":5}`, at: at},
			want: map[string]any{"message": "user signed up", "level": "info", "ts": json.Number("1764504000000"), "host": "api-1", "context": map[string]any{"pid": json.Number("7"), "user_id": json.Number("5")}},
		},
		{
			name: "structlog's event, merged into its context",
			line: pipeLine{text: `{"event":"payment failed","level":"error","order":{"id":9},"context":{"trace_id":"abc"}}`, at: at},
			want: map[string]any{"message": "payment failed", "level": "error", "host": "test-host", "ts": "2026-11-30T12:00:00Z", "context": map[string]any{"trace_id": "abc", "order": map[string]any{"id": json.Number("9")}}},
		},
		{
			name: "a syslog number",
			line: pipeLine{text: `{"message":"disk failing","severity":3}`, at: at},
			want: map[string]any{"message": "disk failing", "level": "error", "host": "test-host", "ts": "2026-11-30T12:00:00Z"},
		},
		{
			name: "a context that isn't an object",
			line: pipeLine{text: `{"message":"x","context":"plain"}`, at: at},
			want: map[string]any{"message": "x", "level": "info", "host": "test-host", "ts": "2026-11-30T12:00:00Z", "context": map[string]any{"context": "plain"}},
		},
		{
			name: "an object without a message",
			line: pipeLine{text: `{"status":500,"path":"/checkout"}`, at: at},
			want: map[string]any{"message": `{"status":500,"path":"/checkout"}`, "level": "info", "host": "test-host", "ts": "2026-11-30T12:00:00Z", "context": map[string]any{"status": json.Number("500"), "path": "/checkout"}},
		},
		{
			name:  "--level wins",
			level: "critical",
			line:  pipeLine{text: `{"message":"x","level":"debug"}`, at: at},
			want:  map[string]any{"message": "x", "level": "critical", "host": "test-host", "ts": "2026-11-30T12:00:00Z"},
		},
		{
			name: "not quite JSON",
			line: pipeLine{text: `{"message": "x"} trailing`, at: at},
			want: map[string]any{"message": `{"message": "x"} trailing`, "level": "info", "host": "test-host", "ts": "2026-11-30T12:00:00Z"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p.level = tc.level

			if got := p.entry(tc.line); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got  %#v\nwant %#v", got, tc.want)
			}
		})
	}
}

func TestGuessLevel(t *testing.T) {
	cases := map[string]string{
		"[2026-11-30 12:00:00] production.ERROR: Undefined index":        "error",
		"2026/11/30 12:00:00 [error] 41#0: *1 open() failed":             "error",
		"[Sun Nov 30 12:00:00 2026] [core:warn] [pid 5] AH00098":         "warning",
		"E, [2026-11-30T12:00:00] ERROR -- : boom":                       "error",
		"2026-11-30 12:00:00.000  WARN 1 --- [main] o.s.Foo : slow":      "warning",
		"WARNING:root:disk almost full":                                  "warning",
		"time=2026-11-30T12:00:00Z level=debug msg=tick":                 "debug",
		`{"level":"warn","msg":"x"}`:                                     "warning",
		"info: server listening on :3000":                                "info",
		"Error: ENOENT: no such file or directory":                       "error",
		"fatal: not a git repository":                                    "critical",
		"panic: runtime error: index out of range":                       "emergency",
		"TypeError: Cannot read properties of undefined":                 "error",
		"Traceback (most recent call last):":                             "error",
		"  java.lang.IllegalStateException: closed":                      "error",
		"CRITICAL disk /dev/sda1 is failing":                             "critical",
		"<notice> rotated logs":                                          "notice",
		"GET /health 200 3ms":                                            "",
		"0 errors, 0 warnings":                                           "",
		"retrying after an error from upstream":                          "",
		"error_count=0 warn_threshold=5":                                 "",
		"user Information panel opened":                                  "",
		"Debugging session started":                                      "",
		strings.Repeat("x", 400) + " ERROR far past the start of a line": "",
	}

	for line, want := range cases {
		if got := guessLevel(line); got != want {
			t.Errorf("guessLevel(%q) = %q, want %q", line, got, want)
		}
	}
}

func TestLineQueueIsBounded(t *testing.T) {
	q := newLineQueue(3, 10)

	for _, text := range []string{"aaaa", "bbbb", "cc", "d"} {
		q.push(pipeLine{text: text})
	}

	if q.size() != 3 {
		t.Fatalf("held %d lines", q.size())
	}

	if q.push(pipeLine{text: "e"}) {
		t.Fatal("a full queue took a line")
	}

	batch := q.take(2, 100)
	if len(batch) != 2 || batch[0].text != "aaaa" || q.size() != 1 {
		t.Fatalf("took %v", batch)
	}

	q.pushFront(batch)

	if all := q.take(10, 100); len(all) != 3 || all[0].text != "aaaa" || all[2].text != "cc" {
		t.Fatalf("after putting back: %v", all)
	}

	// One line is always taken, however large.
	q.push(pipeLine{text: "0123456789"})

	if one := q.take(10, 1); len(one) != 1 {
		t.Fatalf("took %d", len(one))
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// eventually waits up to two seconds for cond.
func eventually(cond func() bool) bool {
	deadline := time.Now().Add(2 * time.Second)

	for time.Now().Before(deadline) {
		if cond() {
			return true
		}

		time.Sleep(5 * time.Millisecond)
	}

	return cond()
}
