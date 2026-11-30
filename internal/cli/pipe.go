package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tailcove/agent/internal/config"
	"github.com/tailcove/agent/internal/mask"
)

const (
	// A batch is sent at 500 lines, 1 MB of text or when its oldest line is a
	// second old, whichever comes first; the ingest endpoint takes up to 1000
	// lines and 5 MB per request.
	pipeBatchLines = 500
	pipeBatchBytes = 1 << 20
	pipeMaxBody    = 4 << 20
	// pipeMaxLine is where the ingest endpoint cuts a message; the rest of a
	// longer line is passed through but not kept.
	pipeMaxLine = 64 << 10
	// While Tailcove is slow or down, up to this much waits to be sent; past
	// it, new lines are dropped (and counted) so memory stays bounded.
	pipeQueueLines = 10000
	pipeQueueBytes = 16 << 20
	// pipeAttempts is how often a batch is tried while Tailcove answers;
	// once it hasn't, every batch is tried once until one gets through.
	pipeAttempts   = 4
	pipeMaxWait    = 30 * time.Second
	truncationMark = "… [truncated]"
)

func (a *App) pipe(ctx context.Context, g globals, args []string) error {
	fs := newFlags("pipe", &g)
	levelFlag := fs.String("level", "", "")
	hostFlag := fs.String("host", "", "")
	endpointFlag := fs.String("endpoint", "", "")

	if _, done, err := a.parse(fs, &g, args, 0); done || err != nil {
		return err
	}

	level, err := parseLevel("pipe", *levelFlag)
	if err != nil {
		return err
	}

	// The ingest token, not an API token: --token here is the source's token.
	token := firstNonEmpty(g.token, a.Getenv("TAILCOVE_SOURCE_TOKEN"))
	if token == "" {
		return usageError("pipe", "no ingest token: set TAILCOVE_SOURCE_TOKEN to the source's token, or pass --token")
	}

	endpoint, err := a.pipeEndpoint(g, *endpointFlag)
	if err != nil {
		return err
	}

	masker, err := a.secretMasker("pipe")
	if err != nil {
		return err
	}

	if a.IgnoreSIGPIPE != nil {
		a.IgnoreSIGPIPE()
	}

	p := a.newPiper("tailcove pipe", endpoint, token, firstNonEmpty(*hostFlag, a.hostname()), level, masker)
	p.tokenHint = "; check TAILCOVE_SOURCE_TOKEN"

	return p.run(ctx)
}

// parseLevel reads --level: empty, or one of the levels the endpoint knows.
func parseLevel(command, value string) (string, error) {
	if value == "" {
		return "", nil
	}

	level := normalizeLevel(value)
	if level == "" {
		return "", usageError(command, "--level %q isn't a level (debug, info, notice, warning, error, critical, alert, emergency)", value)
	}

	return level, nil
}

// secretMasker is what masks secrets in the lines sent, or nil when
// TAILCOVE_MASK_SECRETS turns that off.
func (a *App) secretMasker(command string) (*mask.Masker, error) {
	if value := a.Getenv("TAILCOVE_MASK_SECRETS"); value != "" {
		on, err := config.ParseBool(value)
		if err != nil {
			return nil, usageError(command, "TAILCOVE_MASK_SECRETS: %v", err)
		}

		if !on {
			return nil, nil
		}
	}

	return mask.New(splitList(a.Getenv("TAILCOVE_SECRET_KEYS"))), nil
}

func (a *App) newPiper(name, endpoint, token, host, level string, masker *mask.Masker) *piper {
	return &piper{
		app:      a,
		name:     name,
		endpoint: endpoint,
		token:    token,
		host:     host,
		level:    level,
		masker:   masker,
		queue:    newLineQueue(pipeQueueLines, pipeQueueBytes),
	}
}

// pipeEndpoint is --endpoint, TAILCOVE_ENDPOINT, or the ingest endpoint of
// the API in use.
func (a *App) pipeEndpoint(g globals, flagValue string) (string, error) {
	if raw := firstNonEmpty(flagValue, a.Getenv("TAILCOVE_ENDPOINT")); raw != "" {
		endpoint, err := normalizeIngest(raw)
		if err != nil {
			return "", usageError("pipe", "the ingest endpoint: %v", err)
		}

		return endpoint, nil
	}

	s, err := a.session(g)
	if err != nil {
		return "", err
	}

	return ingestEndpoint(s.api), nil
}

// piper is one tailcove pipe: a reader that copies stdin to stdout and queues
// each line, and a sender that posts the queue in batches.
type piper struct {
	app       *App
	name      string // what its notices start with: tailcove pipe, tailcove dev
	tokenHint string // added to the notice that the ingest token was refused
	endpoint  string
	token     string
	host      string
	level     string
	masker    *mask.Masker
	queue     *lineQueue

	// Only the sender touches these; run reads them after the sender is done.
	failing     bool  // the last batch didn't get through
	refused     bool  // the token was refused: nothing is sent any more
	lost        int64 // lines that were taken from the queue and not delivered
	droppedFrom int64 // lines dropped in all when the current outage began
}

type pipeLine struct {
	text      string
	truncated bool
	at        time.Time
	stream    string // stdout or stderr for tailcove dev, empty for pipe
}

func (p *piper) run(ctx context.Context) error {
	read := make(chan error, 1)

	go func() { read <- p.read(p.app.Stdin, p.app.Stdout) }()

	finish := p.startSending()

	select {
	case err := <-read:
		if err != nil {
			p.app.notice("%s: reading stdin failed: %v", p.name, err)
		}
	case <-ctx.Done():
		// Ctrl-C reaches the program that writes to the pipe too: give it a
		// moment to write its last lines and close its end.
		grace := time.NewTimer(p.app.timing.pipeGrace)

		select {
		case <-read:
		case <-grace.C:
		}

		grace.Stop()
	}

	finish()

	return nil
}

// startSending starts the sender. finish stops it once what is queued has
// been sent (or pipeFinalFlush has passed) and says how many lines were lost.
func (p *piper) startSending() (finish func()) {
	ctx, stop := context.WithCancel(context.Background())
	sent := make(chan struct{})

	go p.send(ctx, sent)

	return func() {
		stop()
		<-sent

		if dropped := p.dropped(); dropped > 0 {
			p.app.notice("%s: %s couldn't be sent to Tailcove", p.name, plural(int(dropped), "line"))
		}
	}
}

// read copies in to out as it comes, a line at a time, and queues each line.
// Output is flushed whenever no more input is waiting, so a line shows as soon
// as it is read. When out goes away (tailcove pipe | head), reading and
// sending go on.
func (p *piper) read(in io.Reader, out io.Writer) error {
	reader := bufio.NewReaderSize(in, 64<<10)
	writer := bufio.NewWriterSize(out, 64<<10)
	broken := false

	gone := func(err error) {
		broken = true
		p.app.notice("%s: can't write to stdout any more (%v); still sending lines", p.name, err)
	}

	write := func(chunk []byte) {
		if broken {
			return
		}

		if _, err := writer.Write(chunk); err != nil {
			gone(err)
		}
	}

	flush := func() {
		if broken {
			return
		}

		if err := writer.Flush(); err != nil {
			gone(err)
		}
	}

	var line []byte

	truncated := false

	for {
		chunk, err := reader.ReadSlice('\n')

		if len(chunk) > 0 {
			write(chunk)

			if room := pipeMaxLine - len(line); room >= len(chunk) {
				line = append(line, chunk...)
			} else {
				line = append(line, chunk[:max(room, 0)]...)
				truncated = true
			}
		}

		// A line ends at a newline, or at the end of the input when it has no
		// newline of its own.
		if err == nil || (!errors.Is(err, bufio.ErrBufferFull) && len(line) > 0) {
			p.enqueue(line, truncated, "")
			line, truncated = line[:0], false
		}

		if reader.Buffered() == 0 {
			flush()
		}

		switch {
		case err == nil, errors.Is(err, bufio.ErrBufferFull):
			continue
		case err == io.EOF:
			flush()

			return nil
		default:
			flush()

			return err
		}
	}
}

func (p *piper) enqueue(raw []byte, truncated bool, stream string) {
	text := strings.TrimRight(string(raw), "\r\n")
	if strings.TrimSpace(text) == "" {
		return
	}

	if !p.queue.push(pipeLine{text: text, truncated: truncated, at: p.app.Now(), stream: stream}) {
		p.queue.dropped.Add(1)
	}
}

// send posts batches until ctx ends, then tries once more to send what is
// left, for at most pipeFinalFlush.
func (p *piper) send(ctx context.Context, done chan<- struct{}) {
	defer close(done)

	tick := time.NewTicker(max(p.app.timing.pipeFlushAge/4, 10*time.Millisecond))
	defer tick.Stop()

	for {
		for ctx.Err() == nil && p.queue.ready(p.app.Now(), p.app.timing.pipeFlushAge) {
			batch := p.queue.take(pipeBatchLines, pipeBatchBytes)

			if rest := p.deliverAll(ctx, batch); len(rest) > 0 {
				p.queue.pushFront(rest)
			}
		}

		select {
		case <-ctx.Done():
			p.flushAll()

			return
		case <-p.queue.wake:
		case <-tick.C:
		}
	}
}

func (p *piper) flushAll() {
	ctx, cancel := context.WithTimeout(context.Background(), p.app.timing.pipeFinalFlush)
	defer cancel()

	for {
		batch := p.queue.take(pipeBatchLines, pipeBatchBytes)
		if len(batch) == 0 {
			return
		}

		if rest := p.deliverAll(ctx, batch); len(rest) > 0 {
			p.lost += int64(len(rest) + p.queue.size())

			return
		}
	}
}

// deliverAll sends a batch, in smaller pieces when its lines encode to more
// than the endpoint takes, and returns the lines it didn't get to before ctx
// ended.
func (p *piper) deliverAll(ctx context.Context, batch []pipeLine) []pipeLine {
	for len(batch) > 0 {
		n := len(batch)
		body := p.encode(batch[:n])

		for len(body) > pipeMaxBody && n > 1 {
			n /= 2
			body = p.encode(batch[:n])
		}

		if !p.deliver(ctx, batch[:n], body) {
			return batch
		}

		batch = batch[n:]
	}

	return nil
}

// deliver posts one request's worth of lines. It returns false only when ctx
// ended before they were either accepted or given up on.
func (p *piper) deliver(ctx context.Context, batch []pipeLine, body []byte) bool {
	if p.refused {
		p.lost += int64(len(batch))

		return true
	}

	attempts := pipeAttempts
	if p.failing {
		attempts = 1
	}

	wait := p.app.timing.pipeBackoff
	reason := ""

	for attempt := 1; attempt <= attempts; attempt++ {
		status, retryAfter, err := p.post(ctx, body)

		if ctx.Err() != nil {
			return false
		}

		switch {
		case err == nil && status >= 200 && status < 300:
			if p.failing {
				p.app.notice("%s: sending again (%s dropped meanwhile)", p.name, plural(int(p.dropped()-p.droppedFrom), "line"))
			}

			p.failing = false

			return true
		case err == nil && (status == http.StatusUnauthorized || status == http.StatusForbidden):
			p.app.notice("%s: the ingest token was refused (HTTP %d), so no lines are sent%s", p.name, status, p.tokenHint)

			p.refused = true
			p.lost += int64(len(batch))

			return true
		case err == nil && (status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge || status == http.StatusUnprocessableEntity):
			p.app.notice("%s: Tailcove refused %s (HTTP %d); they were dropped", p.name, plural(len(batch), "line"), status)

			p.lost += int64(len(batch))

			return true
		case err != nil:
			reason = err.Error()
		default:
			reason = fmt.Sprintf("HTTP %d", status)
		}

		if attempt == attempts {
			break
		}

		delay := min(max(wait, retryAfter), pipeMaxWait)
		if p.app.Sleep(ctx, delay) != nil {
			return false
		}

		wait *= 2
	}

	if !p.failing {
		p.app.notice("%s: can't send to Tailcove (%s); lines are dropped until it answers", p.name, reason)

		p.failing, p.droppedFrom = true, p.dropped()
	}

	p.lost += int64(len(batch))

	return true
}

// dropped is every line that won't reach Tailcove: refused or undelivered
// batches, and lines the full queue had no room for.
func (p *piper) dropped() int64 {
	return p.lost + p.queue.dropped.Load()
}

func (p *piper) post(ctx context.Context, body []byte) (int, time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, p.app.timing.pipeRequest)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, 0, err
	}

	request.Header.Set("Authorization", "Bearer "+p.token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", p.app.userAgent())

	response, err := p.app.HTTP.Do(request)
	if err != nil {
		return 0, 0, plainNetworkError(err)
	}

	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))

	return response.StatusCode, parseRetryAfter(response.Header.Get("Retry-After")), nil
}

func (p *piper) encode(batch []pipeLine) []byte {
	entries := make([]map[string]any, len(batch))

	for i, line := range batch {
		entries[i] = p.entry(line)
	}

	encoded, err := json.Marshal(entries)
	if err != nil {
		return []byte("[]")
	}

	return encoded
}

var terminalCodes = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)")

// entry turns a line into what the ingest endpoint takes. A line that is a
// JSON object keeps its fields: the ones the endpoint knows by name stay on
// top, every other one goes into context, where a query can find it. Any
// other line becomes a message with the level it shows. Terminal color codes
// are dropped first and secrets masked.
func (p *piper) entry(line pipeLine) map[string]any {
	text := terminalCodes.ReplaceAllString(line.text, "")

	if p.masker != nil {
		text = p.masker.Line(text)
	}

	if !line.truncated {
		if object := jsonObject(text); object != nil {
			return p.objectEntry(object, text, line.at, line.stream)
		}
	}

	message := text
	if line.truncated {
		message = cutText(message, pipeMaxLine-len(truncationMark)) + truncationMark
	}

	entry := map[string]any{
		"message": message,
		"level":   p.levelOf(message),
		"ts":      line.at.UTC().Format(time.RFC3339Nano),
		"host":    p.host,
	}

	if line.stream != "" {
		entry["context"] = map[string]any{"stream": line.stream}
	}

	return entry
}

// objectEntry is the entry of a line that is a JSON object. A stream (from
// tailcove dev) goes into context, unless the line has a stream field itself.
func (p *piper) objectEntry(object map[string]any, text string, at time.Time, stream string) map[string]any {
	take := func(keys ...string) (any, bool) {
		for _, key := range keys {
			if value, ok := object[key]; ok && value != nil {
				delete(object, key)

				return value, true
			}
		}

		return nil, false
	}

	entry := map[string]any{}

	message, hasMessage := take("message", "msg", "log")
	if !hasMessage {
		if event, ok := object["event"].(string); ok {
			delete(object, "event")

			message, hasMessage = event, true
		}
	}

	if !hasMessage {
		message = text
	}

	entry["message"] = message

	switch level, has := take("level", "severity"); {
	case p.level != "":
		entry["level"] = p.level
	case has:
		if name, ok := jsonLevel(level); ok {
			entry["level"] = name
		}
	default:
		if words, ok := message.(string); ok {
			entry["level"] = orDefault(guessLevel(words), "info")
		}
	}

	if ts, has := take("ts", "timestamp", "time", "date"); has {
		entry["ts"] = ts
	} else {
		entry["ts"] = at.UTC().Format(time.RFC3339Nano)
	}

	if host, has := take("host", "hostname"); has {
		entry["host"] = host
	} else {
		entry["host"] = p.host
	}

	context := map[string]any{}

	if given, has := take("context"); has {
		if fields, ok := given.(map[string]any); ok {
			context = fields
		} else {
			context["context"] = given
		}
	}

	for key, value := range object {
		if _, taken := context[key]; !taken {
			context[key] = value
		}
	}

	if _, taken := context["stream"]; stream != "" && !taken {
		context["stream"] = stream
	}

	if len(context) > 0 {
		entry["context"] = context
	}

	return entry
}

func (p *piper) levelOf(message string) string {
	if p.level != "" {
		return p.level
	}

	return orDefault(guessLevel(message), "info")
}

// jsonObject is a line decoded as one JSON object, numbers kept as written,
// or nil when the line is anything else.
func jsonObject(text string) map[string]any {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "{") || !strings.HasSuffix(trimmed, "}") {
		return nil
	}

	decoder := json.NewDecoder(strings.NewReader(trimmed))
	decoder.UseNumber()

	var object map[string]any
	if decoder.Decode(&object) != nil || object == nil {
		return nil
	}

	if _, err := decoder.Token(); err != io.EOF {
		return nil
	}

	return object
}

// cutText cuts text to at most n bytes without splitting a character.
func cutText(text string, n int) string {
	if len(text) <= n {
		return text
	}

	for n > 0 && n < len(text) && text[n]&0xC0 == 0x80 {
		n--
	}

	return text[:n]
}

func splitList(value string) []string {
	var items []string

	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}

	return items
}

// lineQueue holds the lines waiting to be sent, bounded by count and bytes.
type lineQueue struct {
	mu       sync.Mutex
	lines    []pipeLine
	bytes    int
	maxLines int
	maxBytes int

	wake    chan struct{}
	dropped atomic.Int64
}

func newLineQueue(maxLines, maxBytes int) *lineQueue {
	return &lineQueue{maxLines: maxLines, maxBytes: maxBytes, wake: make(chan struct{}, 1)}
}

// push adds a line, or returns false when the queue is full.
func (q *lineQueue) push(line pipeLine) bool {
	q.mu.Lock()

	if len(q.lines) >= q.maxLines || q.bytes+len(line.text) > q.maxBytes {
		q.mu.Unlock()

		return false
	}

	q.lines = append(q.lines, line)
	q.bytes += len(line.text)
	full := len(q.lines) >= pipeBatchLines || q.bytes >= pipeBatchBytes
	q.mu.Unlock()

	// The sender wakes for a full batch; a partial one waits for its tick.
	if full {
		select {
		case q.wake <- struct{}{}:
		default:
		}
	}

	return true
}

// pushFront puts back a batch that could not be sent yet, ahead of newer lines.
func (q *lineQueue) pushFront(batch []pipeLine) {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.lines = append(append([]pipeLine{}, batch...), q.lines...)

	for _, line := range batch {
		q.bytes += len(line.text)
	}
}

// take removes up to maxLines lines and about maxBytes of text, at least one
// line when there is one.
func (q *lineQueue) take(maxLines, maxBytes int) []pipeLine {
	q.mu.Lock()
	defer q.mu.Unlock()

	n, size := 0, 0

	for n < len(q.lines) && n < maxLines {
		if n > 0 && size+len(q.lines[n].text) > maxBytes {
			break
		}

		size += len(q.lines[n].text)
		n++
	}

	batch := append([]pipeLine(nil), q.lines[:n]...)
	q.lines = q.lines[n:]
	q.bytes -= size

	return batch
}

// ready says whether a batch should go now: a full one, or one whose oldest
// line has waited long enough.
func (q *lineQueue) ready(now time.Time, age time.Duration) bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	if len(q.lines) == 0 {
		return false
	}

	return len(q.lines) >= pipeBatchLines || q.bytes >= pipeBatchBytes || now.Sub(q.lines[0].at) >= age
}

func (q *lineQueue) size() int {
	q.mu.Lock()
	defer q.mu.Unlock()

	return len(q.lines)
}
