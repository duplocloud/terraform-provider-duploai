package duplosdk

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-log/tflogtest"
)

// requestSecretLiterals collects exactly the request values the request or the
// spec declares secret: isSensitive pairs, secret-keyed typed pairs (unless
// flagged isSensitive:false) and the endpoint's SensitivePaths. Values blanked
// in logs only because their FIELD name looks secret are not collected, nor are
// neutral values.
func TestRequestSecretLiterals(t *testing.T) {
	body := []byte(`{"name":"p1","value":"path-secret","data":{"value":"env-secret"},` +
		`"credentials":[{"key":"accessKeyId","value":"pair-secret","isSensitive":true},` +
		`{"key":"region","value":"us-east-1","isSensitive":false},` +
		`{"key":"apiToken","value":"keyed-secret"},{"key":"tokenUrl","value":"https://x","isSensitive":false}],` +
		`"spec":{"dbPassword":"field-named"},"metaData":{"tokenAccount":"123456789012"}}`)
	got := requestSecretLiterals(body, []string{"value"})
	want := map[string]bool{"path-secret": true, "env-secret": true, "pair-secret": true, "keyed-secret": true}
	if len(got) != len(want) {
		t.Fatalf("got %v, want the keys of %v", got, want)
	}
	for _, s := range got {
		if !want[s] {
			t.Errorf("unexpected literal %q (neutral values must stay readable)", s)
		}
	}
	for i := 1; i < len(got); i++ {
		if len(got[i]) > len(got[i-1]) {
			t.Errorf("literals must be ordered longest first: %v", got)
		}
	}
	if requestSecretLiterals([]byte(`not json`)) != nil {
		t.Error("a non-JSON request has no structural secrets")
	}
	if requestSecretLiterals([]byte(`{"k":{"key":"x","value":"","isSensitive":true}}`)) != nil {
		t.Error("an empty value has nothing to hide")
	}
}

// scrubLiterals removes a secret in its raw form and in its once/twice
// JSON-escaped forms, with and without HTML escaping.
func TestScrubLiterals_EscapedForms(t *testing.T) {
	const s = `a"b\c<d>&e`
	once, _ := json.Marshal(s)
	twice, _ := json.Marshal(string(once))
	text := "raw " + s + " once " + string(once) + " twice " + string(twice) +
		" nohtml " + `a\"b\\c<d>&e`
	out := scrubLiterals(text, []string{s})
	for _, frag := range []string{"a\"b", `a\"b`, `a\\\"b`, `<d`, "<d>&e"} {
		if strings.Contains(out, frag) {
			t.Errorf("fragment %q of the secret survived: %s", frag, out)
		}
	}
	if !strings.Contains(out, "raw REDACTED") {
		t.Errorf("raw form not replaced: %s", out)
	}
	if scrubLiterals("keep me", nil) != "keep me" {
		t.Error("no secrets must leave text unchanged")
	}
}

// Every response text the client logs or surfaces is scrubbed of the request's
// secrets when the backend quotes the request back as text: the user-visible
// error detail, the error-body trace, and a 2xx response-body trace. A secret
// that would straddle the log cap is removed before truncation.
func TestDoRequest_ScrubsRequestSecretsQuotedInResponse(t *testing.T) {
	const sec = "SCRUB-pair-secret-value"
	const pathSec = "SCRUB-path-secret-value"
	for _, tc := range []struct {
		name   string
		status int
		wrap   func(raw []byte) []byte
	}{
		{"400 plain text", http.StatusBadRequest, func(raw []byte) []byte { return append([]byte("bad: "), raw...) }},
		{"400 json message", http.StatusBadRequest, func(raw []byte) []byte {
			out, _ := json.Marshal(map[string]string{"message": "bad: " + string(raw)})
			return out
		}},
		{"200 plain text", http.StatusOK, func(raw []byte) []byte { return append([]byte("echo: "), raw...) }},
		{"400 secret straddles the log cap", http.StatusBadRequest, func(raw []byte) []byte {
			pad := strings.Repeat("x", maxLoggedBody-len("bad: ")-15)
			return append([]byte("bad: "+pad), raw[bytes.Index(raw, []byte(sec)):]...)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(bodyLogEnv, "1")
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(tc.status)
				_, _ = w.Write(tc.wrap(raw))
			}))
			defer srv.Close()
			c, err := NewClient(srv.URL, "tok", false, 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			ctx := withSensitivePaths(tflogtest.RootLogger(context.Background(), &out), []string{"pathField"})
			req := map[string]any{
				"name":      "visible-name",
				"pathField": pathSec,
				"creds":     []any{map[string]any{"key": "clientId", "value": sec, "isSensitive": true}},
			}
			_, cerr := c.doRequestWithTimeout(ctx, 0, http.MethodPost, "/x", req)
			if tc.status >= 400 {
				if cerr == nil {
					t.Fatal("want an API error")
				}
				for _, s := range []string{sec, sec[:10], pathSec} {
					if strings.Contains(cerr.Error(), s) {
						t.Errorf("error detail leaks %q: %s", s, cerr.Error())
					}
				}
				if tc.name != "400 secret straddles the log cap" && !strings.Contains(cerr.Error(), "visible-name") {
					t.Errorf("non-secret detail lost: %s", cerr.Error())
				}
			} else if cerr != nil {
				t.Fatal(cerr)
			}
			logged := out.String()
			for _, s := range []string{sec, pathSec} {
				if strings.Contains(logged, s) {
					t.Errorf("log leaks %q", s)
				}
			}
			if strings.Contains(logged, sec[:12]) {
				t.Error("a truncated prefix of the secret reached the log")
			}
		})
	}
}

// scrubLiterals also matches the escape dialect of .NET System.Text.Json's
// default encoder (uppercase \uXXXX for plus, apostrophe, backtick, angle
// brackets, ampersand, double quote and non-ASCII), once and twice escaped,
// plus surrogate pairs, lowercase hex and the \/ short escape.
func TestScrubLiterals_DotNetAndMixedForms(t *testing.T) {
	bs := "\\"
	cases := []struct{ secret, text string }{
		{"HEADa+b/cTAIL", "x HEADa" + bs + "u002Bb/cTAIL y"},
		{"HEADa+b/cTAIL", "x HEADa" + bs + bs + "u002Bb" + bs + bs + "/cTAIL y"},
		{"HEADa+b/cTAIL", "x HEADa" + bs + "u002bb" + bs + "/cTAIL y"},
		{"HEADéTAIL", "x HEAD" + bs + "u00E9TAIL y"},
		{"HEADéTAIL", "x HEAD" + bs + bs + "u00E9TAIL y"},
		{"HEAD<&>'\x60\"TAIL", "x HEAD" + bs + "u003C" + bs + "u0026" + bs + "u003E" + bs + "u0027" + bs + "u0060" + bs + "u0022TAIL y"},
		{"HEAD<&>'\x60\"TAIL", "x HEAD" + bs + bs + "u003C" + bs + bs + "u0026" + bs + bs + "u003E" + bs + bs + "u0027" + bs + bs + "u0060" + bs + bs + "u0022TAIL y"},
		{"HEAD\U0001F600TAIL", "x HEAD" + bs + "uD83D" + bs + "uDE00TAIL y"},
		{"HEAD" + bs + "TAIL", "x HEAD" + bs + "u005CTAIL y"},
		{"HEAD" + bs + "TAIL", "x HEAD" + bs + bs + bs + bs + "TAIL y"},
		{"HEAD\nTAIL", "x HEAD" + bs + bs + "nTAIL y"},
	}
	for _, c := range cases {
		out := scrubLiterals(c.text, []string{c.secret})
		if out != "x REDACTED y" {
			t.Errorf("secret %q in %q: got %q", c.secret, c.text, out)
		}
	}
	// Neighbouring text and a partial match are left alone.
	if out := scrubLiterals("HEADa+b keep", []string{"HEADa+b/cTAIL"}); out != "HEADa+b keep" {
		t.Errorf("partial match rewritten: %q", out)
	}
	// An alphanumeric secret takes the plain path.
	if out := scrubLiterals("a abc123 b", []string{"abc123"}); out != "a REDACTED b" {
		t.Errorf("alnum secret: %q", out)
	}
}
