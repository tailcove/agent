package cli

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	// tailOverlap is how far back each poll looks before the previous one
	// began: a line can become searchable a few seconds after its time (the
	// client batches it, the ingest buffer drains, clocks differ), and the
	// overlap is how late it may be and still be printed. Lines seen twice
	// are printed once.
	tailOverlap = 10 * time.Second
	// tailAhead lets lines from a clock that runs a little fast show at once.
	tailAhead = 5 * time.Minute
	// tailPageSize is the API's largest page; tailMaxPages bounds one poll.
	tailPageSize = 500
	tailMaxPages = 3
	// tailMaxBackoff bounds the wait between polls while Tailcove can't be reached.
	tailMaxBackoff = 30 * time.Second
	// tailRequestTimeout keeps one stuck request from stalling the tail.
	tailRequestTimeout = 15 * time.Second
)

func (a *App) tail(ctx context.Context, g globals, args []string) error {
	fs := newFlags("tail", &g)
	asJSON := fs.Bool("json", false, "")
	utc := fs.Bool("utc", false, "")
	named := fs.String("source", "", "")

	var backlog int

	fs.IntVar(&backlog, "n", 10, "")
	fs.IntVar(&backlog, "lines", 10, "")

	positional, done, err := a.parse(fs, &g, args, anyArgs)
	if done || err != nil {
		return err
	}

	if backlog < 0 || backlog > tailPageSize {
		return usageError("tail", "--lines takes 0 to %d", tailPageSize)
	}

	s, err := a.session(g)
	if err != nil {
		return err
	}

	c, err := s.client(a)
	if err != nil {
		return err
	}

	source, rest, err := a.resolveSource(ctx, c, "tail", *named, positional)
	if err != nil {
		return err
	}

	t := &tailer{
		app:     a,
		client:  c,
		source:  source.ID,
		query:   joinQuery(rest),
		printer: a.newPrinter(*asJSON, *utc, "15:04:05.000"),
		seen:    map[string]int{},
		seenAt:  map[string]time.Time{},
	}

	header := "Tailing " + source.label()
	if t.query != "" {
		header += " for " + t.query
	}

	a.notice("%s (Ctrl-C to stop)", header)

	// The source was found once, above; every poll uses its id.
	return notFound(t.run(ctx, backlog), source)
}

// tailer polls a source's lines and prints the ones it has not printed yet,
// oldest first.
type tailer struct {
	app     *App
	client  *client
	source  string
	query   string
	printer *printer

	// floor: lines from before it are from before the tail began (other than
	// the backlog it starts with). since: where the next poll's window begins.
	floor time.Time
	since time.Time

	// seen counts the lines printed per key, while their time is still inside
	// the window a poll may return.
	seen   map[string]int
	seenAt map[string]time.Time

	failures  int
	lost      bool
	floodedAt time.Time
}

// run prints the backlog, then polls until ctx ends (Ctrl-C), which is the
// normal way for a tail to stop. Only an answer that will not change by
// trying again (the token refused, no such source, a query the API rejects)
// ends it with an error.
func (t *tailer) run(ctx context.Context, backlog int) error {
	start := t.app.Now()
	t.floor, t.since = start, start

	if backlog > 0 {
		if err := t.printBacklog(ctx, start, backlog); err != nil {
			if wait, ok := t.recoverable(err); ok {
				if t.app.Sleep(ctx, wait) != nil {
					return nil
				}
			} else if ctx.Err() == nil {
				return err
			}
		}
	}

	for {
		if ctx.Err() != nil {
			return nil
		}

		err := t.poll(ctx)
		if ctx.Err() != nil {
			return nil
		}

		wait := t.app.timing.tailInterval

		if err != nil {
			var ok bool
			if wait, ok = t.recoverable(err); !ok {
				return err
			}
		}

		if t.app.Sleep(ctx, wait) != nil {
			return nil
		}
	}
}

// printBacklog prints the last lines before the tail began, oldest first.
func (t *tailer) printBacklog(ctx context.Context, start time.Time, n int) error {
	page, err := t.fetch(ctx, start.Add(-time.Hour), start.Add(tailAhead), n, "")
	if err != nil {
		return err
	}

	rows := decodeRows(page.Data)

	for i := len(rows) - 1; i >= 0; i-- {
		row := t.timed(rows[i], start)
		t.remember(row, t.seen[row.key()]+1)

		if err := t.printer.print(row); err != nil {
			return err
		}

		// The newest line printed is where the tail picks up.
		if i == 0 && row.at.Before(start) {
			t.floor, t.since = row.at, row.at
		}
	}

	t.recovered()

	return nil
}

// poll asks for the lines since the previous poll began (less the overlap)
// and prints the new ones, oldest first.
func (t *tailer) poll(ctx context.Context) error {
	began := t.app.Now()
	from := t.since.Add(-tailOverlap)

	if from.Before(t.floor) {
		from = t.floor
	}

	var rows []logRow

	cursor := ""

	for pages := 1; ; pages++ {
		page, err := t.fetch(ctx, from, began.Add(tailAhead), tailPageSize, cursor)
		if err != nil {
			return err
		}

		batch := decodeRows(page.Data)
		rows = append(rows, batch...)

		next := ""
		if page.Meta.NextCursor != nil {
			next = *page.Meta.NextCursor
		}

		// Lines come newest first, so once a page ends with a line already
		// printed, the older pages hold printed lines too.
		if next == "" || len(batch) == 0 || t.printed(t.timed(batch[len(batch)-1], began)) {
			break
		}

		if pages == tailMaxPages {
			if began.Sub(t.floodedAt) >= 30*time.Second {
				t.app.notice("tailcove: more lines arrived than tail can show, so some were skipped; a query narrows it down")

				t.floodedAt = began
			}

			break
		}

		cursor = next
	}

	// Oldest first. A key's lines are counted in this poll; the ones past the
	// count already printed are new.
	counts := map[string]int{}

	for i := len(rows) - 1; i >= 0; i-- {
		row := t.timed(rows[i], began)
		if row.at.Before(t.floor) {
			continue
		}

		key := row.key()
		counts[key]++

		if counts[key] <= t.seen[key] {
			continue
		}

		t.remember(row, counts[key])

		if err := t.printer.print(row); err != nil {
			return err
		}
	}

	t.since = began
	t.forget(t.since.Add(-tailOverlap))
	t.recovered()

	return nil
}

func (t *tailer) fetch(ctx context.Context, from, to time.Time, limit int, cursor string) (logPage, error) {
	query := url.Values{"limit": {strconv.Itoa(limit)}}

	if t.query != "" {
		query.Set("q", t.query)
	}

	// A cursor carries the window of the page it continues.
	if cursor != "" {
		query.Set("cursor", cursor)
	} else {
		query.Set("from", apiTime(from))
		query.Set("to", apiTime(to))
	}

	ctx, cancel := context.WithTimeout(ctx, tailRequestTimeout)
	defer cancel()

	var page logPage
	err := t.client.do(ctx, http.MethodGet, "/sources/"+url.PathEscape(t.source)+"/logs", query, nil, "", nil, &page)

	return page, err
}

// timed gives a line without a readable time the time of the poll, so it is
// neither dropped nor kept forever.
func (t *tailer) timed(row logRow, fallback time.Time) logRow {
	if row.at.IsZero() {
		row.at = fallback
	}

	return row
}

func (t *tailer) printed(row logRow) bool {
	return t.seen[row.key()] > 0
}

func (t *tailer) remember(row logRow, count int) {
	key := row.key()
	t.seen[key] = count
	t.seenAt[key] = row.at
}

// forget drops the keys of lines older than any later window can return.
func (t *tailer) forget(before time.Time) {
	for key, at := range t.seenAt {
		if at.Before(before) {
			delete(t.seen, key)
			delete(t.seenAt, key)
		}
	}
}

// recoverable says how long to wait after a failed poll, or false when trying
// again can't help. A connection that is lost is said once, and so is its
// return.
func (t *tailer) recoverable(err error) (time.Duration, bool) {
	var refused *apiError
	if !errors.As(err, &refused) {
		return 0, false
	}

	switch {
	case refused.status == http.StatusTooManyRequests && refused.code != "limit_reached":
		// The API's limit is per token, so two tails on one token share it.
		wait := max(refused.retryAfter, t.app.timing.tailInterval)

		t.app.notice("tailcove: the API asks to slow down (HTTP 429); waiting %s", roundDuration(wait))

		return wait, true
	case refused.cause != nil || refused.status >= 500:
		t.failures++

		if !t.lost {
			t.app.notice("tailcove: %s; still trying", refused.retryReason())

			t.lost = true
		}

		wait := t.app.timing.retryBase << min(t.failures-1, 5)

		return min(wait, tailMaxBackoff), true
	}

	return 0, false
}

func (t *tailer) recovered() {
	if t.lost {
		t.app.notice("tailcove: connected again")
	}

	t.lost, t.failures = false, 0
}
