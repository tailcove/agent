package mask

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The shared cases every Tailcove client and the server pass, word for word.
var secretsVectors = []struct{ in, want string }{
	{`GET /reset?email=a&token=abc123&x=1`, `GET /reset?email=a&token=[redacted]&x=1`},
	{`level=info db_password=hunter2 user=ada`, `level=info db_password=[redacted] user=ada`},
	{`{"user":"ada","password":"hunter 2","ok":true}`, `{"user":"ada","password":"[redacted]","ok":true}`},
	{`{"api_key": 12345, "n": 1}`, `{"api_key": [redacted], "n": 1}`},
	{`{"secret":"a\"b","n":1}`, `{"secret":"[redacted]","n":1}`},
	{`Authorization: Bearer abc.def`, `Authorization: [redacted]`},
	{`Cookie: session=abc; theme=dark`, `Cookie: [redacted]; theme=dark`},
	{`X-Api-Key: k_123`, `X-Api-Key: [redacted]`},
	{`AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG`, `AWS_SECRET_ACCESS_KEY=[redacted]`},
	{`password: too short`, `password: too short`},
	{`max_tokens=300 token_count=12`, `max_tokens=300 token_count=12`},
	{`notpassword=1 xpassword`, `notpassword=[redacted] xpassword`},
}

var keysVectors = []struct{ in, want string }{
	{`jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NSJ9.c2lnbmF0dXJl.`, `jwt [key].`},
	{`eyJhbGciOiJub25lIn0.eyJzdWIiOiIxMjM0NSJ9.`, `[key]`},
	{`key AKIAIOSFODNN7EXAMPLE used`, `key [key] used`},
	{`sk_live_51Hx2abcDEF123ghiJKL and whsec_abcdefghij1234567890XYZ`, `[key] and [key]`},
	{`ghp_aBcDeFgHiJkLmNoPqRsTuVwXyZ0123456789`, `[key]`},
	{`github_pat_11ABCDEFG0123456789_abcdefghijklmnopqrstuvwxyzABCDEFGHIJ`, `[key]`},
	{`xoxb-1234567890-abcdefghij`, `[key]`},
	{`AIzaSyA1234567890abcdefghijklmnopqrstuv`, `[key]`},
	{"k=-----BEGIN RSA PRIVATE KEY-----\nMIIEow\nIBAAK\n-----END RSA PRIVATE KEY----- done", `k=[key] done`},
	{"-----BEGIN PUBLIC KEY-----\nMIIB\n-----END PUBLIC KEY-----", "-----BEGIN PUBLIC KEY-----\nMIIB\n-----END PUBLIC KEY-----"},
	{`pk_live_51Hx2abcDEF123ghiJKL`, `pk_live_51Hx2abcDEF123ghiJKL`},
	{`eyJ is not a token, AKIA too short, sk_live_x`, `eyJ is not a token, AKIA too short, sk_live_x`},
}

func TestTheSecretsRuleOnText(t *testing.T) {
	for _, c := range secretsVectors {
		if got := New(nil).Text(c.in); got != c.want {
			t.Errorf("Text(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestTheKeysRuleOnText(t *testing.T) {
	for _, c := range keysVectors {
		if got := New(nil).Text(c.in); got != c.want {
			t.Errorf("Text(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestMaskingTwiceChangesNothing(t *testing.T) {
	m := New(nil)

	for _, unchanged := range []string{`GET /reset?token=[redacted]&x=1`, `api_key=[key] next`, `{"password":"[redacted]"}`, `Authorization: [redacted]`} {
		if got := m.Text(unchanged); got != unchanged {
			t.Errorf("Text(%q) = %q, want it unchanged", unchanged, got)
		}
	}

	for _, c := range append(append([]struct{ in, want string }{}, secretsVectors...), keysVectors...) {
		once := m.Text(c.in)

		if twice := m.Text(once); twice != once {
			t.Errorf("masking %q twice gave %q, once gave %q", c.in, twice, once)
		}

		if line := m.Line(c.in); m.Line(line) != line {
			t.Errorf("Line(%q) is not stable: %q then %q", c.in, line, m.Line(line))
		}
	}

	context := map[string]any{"request": map[string]any{"headers": map[string]any{"Authorization": "Bearer abc"}}, "note": "token=abc sk_live_51Hx2abcDEF123ghiJKL"}
	once := m.Value(context)

	encodedOnce, _ := json.Marshal(once)
	encodedTwice, _ := json.Marshal(m.Value(once))

	if string(encodedOnce) != string(encodedTwice) {
		t.Errorf("a context masked twice changed: %s then %s", encodedOnce, encodedTwice)
	}
}

func TestAPrivateKeyBlockWithoutAnEndIsTakenUpToSixteenKilobytes(t *testing.T) {
	body := strings.Repeat("A", 20<<10)
	got := New(nil).Text("-----BEGIN PRIVATE KEY-----" + body)

	if !strings.HasPrefix(got, "[key]") || len(got) != len("[key]")+len(body)-maxPEM {
		t.Fatalf("got %d bytes starting %q", len(got), got[:min(len(got), 20)])
	}
}

func TestWhichKeysNameASecret(t *testing.T) {
	m := New(nil)

	for _, key := range []string{"DB_PASSWORD", "x-api-key", "apiKey", "aws.secret_access_key", "Set-Cookie", "csrf_token", "client_secret", "privateKey", "pwd", "cookies"} {
		if !m.IsSecretKey(key) {
			t.Errorf("%q should name a secret", key)
		}
	}

	for _, key := range []string{"max_tokens", "token_count", "password_changed_at", "user", "secretary", "tokens", "has_password_reset", "", "session_id", "sessionId", "sessionid", strings.Repeat("a", 60) + "_password"} {
		if m.IsSecretKey(key) {
			t.Errorf("%q should not name a secret", key)
		}
	}
}

func TestTheContextIsWalkedAndTheCallersValueIsNotChanged(t *testing.T) {
	var context map[string]any

	original := `{"request":{"headers":{"Authorization":"Bearer abc","Accept":"json"},"cookies":{"sid":"x","theme":"dark"}},"user":{"id":7,"DB_PASSWORD":1234,"has_password":true,"api_key":null},"note":"key sk_live_51Hx2abcDEF123ghiJKL here","max_tokens":300}`
	want := `{"request":{"headers":{"Authorization":"[redacted]","Accept":"json"},"cookies":"[redacted]"},"user":{"id":7,"DB_PASSWORD":"[redacted]","has_password":true,"api_key":null},"note":"key [key] here","max_tokens":300}`

	if err := json.Unmarshal([]byte(original), &context); err != nil {
		t.Fatal(err)
	}

	m := New(nil)

	if got := m.Text("GET /login?token=abc123"); got != "GET /login?token=[redacted]" {
		t.Errorf("message masked as %q", got)
	}

	assertSameJSON(t, m.Value(context), want)
	assertSameJSON(t, context, original)
}

func TestListsAreWalkedAndDeepLevelsAreLeft(t *testing.T) {
	m := New(nil)

	got := m.Value([]any{"token=abc", map[string]any{"secret": "x"}, 7.0})
	assertSameJSON(t, got, `["token=[redacted]",{"secret":"[redacted]"},7]`)

	var deep any = "password=x"
	for range maxDepth + 2 {
		deep = map[string]any{"a": deep}
	}

	encoded, _ := json.Marshal(m.Value(deep))
	if !strings.Contains(string(encoded), "password=x") {
		t.Errorf("a level deeper than %d was changed: %s", maxDepth, encoded)
	}

	var shallow any = "password=x"
	for range maxDepth - 1 {
		shallow = map[string]any{"a": shallow}
	}

	encoded, _ = json.Marshal(m.Value(shallow))
	if !strings.Contains(string(encoded), "password=[redacted]") {
		t.Errorf("a level within %d was left: %s", maxDepth, encoded)
	}
}

func TestExtraSecretKeys(t *testing.T) {
	m := New([]string{"customer_ssn", " ", "Card-PIN"})

	cases := []struct{ in, want string }{
		{`customer_ssn=123-45-6789 ok`, `customer_ssn=[redacted] ok`},
		{`{"customerSSN": "123"}`, `{"customerSSN": "[redacted]"}`},
		{`card_pin=1234`, `card_pin=[redacted]`},
		{`customer_ssn_hint=x`, `customer_ssn_hint=x`},
	}

	for _, c := range cases {
		if got := m.Text(c.in); got != c.want {
			t.Errorf("Text(%q) = %q, want %q", c.in, got, c.want)
		}
	}

	assertSameJSON(t, m.Value(map[string]any{"customer_ssn": "123", "user": "ada"}), `{"customer_ssn":"[redacted]","user":"ada"}`)

	if got := New(nil).Text(`customer_ssn=123`); got != `customer_ssn=123` {
		t.Errorf("without the extra name the value should stay, got %q", got)
	}
}

func TestLines(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"plain line", `login ok token=abc123 user=ada`, `login ok token=[redacted] user=ada`},
		{
			"JSON line with secret fields",
			`{"message":"charge","password":"hunter2","stripe":{"key":"sk_live_51Hx2abcDEF123ghiJKL"},"has_password":true,"session_id":"s-1"}`,
			`{"message":"charge","password":"[redacted]","stripe":{"key":"[key]"},"has_password":true,"session_id":"s-1"}`,
		},
		{
			"escaped newlines of a private key in a JSON line",
			`{"message":"k=-----BEGIN EC PRIVATE KEY-----\nMHc\n-----END EC PRIVATE KEY----- done"}`,
			`{"message":"k=[key] done"}`,
		},
		{"a hint hidden behind a unicode escape", `{"\u0070assword":"x"}`, `{"password":"[redacted]"}`},
		{"a separated field name", ` {"p-w_d":"x"} `, `{"p-w_d":"[redacted]"}`},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := New(nil).Line(c.in)

			if strings.HasPrefix(c.want, "{") {
				var decoded any

				if err := json.Unmarshal([]byte(got), &decoded); err != nil {
					t.Fatalf("%q: %v", got, err)
				}

				assertSameJSON(t, decoded, c.want)
			} else if got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestALineThatOnlyLooksLikeJSONGetsTheTextRules(t *testing.T) {
	for in, want := range map[string]string{
		`{"message":"password=hunter2"`:     `{"message":"password=[redacted]"`,
		`{"a":1} {"password":"x"}`:          `{"a":1} {"password":"[redacted]"}`,
		`{not json, password=hunter2 here}`: `{not json, password=[redacted] here}`,
	} {
		if got := New(nil).Line(in); got != want {
			t.Errorf("Line(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAMaskedLineKeepsLargeNumbersExact(t *testing.T) {
	got := New(nil).Line(`{"message":"token=abc","id":12345678901234567890,"ratio":0.1}`)

	if !strings.Contains(got, `"id":12345678901234567890`) || !strings.Contains(got, `"ratio":0.1`) || !strings.Contains(got, "token=[redacted]") {
		t.Errorf("got %s", got)
	}
}

func TestALineWithNothingToMaskIsKeptByteForByte(t *testing.T) {
	for _, in := range []string{
		`GET /health 200 12ms`,
		`{"message":"Token count is fine","b":2,"a":1}`,
		` {"message":"a & b <c>"} `,
		`{"message":"no secrets here","session_id":"s-1"}`,
	} {
		if got := New(nil).Line(in); got != in {
			t.Errorf("Line(%q) = %q", in, got)
		}
	}
}

func TestMaskingNeverFailsOpen(t *testing.T) {
	got := failSafe(func() string { panic("a bug") })

	if got != Failed {
		t.Errorf("got %q, want %q", got, Failed)
	}
}

func TestHostileInputIsLinear(t *testing.T) {
	const size = 200 << 10

	inputs := map[string]string{
		"password=":    strings.Repeat("password=", size/9),
		`"token": "`:   strings.Repeat(`"token": "`, size/10),
		"eyJ":          strings.Repeat("eyJ", size/3),
		"-----BEGIN ":  strings.Repeat("-----BEGIN ", size/11),
		"private keys": strings.Repeat("-----BEGIN RSA PRIVATE KEY-----", size/31),
		"eyJ.":         strings.Repeat("eyJ.", size/4),
		"key=\\":       strings.Repeat(`"secret":"\`, size/11),
		"Bearer":       strings.Repeat("Authorization: Bearer ", size/22),
	}

	m := New([]string{"customer_ssn"})

	for name, input := range inputs {
		t.Run(name, func(t *testing.T) {
			started := time.Now()

			m.Text(input)
			m.Line(input)
			m.Line(`{"message":` + quote(input) + `}`)

			if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
				t.Errorf("took %v", elapsed)
			}
		})
	}
}

func BenchmarkACommonLine(b *testing.B) {
	m := New(nil)
	line := `192.168.1.20 - - [29/Nov/2026:10:00:00 +0000] "GET /api/v1/users?page=2 HTTP/1.1" 200 5123 "-" "Mozilla/5.0"`

	for b.Loop() {
		m.Line(line)
	}
}

func BenchmarkACommonJSONLine(b *testing.B) {
	m := New(nil)
	line := `{"level":"info","message":"GET /api/v1/users 200","duration_ms":12,"user_id":7}`

	for b.Loop() {
		m.Line(line)
	}
}

func BenchmarkALineWithASecret(b *testing.B) {
	m := New(nil)
	line := `{"level":"info","message":"POST /login password=hunter2 200","user_id":7}`

	for b.Loop() {
		m.Line(line)
	}
}

func quote(text string) string {
	encoded, _ := json.Marshal(text)

	return string(encoded)
}

func assertSameJSON(t *testing.T, got any, want string) {
	t.Helper()

	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}

	var have, expected any

	_ = json.Unmarshal(encoded, &have)

	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(have, expected) {
		t.Errorf("got  %s\nwant %s", encoded, want)
	}
}
