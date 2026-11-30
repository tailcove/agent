package cli

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

func (a *App) search(ctx context.Context, g globals, args []string) error {
	fs := newFlags("search", &g)
	asJSON := fs.Bool("json", false, "")
	utc := fs.Bool("utc", false, "")
	named := fs.String("source", "", "")
	since := fs.String("since", "", "")
	fromText := fs.String("from", "", "")
	toText := fs.String("to", "", "")
	limit := fs.Int("limit", 100, "")

	positional, done, err := a.parse(fs, &g, args, anyArgs)
	if done || err != nil {
		return err
	}

	if *limit < 1 {
		return usageError("search", "--limit must be at least 1")
	}

	loc := time.Local
	if *utc {
		loc = time.UTC
	}

	from, to, err := a.searchWindow(*since, *fromText, *toText, loc)
	if err != nil {
		return err
	}

	s, err := a.session(g)
	if err != nil {
		return err
	}

	c, err := s.client(a)
	if err != nil {
		return err
	}

	source, rest, err := a.resolveSource(ctx, c, "search", *named, positional)
	if err != nil {
		return err
	}

	query := joinQuery(rest)
	out := a.newPrinter(*asJSON, *utc, "2006-01-02 15:04:05.000")
	path := "/sources/" + url.PathEscape(source.ID) + "/logs"
	printed, cursor := 0, ""

	for printed < *limit {
		params := url.Values{"limit": {strconv.Itoa(min(tailPageSize, *limit-printed))}}

		if query != "" {
			params.Set("q", query)
		}

		// The cursor carries the window of the first page.
		if cursor != "" {
			params.Set("cursor", cursor)
		} else {
			params.Set("from", apiTime(from))
			params.Set("to", apiTime(to))
		}

		var page logPage
		if err := c.call(ctx, http.MethodGet, path, params, nil, &page); err != nil {
			return notFound(err, source)
		}

		rows := decodeRows(page.Data)

		for _, row := range rows {
			if printed == *limit {
				break
			}

			if err := out.print(row); err != nil {
				return err
			}

			printed++
		}

		cursor = ""
		if page.Meta.NextCursor != nil {
			cursor = *page.Meta.NextCursor
		}

		if cursor == "" || len(rows) == 0 {
			break
		}
	}

	switch {
	case printed == 0:
		a.notice("No lines matched from %s to %s.", from.In(loc).Format("2006-01-02 15:04:05"), to.In(loc).Format("2006-01-02 15:04:05"))
	case cursor != "":
		a.notice("Showing the newest %d; there are more (raise --limit, or narrow the time range or the query).", printed)
	}

	return nil
}

// searchWindow is the time range of a search: --since back from now, or
// --from and --to (each a time or a duration ago), or the last hour.
func (a *App) searchWindow(since, fromText, toText string, loc *time.Location) (time.Time, time.Time, error) {
	now := a.Now()

	if since != "" && (fromText != "" || toText != "") {
		return time.Time{}, time.Time{}, usageError("search", "use --since or --from and --to, not both")
	}

	if since != "" {
		back, err := parseDuration(since)
		if err != nil {
			return time.Time{}, time.Time{}, usageError("search", "--since: %v", err)
		}

		return now.Add(-back), now, nil
	}

	to := now

	if toText != "" {
		at, err := parseTimeArg(toText, now, loc)
		if err != nil {
			return time.Time{}, time.Time{}, usageError("search", "--to: %v", err)
		}

		to = at
	}

	from := to.Add(-time.Hour)

	if fromText != "" {
		at, err := parseTimeArg(fromText, now, loc)
		if err != nil {
			return time.Time{}, time.Time{}, usageError("search", "--from: %v", err)
		}

		from = at
	}

	if from.After(to) {
		return time.Time{}, time.Time{}, usageError("search", "--from is after --to")
	}

	return from, to, nil
}
