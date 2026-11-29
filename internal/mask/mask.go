// Package mask takes secrets out of a log line before it leaves the host:
// values after a key that names a secret become [redacted], and credentials
// known by their shape (JWTs, cloud and API keys, private key blocks) become
// [key]. The rules and placeholders are the same as the Tailcove server's, so
// a line looks the same whether it was masked here or there.
//
// Every scan makes one pass over its text and looks at a position a bounded
// number of times (a secret value is capped at 512 bytes, a key run at 4096, a
// private key block at 16 KiB), so no input, however hostile, makes it slow.
// A text that holds none of the words a rule needs is returned untouched after
// one pass that looks for the words a rule needs, which is the common line.
package mask

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

const (
	// Redacted replaces a secret value.
	Redacted = "[redacted]"
	// Key replaces a credential known by its shape.
	Key = "[key]"
	// Failed is the message of a line that could not be masked: it is sent
	// without its fields rather than as it was.
	Failed = "[redacted: masking failed]"

	maxKey    = 64
	maxSecret = 512
	maxRun    = 4096
	maxPEM    = 16 << 10
	maxDepth  = 32
)

// A key that names a secret holds one of these (case aside); a text with none
// of them has nothing for the secrets rule.
var secretHints = []string{"pass", "pwd", "secret", "token", "key", "auth", "cookie", "jwt", "session", "credential", "dsn", "connection", "signature"}

// Every shape the keys rule knows starts with one of these.
var keyHints = []string{"eyJ", "AKIA", "ASIA", "AGPA", "AIDA", "AROA", "ANPA", "ANVA", "AIPA", "AIza", "sk_live_", "sk_test_", "rk_live_", "rk_test_", "whsec_", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "xox", "-----BEGIN "}

var (
	secretHintSet = newHintSet(secretHints)
	keyHintSet    = newHintSet(keyHints)
	// objectHintSet: a key shape, or a \u escape that could hide one.
	objectHintSet = newHintSet(keyHints, []string{`\u`})
)

// Key names (lower case, without - _ . and spaces) that hold a secret whole.
var wholeNames = map[string]bool{
	"pwd": true, "pass": true, "passphrase": true, "auth": true, "cookies": true, "setcookie": true, "jwt": true,
	"credentials": true, "credential": true, "dsn": true, "connectionstring": true,
}

// Key names that end in one of these hold a secret: db_password, x-api-key, csrf_token.
var suffixes = [][]byte{
	[]byte("password"), []byte("passwd"), []byte("secret"), []byte("token"), []byte("apikey"), []byte("privatekey"),
	[]byte("secretkey"), []byte("accesskey"), []byte("secretaccesskey"), []byte("authorization"), []byte("cookie"), []byte("signature"),
}

// Headers that carry a credential, whose value is taken after a bare "Name: ".
var credentialHeaders = map[string]bool{
	"authorization": true, "proxyauthorization": true, "cookie": true, "setcookie": true, "xapikey": true, "apikey": true, "xauthtoken": true,
}

var awsPrefixes = []string{"AKIA", "ASIA", "AGPA", "AIDA", "AROA", "ANPA", "ANVA", "AIPA"}

var tokenPrefixes = []struct {
	prefix  string
	minimum int
}{
	{"sk_live_", 10}, {"sk_test_", 10}, {"rk_live_", 10}, {"rk_test_", 10}, {"whsec_", 20},
	{"ghp_", 30}, {"gho_", 30}, {"ghu_", 30}, {"ghs_", 30}, {"ghr_", 30},
}

// byteSet is a table of the bytes in a set.
type byteSet [256]bool

func setOf(chars string) *byteSet {
	var set byteSet

	for i := 0; i < len(chars); i++ {
		set[chars[i]] = true
	}

	return &set
}

var (
	// wordChars are the bytes of a key name and of a credential run.
	wordChars = setOf("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-.")
	// An unquoted value ends at one of these; a header's value may hold } ] ).
	valueStop  = setOf(" \t\r\n,;&\"'}])")
	headerStop = setOf(" \t\r\n,;&\"'")
)

// Masker masks log lines, texts and structured values. The zero value and
// a nil *Masker use the built-in key names only.
type Masker struct {
	extra      map[string]bool
	extraNames []string
}

// New returns a Masker that also treats extraKeys as secret key names. They
// are compared the way the built-in names are (case, -, _, . and spaces
// aside) and match whole names only.
func New(extraKeys []string) *Masker {
	m := &Masker{extra: map[string]bool{}}

	for _, key := range extraKeys {
		name := normalize(key)

		if name == "" || m.extra[name] {
			continue
		}

		m.extra[name] = true
		m.extraNames = append(m.extraNames, name)
	}

	return m
}

// normalize lower-cases a key name (ASCII only) and drops - _ . and spaces.
func normalize(key string) string {
	var buffer [maxKey]byte

	name := appendNormalized(buffer[:0], key)

	return string(name)
}

func appendNormalized[T string | []byte](to []byte, key T) []byte {
	for i := 0; i < len(key); i++ {
		c := key[i]

		switch {
		case c == '-' || c == '_' || c == '.' || c == ' ':
			continue
		case c >= 'A' && c <= 'Z':
			c += 'a' - 'A'
		}

		to = append(to, c)
	}

	return to
}

// IsSecretKey reports whether a key names a secret: compared without case,
// -, _, . or spaces against whole names and endings, so DB_PASSWORD, x-api-key,
// aws.secret_access_key and Set-Cookie count and max_tokens, token_count and
// password_changed_at do not. A name over 64 bytes is never one.
func (m *Masker) IsSecretKey(key string) bool {
	if key == "" || len(key) > maxKey {
		return false
	}

	var buffer [maxKey]byte

	name := appendNormalized(buffer[:0], key)

	if wholeNames[string(name)] {
		return true
	}

	for _, suffix := range suffixes {
		if bytes.HasSuffix(name, suffix) {
			return true
		}
	}

	return m != nil && m.extra[string(name)]
}

func isCredentialHeader(key string) bool {
	if len(key) > maxKey {
		return false
	}

	var buffer [maxKey]byte

	return credentialHeaders[string(appendNormalized(buffer[:0], key))]
}

// Text masks one text: credentials known by their shape first, then the values
// of secret keys.
func (m *Masker) Text(text string) string {
	if text == "" {
		return text
	}

	return m.secrets(keys(text))
}

// mayHoldSecret is the secrets rule's fast path: the hints (case aside), and
// the extra names (case and separators aside).
func (m *Masker) mayHoldSecret(text string) bool {
	if inFold(secretHintSet, text) {
		return true
	}

	if m == nil || len(m.extraNames) == 0 {
		return false
	}

	folded := appendNormalized(make([]byte, 0, len(text)), text)

	for _, name := range m.extraNames {
		if bytes.Contains(folded, []byte(name)) {
			return true
		}
	}

	return false
}

// secrets masks key=value, "key": "value" and Authorization: value where the
// key names a secret. One pass: each word is read once, and a value once.
func (m *Masker) secrets(text string) string {
	if !m.mayHoldSecret(text) {
		return text
	}

	var out strings.Builder

	length := len(text)
	offset := 0
	changed := false

	for i := 0; i < length; {
		for i < length && !wordChars[text[i]] {
			i++
		}

		if i >= length {
			break
		}

		start := i

		for i < length && wordChars[text[i]] {
			i++
		}

		key := text[start:i]

		if !m.IsSecretKey(key) {
			continue
		}

		var keyQuote byte
		if start > 0 && (text[start-1] == '"' || text[start-1] == '\'') {
			keyQuote = text[start-1]
		}

		j := i

		if keyQuote != 0 && j < length && text[j] == keyQuote {
			j++
		}

		for j < length && text[j] == ' ' {
			j++
		}

		if j >= length || (text[j] != '=' && text[j] != ':') {
			continue
		}

		colon := text[j] == ':'
		j++

		for j < length && text[j] == ' ' {
			j++
		}

		var quote byte
		if j < length && (text[j] == '"' || text[j] == '\'') {
			quote = text[j]
		}

		header := isCredentialHeader(key)

		// A colon in prose ("password: too short") is not a value; JSON,
		// quoted values and credential headers are.
		if colon && keyQuote == 0 && quote == 0 && !header {
			continue
		}

		valueStart := j
		if quote != 0 {
			valueStart = j + 1
		}

		// Already masked (by an earlier pass): left exactly as it is, so
		// masking twice changes nothing.
		if strings.HasPrefix(text[valueStart:], Redacted) {
			i = max(i, valueStart+len(Redacted))

			continue
		}

		if strings.HasPrefix(text[valueStart:], Key) {
			i = max(i, valueStart+len(Key))

			continue
		}

		valueEnd := valueStart

		if quote != 0 {
			for valueEnd < length && valueEnd-valueStart < maxSecret && text[valueEnd] != quote {
				if text[valueEnd] == '\\' && valueEnd+1 < length {
					valueEnd += 2
				} else {
					valueEnd++
				}
			}
		} else {
			stop := valueStop
			if header {
				stop = headerStop

				// The scheme word ("Bearer abc", "Basic abc") goes with its credential.
				scheme := lowerASCII(text[valueStart:min(valueStart+7, length)])

				if strings.HasPrefix(scheme, "bearer ") {
					valueEnd += 7
				} else if strings.HasPrefix(scheme, "basic ") {
					valueEnd += 6
				}
			}

			for valueEnd < length && valueEnd-valueStart < maxSecret && !stop[text[valueEnd]] {
				valueEnd++
			}
		}

		valueEnd = min(valueEnd, length)

		if valueEnd > valueStart {
			out.WriteString(text[offset:valueStart])
			out.WriteString(Redacted)
			offset = valueEnd
			changed = true
		}

		i = max(i, valueEnd)
	}

	if !changed {
		return text
	}

	out.WriteString(text[offset:])

	return out.String()
}

// keys masks credentials known by their shape, and private key blocks.
func keys(text string) string {
	if !in(keyHintSet, text) {
		return text
	}

	text = pemBlocks(text)

	var out strings.Builder

	length := len(text)
	offset := 0
	changed := false

	for i := 0; i < length; {
		for i < length && !wordChars[text[i]] {
			i++
		}

		if i >= length {
			break
		}

		start := i

		for i < length && wordChars[text[i]] {
			i++
		}

		end := i

		// A full stop or a dash that ends a sentence is not part of the key.
		for end > start && (text[end-1] == '.' || text[end-1] == '-') {
			end--
		}

		// An unsigned JWT ends in its own dot (an empty signature): give it back.
		if end < i && text[end] == '.' && strings.HasPrefix(text[start:i], "eyJ") && strings.Count(text[start:end], ".") == 1 {
			end++
		}

		if end-start <= maxRun && isKnownKey(text[start:end]) {
			out.WriteString(text[offset:start])
			out.WriteString(Key)
			offset = end
			changed = true
		}
	}

	if !changed {
		return text
	}

	out.WriteString(text[offset:])

	return out.String()
}

func isKnownKey(run string) bool {
	length := len(run)

	if length < 16 {
		return false
	}

	// A JWT: three base64url parts, the first two at least 10 long, the header
	// starting eyJ ({").
	if strings.HasPrefix(run, "eyJ") {
		parts := strings.Split(run, ".")

		return len(parts) == 3 && len(parts[0]) >= 10 && len(parts[1]) >= 10 &&
			isBase64URL(parts[0]) && isBase64URL(parts[1]) && (parts[2] == "" || isBase64URL(parts[2]))
	}

	// An AWS access key id: a four-letter kind and 16 upper-case letters or digits.
	if length == 20 {
		for _, prefix := range awsPrefixes {
			if strings.HasPrefix(run, prefix) {
				for i := 4; i < length; i++ {
					if !isUpper(run[i]) && !isDigit(run[i]) {
						return false
					}
				}

				return true
			}
		}
	}

	// A Google API key: AIza and 35 more.
	if length == 39 && strings.HasPrefix(run, "AIza") {
		return isBase64URL(run[4:])
	}

	for _, known := range tokenPrefixes {
		if rest, found := strings.CutPrefix(run, known.prefix); found {
			return len(rest) >= known.minimum && allOf(rest, isAlnum)
		}
	}

	if rest, found := strings.CutPrefix(run, "github_pat_"); found {
		return len(rest) >= 40 && onlyAlnumAnd(rest, '_', 0)
	}

	// A Slack token: xoxb-, xoxp-, xoxa-, xoxr-, xoxs-.
	if strings.HasPrefix(run, "xox") && strings.IndexByte("bpars", run[3]) >= 0 && run[4] == '-' {
		return onlyAlnumAnd(run[5:], '-', 0)
	}

	return false
}

func isBase64URL(part string) bool {
	return onlyAlnumAnd(part, '-', '_')
}

// onlyAlnumAnd reports whether text is letters, digits and the given bytes,
// with at least one letter or digit.
func onlyAlnumAnd(text string, a, b byte) bool {
	alnum := false

	for i := 0; i < len(text); i++ {
		c := text[i]

		switch {
		case isAlnum(c):
			alnum = true
		case c == a || (b != 0 && c == b):
		default:
			return false
		}
	}

	return alnum
}

func allOf(text string, ok func(byte) bool) bool {
	if text == "" {
		return false
	}

	for i := 0; i < len(text); i++ {
		if !ok(text[i]) {
			return false
		}
	}

	return true
}

func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }
func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isAlnum(c byte) bool { return isDigit(c) || isUpper(c) || (c >= 'a' && c <= 'z') }

// pemBlocks replaces "-----BEGIN … PRIVATE KEY-----" up to its END line (or
// up to 16 KiB when it has none) with [key]. Public keys stay.
func pemBlocks(text string) string {
	const begin = "-----BEGIN "

	if !strings.Contains(text, begin) {
		return text
	}

	var out strings.Builder

	length := len(text)
	offset := 0
	changed := false

	for {
		at := strings.Index(text[offset:], begin)
		if at < 0 {
			break
		}

		at += offset
		headerStart := at + len(begin)
		header := strings.Index(text[headerStart:min(headerStart+80, length)], "-----")

		if header < 0 || !strings.HasSuffix(text[at:headerStart+header], "PRIVATE KEY") {
			out.WriteString(text[offset:headerStart])
			offset = headerStart

			continue
		}

		bodyStart := headerStart + header + 5
		window := text[bodyStart:min(bodyStart+maxPEM, length)]
		stop := bodyStart + len(window)

		if endAt := strings.Index(window, "-----END "); endAt >= 0 {
			if closing := strings.Index(window[endAt+9:], "-----"); closing >= 0 {
				stop = bodyStart + endAt + 9 + closing + 5
			}
		}

		out.WriteString(text[offset:at])
		out.WriteString(Key)
		offset = stop
		changed = true
	}

	if !changed {
		return text
	}

	out.WriteString(text[offset:])

	return out.String()
}

// hintSet finds whether a text holds any of a few words in one pass: the words
// are filed by their first byte, so most positions cost one table lookup.
type hintSet struct {
	byFirst [256][]string
}

func newHintSet(lists ...[]string) *hintSet {
	set := &hintSet{}

	for _, list := range lists {
		for _, hint := range list {
			set.byFirst[hint[0]] = append(set.byFirst[hint[0]], hint)
		}
	}

	return set
}

// in reports whether text holds one of the words, byte for byte.
func in[T string | []byte](set *hintSet, text T) bool {
	for i := 0; i < len(text); i++ {
		for _, hint := range set.byFirst[text[i]] {
			if hasPrefixAt(text, i, hint, false) {
				return true
			}
		}
	}

	return false
}

// inFold is in with A-Z read as a-z (the words are lower case).
func inFold[T string | []byte](set *hintSet, text T) bool {
	for i := 0; i < len(text); i++ {
		for _, hint := range set.byFirst[toLower(text[i])] {
			if hasPrefixAt(text, i, hint, true) {
				return true
			}
		}
	}

	return false
}

func hasPrefixAt[T string | []byte](text T, at int, prefix string, fold bool) bool {
	if len(text)-at < len(prefix) {
		return false
	}

	for j := 1; j < len(prefix); j++ {
		c := text[at+j]
		if fold {
			c = toLower(c)
		}

		if c != prefix[j] {
			return false
		}
	}

	return true
}

func toLower(c byte) byte {
	if isUpper(c) {
		return c + 'a' - 'A'
	}

	return c
}

// lowerASCII lower-cases A-Z only, and copies nothing when there is nothing to change.
func lowerASCII(text string) string {
	for i := 0; i < len(text); i++ {
		if isUpper(text[i]) {
			lowered := []byte(text)

			for j := i; j < len(lowered); j++ {
				if isUpper(lowered[j]) {
					lowered[j] += 'a' - 'A'
				}
			}

			return string(lowered)
		}
	}

	return text
}

// Value masks a structured value (what json.Unmarshal makes: maps, lists,
// strings, numbers, booleans and nil) and returns a copy; the value it is
// given is not changed. A key that names a secret loses its whole value (a
// nested object or list included) unless it is nil or a boolean, which say
// nothing secret (has_password: true). Every other string gets the text rules.
// Levels deeper than 32 are left as they are.
func (m *Masker) Value(value any) any {
	masked, _ := m.walk(value, 1)

	return masked
}

func (m *Masker) walk(value any, depth int) (any, bool) {
	switch node := value.(type) {
	case string:
		masked := m.Text(node)

		return masked, masked != node
	case map[string]any:
		if depth > maxDepth {
			return value, false
		}

		copied := make(map[string]any, len(node))
		changed := false

		for key, item := range node {
			if item != nil && !isBool(item) && m.IsSecretKey(key) {
				copied[key] = Redacted
				changed = true

				continue
			}

			masked, itemChanged := m.walk(item, depth+1)
			copied[key] = masked
			changed = changed || itemChanged
		}

		return copied, changed
	case []any:
		if depth > maxDepth {
			return value, false
		}

		copied := make([]any, len(node))
		changed := false

		for i, item := range node {
			masked, itemChanged := m.walk(item, depth+1)
			copied[i] = masked
			changed = changed || itemChanged
		}

		return copied, changed
	}

	return value, false
}

func isBool(value any) bool {
	_, ok := value.(bool)

	return ok
}

// Line masks one log line as it was read, before the agent adds its own
// fields (host, time, file, unit, container) to make it an entry: those are
// not the application's and are not looked at. A line that is a JSON object
// has its fields masked by the rules for structured values (its message gets
// the text rules like any other string); any other line gets the text rules.
// A line with nothing to mask is returned as it was. It never fails open: a
// line it cannot mask becomes the message [redacted: masking failed].
func (m *Masker) Line(line string) string {
	return failSafe(func() string {
		trimmed := strings.TrimSpace(line)

		if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
			if masked, isObject := m.object(trimmed); isObject {
				if masked == "" {
					return line
				}

				return masked
			}
		}

		return m.Text(line)
	})
}

// object masks a line that may be a JSON object. It returns "" when the object
// holds nothing to mask, and false when the line is not one JSON object (the
// readers then send it as text, so it gets the text rules).
func (m *Masker) object(text string) (string, bool) {
	if !m.objectMayHold(text) {
		return "", true
	}

	var object map[string]any

	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()

	if err := decoder.Decode(&object); err != nil || object == nil {
		return "", false
	}

	if _, err := decoder.Token(); err != io.EOF {
		return "", false
	}

	walked, changed := m.walk(object, 1)
	if !changed {
		return "", true
	}

	encoded, err := json.Marshal(walked)
	if err != nil {
		return Failed, true
	}

	return string(encoded), true
}

// objectMayHold is the fast path for a JSON line, on its encoded text: a key
// shape, a secret hint or an extra name (case and - _ . spaces aside, because
// a field name is compared that way), or a \u escape, which could hide any of
// them.
func (m *Masker) objectMayHold(text string) bool {
	if in(objectHintSet, text) {
		return true
	}

	folded := appendNormalized(make([]byte, 0, len(text)), text)

	if in(secretHintSet, folded) {
		return true
	}

	if m != nil {
		for _, name := range m.extraNames {
			if bytes.Contains(folded, []byte(name)) {
				return true
			}
		}
	}

	return false
}

// failSafe runs mask and, should it fail, returns Failed rather than the
// unmasked text.
func failSafe(mask func() string) (masked string) {
	defer func() {
		if recover() != nil {
			masked = Failed
		}
	}()

	return mask()
}
