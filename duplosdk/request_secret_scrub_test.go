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

// goEscaped is s in Go's encoding/json string form, without the quotes.
func goEscaped(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

// Every response text the client logs or surfaces has the request's injected
// secret values replaced, raw and Go JSON-escaped, when the backend quotes them
// back: the user-visible error detail, the error-body trace and a 2xx
// response-body trace. A value that would straddle the log cap is replaced
// before truncation. Text that is not one of the values stays readable.
func TestDoRequest_RedactsInjectedValuesQuotedInResponse(t *testing.T) {
	const alnum = "SCRUB-injected-secret-value"
	const special = `SCRUB-sp+e/c<i>&a"l\x`
	for _, tc := range []struct {
		name   string
		status int
		wrap   func(raw []byte) []byte
	}{
		{"400 plain text quoting the request", http.StatusBadRequest, func(raw []byte) []byte { return append([]byte("bad: "), raw...) }},
		{"400 plain text quoting the raw values", http.StatusBadRequest, func([]byte) []byte {
			return []byte("bad: visible-name key " + alnum + " and " + special)
		}},
		{"400 json message quoting the values", http.StatusBadRequest, func([]byte) []byte {
			out, _ := json.Marshal(map[string]string{"message": "bad: visible-name key " + alnum + " and " + special})
			return out
		}},
		{"200 plain text", http.StatusOK, func(raw []byte) []byte { return append([]byte("echo: "), raw...) }},
		{"400 value straddles the log cap", http.StatusBadRequest, func(raw []byte) []byte {
			pad := strings.Repeat("x", maxLoggedBody-len("bad: ")-15)
			return append([]byte("bad: "+pad), raw[bytes.Index(raw, []byte(alnum)):]...)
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
			ctx := WithRedactedValues(tflogtest.RootLogger(context.Background(), &out), alnum, special)
			// Plain fields: the injected values are not flagged isSensitive here, so
			// only the value scrub can hide them.
			req := map[string]any{"name": "visible-name", "a": alnum, "b": special}
			_, cerr := c.doRequestWithTimeout(ctx, 0, http.MethodPost, "/x", req)
			if tc.status >= 400 {
				if cerr == nil {
					t.Fatal("want an API error")
				}
				for _, s := range []string{alnum, alnum[:12], special, goEscaped(special), "SCRUB-sp+e"} {
					if strings.Contains(cerr.Error(), s) {
						t.Errorf("error detail leaks %q: %s", s, cerr.Error())
					}
				}
				if tc.name != "400 value straddles the log cap" && !strings.Contains(cerr.Error(), "visible-name") {
					t.Errorf("non-secret detail lost: %s", cerr.Error())
				}
			} else if cerr != nil {
				t.Fatal(cerr)
			}
			logged := out.String()
			for _, s := range []string{alnum[:12], "SCRUB-sp+e"} {
				if strings.Contains(logged, s) {
					t.Errorf("log leaks %q", s)
				}
			}
		})
	}
}

// Only the exact injected values are replaced: empty values are skipped, a
// value that merely shares a prefix is not touched, and a longer value that
// contains a shorter one is replaced whole.
func TestRedactValues(t *testing.T) {
	ctx := WithRedactedValues(context.Background(), "", "abc123", "abc123-long")
	if got := redactValues(ctx, "x abc123-long y abc123 z abc12 w"); got != "x REDACTED y REDACTED z abc12 w" {
		t.Errorf("got %q", got)
	}
	if got := redactValues(context.Background(), "keep abc123"); got != "keep abc123" {
		t.Errorf("no values must leave text unchanged: %q", got)
	}
	if WithRedactedValues(context.Background(), "") != context.Background() {
		t.Error("only empty values must leave the context unchanged")
	}
	// Values accumulate across calls (create body, then the post-create PUT).
	ctx = WithRedactedValues(WithRedactedValues(context.Background(), "one-secret"), "two-secret")
	if got := redactValues(ctx, "one-secret two-secret"); got != "REDACTED REDACTED" {
		t.Errorf("got %q", got)
	}
	const s = `q"<>&\`
	if got := redactValues(WithRedactedValues(context.Background(), s), "a "+goEscaped(s)+" b "+s+" c"); got != "a REDACTED b REDACTED c" {
		t.Errorf("escaped/raw: got %q", got)
	}
}
