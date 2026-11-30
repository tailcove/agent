package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"time"
)

// logPage is one answer of GET /sources/{source}/logs: lines newest first and
// the cursor of the next page.
type logPage struct {
	Data []json.RawMessage `json:"data"`
	Meta struct {
		NextCursor *string `json:"next_cursor"`
	} `json:"meta"`
}

// logRow is one line of a page. raw is the line as the API sent it, which is
// what --json prints.
type logRow struct {
	raw     json.RawMessage
	ts      string
	at      time.Time
	level   string
	host    string
	message string
}

func decodeRows(raws []json.RawMessage) []logRow {
	rows := make([]logRow, 0, len(raws))

	for _, raw := range raws {
		var fields struct {
			TS      string          `json:"ts"`
			Level   string          `json:"level"`
			Host    json.RawMessage `json:"host"`
			Message json.RawMessage `json:"message"`
		}

		if json.Unmarshal(raw, &fields) != nil {
			continue
		}

		at, _ := parseLogTime(fields.TS)

		rows = append(rows, logRow{
			raw:     raw,
			ts:      fields.TS,
			at:      at,
			level:   strings.ToLower(fields.Level),
			host:    jsonText(fields.Host),
			message: jsonText(fields.Message),
		})
	}

	return rows
}

// key tells lines apart for tail's de-duplication: the API returns no row id,
// and two lines with the same time, host, level and message are the same as
// far as anyone reading them can tell (they are counted, not merged).
func (r logRow) key() string {
	sum := sha256.New()

	for _, field := range []string{r.ts, r.host, r.level, r.message} {
		sum.Write([]byte(field))
		sum.Write([]byte{0})
	}

	return string(sum.Sum(nil))
}

// parseLogTime reads the API's times: ClickHouse's "2026-07-03 18:41:02.418"
// (UTC, no zone), or RFC 3339.
func parseLogTime(value string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02 15:04:05.999999999", time.RFC3339Nano} {
		if at, err := time.ParseInLocation(layout, value, time.UTC); err == nil {
			return at, true
		}
	}

	return time.Time{}, false
}

// jsonText is a JSON value as text: a string as itself, anything else (a
// message stored as a number, say) as its JSON.
func jsonText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}

	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}

	return string(raw)
}

// printer writes log lines as text (time, level, host, message) or as JSON.
type printer struct {
	out    io.Writer
	json   bool
	color  bool
	loc    *time.Location
	layout string
}

func (a *App) newPrinter(asJSON, utc bool, layout string) *printer {
	loc := time.Local
	if utc {
		loc = time.UTC
	}

	return &printer{out: a.Stdout, json: asJSON, color: !asJSON && a.useColor(), loc: loc, layout: layout}
}

// useColor is true only for a terminal, never with NO_COLOR set (any value,
// https://no-color.org) and never for TERM=dumb. A Windows console only gets
// it inside Windows Terminal, which reads the escape codes.
func (a *App) useColor() bool {
	if !a.StdoutTTY || a.Getenv("NO_COLOR") != "" || a.Getenv("TERM") == "dumb" {
		return false
	}

	return a.GOOS != "windows" || a.Getenv("WT_SESSION") != ""
}

func (p *printer) print(row logRow) error {
	if p.json {
		return writeCompactJSON(p.out, row.raw)
	}

	stamp := row.ts
	if !row.at.IsZero() {
		stamp = row.at.In(p.loc).Format(p.layout)
	}

	var line strings.Builder

	line.WriteString(stamp)
	line.WriteByte(' ')
	line.WriteString(p.paint(levelColor(row.level), levelLabel(row.level)))

	if row.host != "" {
		line.WriteByte(' ')
		line.WriteString(p.paint("90", safeText(row.host)))
	}

	line.WriteByte(' ')
	line.WriteString(safeText(row.message))
	line.WriteByte('\n')

	_, err := io.WriteString(p.out, line.String())

	return err
}

func (p *printer) paint(code, text string) string {
	if !p.color || code == "" {
		return text
	}

	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

// levelLabel is a level in five columns, so messages line up.
func levelLabel(level string) string {
	labels := map[string]string{
		"debug": "DEBUG", "info": "INFO ", "notice": "NOTE ", "warning": "WARN ",
		"error": "ERROR", "critical": "CRIT ", "alert": "ALERT", "emergency": "EMERG",
	}

	if label, ok := labels[level]; ok {
		return label
	}

	label := strings.ToUpper(level)
	if len(label) > 5 {
		return label[:5]
	}

	return label + strings.Repeat(" ", 5-len(label))
}

func levelColor(level string) string {
	switch level {
	case "debug":
		return "90"
	case "info":
		return "36"
	case "notice":
		return "32"
	case "warning":
		return "33"
	case "error":
		return "31"
	case "critical", "alert", "emergency":
		return "1;31"
	}

	return ""
}

var colorCodes = regexp.MustCompile("\x1b\\[[0-9;]*m")

// safeText keeps a log line from steering the terminal it is printed on: the
// color codes it carries are dropped, and any other control character but tab
// and newline is shown as an escape (\x1b) instead of being obeyed.
func safeText(text string) string {
	text = colorCodes.ReplaceAllString(text, "")

	clean := true

	for _, r := range text {
		if isControl(r) {
			clean = false

			break
		}
	}

	if clean {
		return text
	}

	var out strings.Builder

	for _, r := range text {
		if isControl(r) {
			out.WriteString(escapeRune(r))

			continue
		}

		out.WriteRune(r)
	}

	return out.String()
}

func isControl(r rune) bool {
	return (r < 0x20 && r != '\t' && r != '\n') || r == 0x7f || (r >= 0x80 && r < 0xa0)
}

func escapeRune(r rune) string {
	const hexDigits = "0123456789abcdef"

	if r < 0x100 {
		return `\x` + string(hexDigits[r>>4]) + string(hexDigits[r&0xf])
	}

	return `\u` + string(hexDigits[(r>>12)&0xf]) + string(hexDigits[(r>>8)&0xf]) + string(hexDigits[(r>>4)&0xf]) + string(hexDigits[r&0xf])
}

// writeCompactJSON writes one JSON value on one line.
func writeCompactJSON(out io.Writer, raw json.RawMessage) error {
	var buffer bytes.Buffer

	if err := json.Compact(&buffer, raw); err != nil {
		return err
	}

	buffer.WriteByte('\n')

	_, err := out.Write(buffer.Bytes())

	return err
}

func mustJSON(value any) []byte {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}

	return encoded
}

// apiTime is how a time goes to the API: UTC, milliseconds, with a Z.
func apiTime(at time.Time) string {
	return at.UTC().Format("2006-01-02T15:04:05.000Z")
}

// joinQuery puts the query's words back together the way they were typed: a
// word with a space in it came from quotes in the shell, so it gets them back
// (connection refused stays one phrase).
func joinQuery(words []string) string {
	parts := make([]string, 0, len(words))

	for _, word := range words {
		if strings.ContainsAny(word, " \t") && !strings.Contains(word, `"`) {
			word = `"` + word + `"`
		}

		parts = append(parts, word)
	}

	return strings.Join(parts, " ")
}
