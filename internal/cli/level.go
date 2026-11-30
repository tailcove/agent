package cli

import (
	"encoding/json"
	"regexp"
	"strings"
)

// levelAliases maps the names logging libraries use onto Tailcove's eight
// levels, the way the ingest endpoint does (plus severe, Java's error).
var levelAliases = map[string]string{
	"debug":       "debug",
	"trace":       "debug",
	"verbose":     "debug",
	"info":        "info",
	"information": "info",
	"notice":      "notice",
	"warning":     "warning",
	"warn":        "warning",
	"error":       "error",
	"err":         "error",
	"severe":      "error",
	"critical":    "critical",
	"crit":        "critical",
	"fatal":       "critical",
	"alert":       "alert",
	"emergency":   "emergency",
	"emerg":       "emergency",
	"panic":       "emergency",
}

// normalizeLevel is a level name as Tailcove spells it, or "" for a word that
// isn't one.
func normalizeLevel(name string) string {
	return levelAliases[strings.ToLower(strings.TrimSpace(name))]
}

// guessWindow is how much of a line is looked at: a level is written near the
// start of a line, and a stack trace can be long.
const guessWindow = 300

var (
	// level=error, lvl: warn, "level":"error", severity=ERROR
	keyedLevel = regexp.MustCompile(`(?i)\b(?:level|lvl|severity)"?\s*[=:]\s*"?([a-z]+)`)
	// TypeError: ..., java.lang.IllegalStateException: ...
	errorClass = regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9_.$]*(?:Error|Exception):`)
)

// guessLevel reads the level a line was written with, or returns "" when it
// shows none. It knows the shapes the usual libraries write: level=error, an
// upper-case word (ERROR, WARN, production.ERROR:), a word in brackets
// ([error], <warn>, [core:error]), a word that starts the line and ends with a
// colon (error: ..., Warning: ...), and an exception or a Python traceback.
func guessLevel(line string) string {
	if len(line) > guessWindow {
		line = line[:guessWindow]
	}

	if match := keyedLevel.FindStringSubmatch(line); match != nil {
		if level := normalizeLevel(match[1]); level != "" {
			return level
		}
	}

	for start := 0; start < len(line); {
		if !isLetter(line[start]) {
			start++

			continue
		}

		end := start
		for end < len(line) && isLetter(line[end]) {
			end++
		}

		word := line[start:end]

		if level := normalizeLevel(word); level != "" && levelWordCounts(line, start, end) {
			return level
		}

		start = end
	}

	switch {
	case strings.Contains(line, "Traceback (most recent call last)"), errorClass.MatchString(line):
		return "error"
	}

	return ""
}

// levelWordCounts says whether a level word at line[start:end] is written as a
// level, rather than said in a sentence ("0 errors", "retry on error").
func levelWordCounts(line string, start, end int) bool {
	word := line[start:end]
	before, after := byte(0), byte(0)

	if start > 0 {
		before = line[start-1]
	}

	if end < len(line) {
		after = line[end]
	}

	// A word glued to digits or underscores is part of a name (error_count, ERROR2).
	if isWordByte(before) || isWordByte(after) {
		return false
	}

	if word == strings.ToUpper(word) && len(word) >= 3 {
		return true
	}

	if strings.ContainsRune("[<(|:", rune(before)) && before != 0 && strings.ContainsRune("]>)|:", rune(after)) && after != 0 {
		return true
	}

	// The first word of the line, then a colon: "error: ...", "Warning: ...".
	return strings.TrimSpace(line[:start]) == "" && after == ':'
}

func isWordByte(c byte) bool {
	return c >= '0' && c <= '9' || c == '_'
}

// jsonLevel is the level of a JSON line's level field: a name as it is (the
// ingest endpoint reads its aliases), or a number, read as syslog's 0 to 7 or
// as pino's and bunyan's 10 to 60.
func jsonLevel(value any) (string, bool) {
	switch level := value.(type) {
	case string:
		return level, level != ""
	case json.Number:
		n, err := level.Float64()
		if err != nil {
			return "", false
		}

		if n >= 0 && n <= 7 && n == float64(int(n)) {
			return []string{"emergency", "alert", "critical", "error", "warning", "notice", "info", "debug"}[int(n)], true
		}

		switch {
		case n < 10:
			return "", false
		case n <= 20:
			return "debug", true
		case n <= 30:
			return "info", true
		case n <= 40:
			return "warning", true
		case n <= 50:
			return "error", true
		}

		return "critical", true
	}

	return "", false
}
