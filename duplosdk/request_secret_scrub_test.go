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

// requestSecretLiterals collects exactly the request values structural
// redaction blanks: isSensitive pairs, secret-named fields, secret-keyed typed
// pairs and the endpoint's SensitivePaths. Neutral values are not collected.
func TestRequestSecretLiterals(t *testing.T) {
	body := []byte(`{"name":"p1","value":"path-secret","data":{"value":"env-secret"},` +
		`"credentials":[{"key":"accessKeyId","value":"pair-secret","isSensitive":true},` +
		`{"key":"region","value":"us-east-1","isSensitive":false},` +
		`{"key":"apiToken","value":"keyed-secret"}],"spec":{"dbPassword":"field-secret"}}`)
	got := requestSecretLiterals(body, []string{"value"})
	want := map[string]bool{"path-secret": true, "env-secret": true, "pair-secret": true, "keyed-secret": true, "field-secret": true}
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
		" nohtml " + jsonStringBody(s, false)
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
