package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// sourceMapSuffixes are the files that are uploaded.
var sourceMapSuffixes = []string{".js.map", ".mjs.map", ".cjs.map"}

const (
	// uploadAttempts bounds the tries of one file that fail for a reason that
	// may pass (no answer, a 5xx); uploadRateWaits bounds the waits for the
	// API's rate limit, which always passes.
	uploadAttempts  = 3
	uploadRateWaits = 20
)

// sourceMap is one map file and the URL of the file it belongs to.
type sourceMap struct {
	path string // on disk
	rel  string // under the directory, with forward slashes
	url  string
	size int64
}

func (a *App) sourcemaps(ctx context.Context, g globals, args []string) error {
	fs := newFlags("sourcemaps", &g)
	named := fs.String("source", "", "")
	prefixText := fs.String("url-prefix", "", "")
	release := fs.String("release", "", "")
	dryRun := fs.Bool("dry-run", false, "")

	positional, done, err := a.parse(fs, &g, args, 2)
	if done || err != nil {
		return err
	}

	if len(positional) == 0 || positional[0] != "upload" {
		return usageError("sourcemaps", "the command is: tailcove sourcemaps upload DIR --source S --url-prefix URL")
	}

	if len(positional) != 2 {
		return usageError("sourcemaps", "which directory? tailcove sourcemaps upload DIR --source S --url-prefix URL")
	}

	prefix, err := urlPrefix(*prefixText)
	if err != nil {
		return usageError("sourcemaps", "%v", err)
	}

	dir := positional[1]
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(a.Dir, dir)
	}

	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return failure("%s isn't a directory", positional[1])
	}

	maps, err := findSourceMaps(dir, prefix)
	if err != nil {
		return failure("can't read %s: %v", positional[1], err)
	}

	if len(maps) == 0 {
		return failure("there are no .js.map, .mjs.map or .cjs.map files under %s; is the build making source maps?", positional[1])
	}

	if *dryRun {
		var total int64

		for _, m := range maps {
			fmt.Fprintf(a.Stdout, "%s -> %s\n", m.rel, m.url)

			total += m.size
		}

		fmt.Fprintf(a.Stdout, "Would upload %s (%s).\n", plural(len(maps), "source map"), humanBytes(total))

		return nil
	}

	s, err := a.session(g)
	if err != nil {
		return err
	}

	c, err := s.client(a)
	if err != nil {
		return err
	}

	if err := c.mayWrite("sourcemaps:write"); err != nil {
		return err
	}

	source, _, err := a.resolveSource(ctx, c, "sourcemaps", *named, nil)
	if err != nil {
		return err
	}

	var (
		uploaded int
		total    int64
		failed   []string
		skipped  int
	)

	for i, m := range maps {
		err := a.uploadSourceMap(ctx, c, source.ID, m, *release)
		if err == nil {
			uploaded++
			total += m.size

			continue
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		// The token, the role or the source: every file would fail the same
		// way, so that is the one thing to say.
		var refused *apiError
		if errors.As(err, &refused) && (refused.status == http.StatusUnauthorized || refused.status == http.StatusForbidden || refused.status == http.StatusNotFound) && uploaded == 0 {
			return notFound(err, source)
		}

		failed = append(failed, fmt.Sprintf("%s: %v", m.rel, notFound(err, source)))

		// The plan's limit (or a refusal after some went up): the rest would fail too.
		if errors.As(err, &refused) && (refused.status == http.StatusUnauthorized || refused.status == http.StatusForbidden || refused.status == http.StatusNotFound || refused.code == "limit_reached") {
			skipped = len(maps) - i - 1

			break
		}
	}

	fmt.Fprintf(a.Stdout, "Uploaded %s (%s) for %s.\n", plural(uploaded, "source map"), humanBytes(total), source.label())

	if len(failed) == 0 {
		return nil
	}

	fmt.Fprintf(a.Stdout, "%d failed:\n", len(failed))

	for _, line := range failed {
		fmt.Fprintf(a.Stdout, "  %s\n", line)
	}

	if skipped > 0 {
		fmt.Fprintf(a.Stdout, "%s not tried after that.\n", plural(skipped, "more file"))
	}

	return quietFailure()
}

// urlPrefix checks --url-prefix: an http or https URL, or a path from the
// site's root (/assets), without a trailing slash.
func urlPrefix(text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", errors.New("--url-prefix is needed: the URL (or path, /assets) the files in DIR are served from")
	}

	if strings.HasPrefix(text, "/") {
		return strings.TrimRight(text, "/"), nil
	}

	u, err := url.Parse(text)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("--url-prefix %q isn't an http or https URL or a path that starts with /", text)
	}

	return strings.TrimRight(text, "/"), nil
}

// findSourceMaps lists the source maps under dir, in a stable order, each
// mapped to the URL of the file it belongs to: prefix, then its path under
// dir without .map. node_modules and hidden directories are left out.
func findSourceMaps(dir, prefix string) ([]sourceMap, error) {
	var maps []sourceMap

	err := filepath.WalkDir(dir, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if entry.IsDir() {
			if file != dir && (entry.Name() == "node_modules" || strings.HasPrefix(entry.Name(), ".")) {
				return filepath.SkipDir
			}

			return nil
		}

		if !entry.Type().IsRegular() || !hasSourceMapSuffix(entry.Name()) {
			return nil
		}

		rel, err := filepath.Rel(dir, file)
		if err != nil {
			return err
		}

		info, err := entry.Info()
		if err != nil {
			return err
		}

		rel = filepath.ToSlash(rel)

		maps = append(maps, sourceMap{
			path: file,
			rel:  rel,
			url:  prefix + "/" + escapePath(strings.TrimSuffix(rel, ".map")),
			size: info.Size(),
		})

		return nil
	})

	sort.Slice(maps, func(i, j int) bool { return maps[i].rel < maps[j].rel })

	return maps, err
}

func hasSourceMapSuffix(name string) bool {
	for _, suffix := range sourceMapSuffixes {
		if strings.HasSuffix(name, suffix) && len(name) > len(suffix) {
			return true
		}
	}

	return false
}

// escapePath escapes each segment of a slash-separated path the way a browser
// requests it, so the URL matches the one in a stack trace.
func escapePath(rel string) string {
	segments := strings.Split(rel, "/")

	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}

	return strings.Join(segments, "/")
}

// uploadSourceMap sends one map as multipart (url, file, release), trying
// again after a wait when the API rate-limits it or doesn't answer. The
// Idempotency-Key makes a retry of an upload that did land harmless.
func (a *App) uploadSourceMap(ctx context.Context, c *client, sourceID string, m sourceMap, release string) error {
	content, err := os.ReadFile(m.path)
	if err != nil {
		return err
	}

	var body bytes.Buffer

	form := multipart.NewWriter(&body)
	_ = form.WriteField("url", m.url)

	if release != "" {
		_ = form.WriteField("release", release)
	}

	part, err := form.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {fmt.Sprintf(`form-data; name="file"; filename="%s"`, quoteEscaper.Replace(path.Base(m.rel)))},
		"Content-Type":        {"application/json"},
	})
	if err != nil {
		return err
	}

	if _, err := part.Write(content); err != nil {
		return err
	}

	if err := form.Close(); err != nil {
		return err
	}

	header := http.Header{"Idempotency-Key": {idempotencyKey()}}
	target := "/sources/" + url.PathEscape(sourceID) + "/sourcemaps"
	failures, rateWaits := 0, 0

	for {
		err := c.do(ctx, http.MethodPost, target, nil, body.Bytes(), form.FormDataContentType(), header, nil)
		if err == nil {
			return nil
		}

		var refused *apiError
		if !errors.As(err, &refused) {
			return err
		}

		var wait time.Duration

		switch {
		case refused.status == http.StatusTooManyRequests && refused.code != "limit_reached" && rateWaits < uploadRateWaits:
			rateWaits++

			wait = refused.retryAfter
			if wait <= 0 {
				wait = 10 * time.Second
			}

			a.notice("tailcove: the API asks to slow down (HTTP 429); waiting %s", roundDuration(wait))
		case (refused.cause != nil || refused.status >= 500) && failures+1 < uploadAttempts:
			wait = a.timing.uploadBackoff << failures
			failures++
		case refused.status == http.StatusForbidden:
			return c.explain(err, "sourcemaps:write")
		default:
			return err
		}

		if err := a.Sleep(ctx, min(wait, 2*time.Minute)); err != nil {
			return err
		}
	}
}

var quoteEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}

	return fmt.Sprintf("%d B", n)
}
