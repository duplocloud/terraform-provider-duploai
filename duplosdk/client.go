package duplosdk

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

const defaultTimeout = 60 * time.Second

// bodyLogEnv turns on request/response BODY logging. Off unless the env var is
// set to a truthy value, because bodies routinely carry credentials and would
// otherwise end up in any log a user shares. Intended for local debugging
// against a dev host:
//
//	DUPLO_LOG_HTTP_BODIES=1 TF_LOG_PROVIDER=TRACE terraform apply
//
// Values are redacted by key name before anything is written — see redactBody.
const bodyLogEnv = "DUPLO_LOG_HTTP_BODIES"

// maxLoggedBody caps each logged body so a large list response cannot bury the
// rest of the log.
const maxLoggedBody = 8192

func bodyLoggingEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(bodyLogEnv))) {
	case "", "0", "false", "no":
		return false
	}
	return true
}

// secretKeyWords are the substrings that make a JSON field name — or a typed
// key/value pair's key — carry something that must not reach a log. Mirrors
// CredentialKeyUtils.IsSensitiveKey on the backend, minus a bare "key" so that
// harmless field names like "key" and "scopeIds" stay readable.
var secretKeyWords = []string{
	"password", "secret", "token", "apikey", "api_key", "credential",
	"privatekey", "private_key", "passphrase", "passcode", "bearer",
	"certificate", "connectionstring", "jwt", "sessionid",
}

func isSecretKeyName(k string) bool {
	l := strings.ToLower(k)
	for _, w := range secretKeyWords {
		if strings.Contains(l, w) {
			return true
		}
	}
	return false
}

// secretJSONKeyRe is the fallback for bodies that are not valid JSON.
var secretJSONKeyRe = regexp.MustCompile(
	`(?i)"([^"]*(password|secret|token|apikey|api_key|credential|privatekey|private_key|passphrase|passcode|bearer|certificate|connectionstring|jwt|sessionid)[^"]*)"\s*:\s*"[^"]*"`)

// sensitivePathsKey carries an endpoint's SensitivePaths on a request context.
type sensitivePathsKey struct{}

// withSensitivePaths returns ctx carrying paths (split into segments), or ctx
// itself when there are none.
func withSensitivePaths(ctx context.Context, paths []string) context.Context {
	if len(paths) == 0 {
		return ctx
	}
	segs := make([][]string, 0, len(paths))
	for _, p := range paths {
		if p != "" {
			segs = append(segs, strings.Split(p, "."))
		}
	}
	return context.WithValue(ctx, sensitivePathsKey{}, segs)
}

func sensitivePathsFrom(ctx context.Context) [][]string {
	segs, _ := ctx.Value(sensitivePathsKey{}).([][]string)
	return segs
}

// redactValuesKey carries the exact secret values the engine put in a request.
type redactValuesKey struct{}

// WithRedactedValues returns ctx carrying values (added to any it already
// carries). The client replaces each of them, raw and Go JSON-escaped, with
// REDACTED in the API error text and the logged request/response bodies.
// Empty values are skipped.
func WithRedactedValues(ctx context.Context, values ...string) context.Context {
	prev, _ := ctx.Value(redactValuesKey{}).([]string)
	vals := append([]string(nil), prev...)
	for _, v := range values {
		if v != "" {
			vals = append(vals, v)
		}
	}
	if len(vals) == len(prev) {
		return ctx
	}
	// Longest first, so a value containing another is replaced whole.
	sort.SliceStable(vals, func(i, j int) bool { return len(vals[i]) > len(vals[j]) })
	return context.WithValue(ctx, redactValuesKey{}, vals)
}

// redactValues replaces every occurrence of ctx's values in s.
func redactValues(ctx context.Context, s string) string {
	vals, _ := ctx.Value(redactValuesKey{}).([]string)
	for _, v := range vals {
		if b, err := json.Marshal(v); err == nil {
			s = strings.ReplaceAll(s, string(b[1:len(b)-1]), "REDACTED")
		}
		s = strings.ReplaceAll(s, v, "REDACTED")
	}
	return s
}

// redactFor is redactSecrets plus ctx's values, replaced before the structural
// pass (so before any truncation) and again after it (re-encoding can unescape
// a quoted value).
func redactFor(ctx context.Context, b []byte) string {
	return redactValues(ctx, redactSecrets([]byte(redactValues(ctx, string(b))), sensitivePathsFrom(ctx)...))
}

// logBody is redactBody plus ctx's values, like redactFor.
func logBody(ctx context.Context, b []byte) string {
	return redactValues(ctx, redactBody([]byte(redactValues(ctx, string(b))), sensitivePathsFrom(ctx)...))
}

// redactPath blanks the string value at path in doc, if there is one.
func redactPath(doc any, path []string) {
	for i, seg := range path {
		m, ok := doc.(map[string]any)
		if !ok {
			return
		}
		if i == len(path)-1 {
			if s, isStr := m[seg].(string); isStr && s != "" {
				m[seg] = "REDACTED"
			}
			return
		}
		doc = m[seg]
	}
}

// redactBody hides secret-looking values and truncates the result.
//
// It parses the body and walks it, rather than pattern-matching the raw text,
// because DuploAI carries credentials in a TYPED KEY/VALUE shape —
// {"key":"token","value":"<secret>"} — where the field holding the secret is
// named "value". A field-name match alone never fires on that, so the secret
// would be logged in the clear.
//
// Best-effort: a debugging aid, not a guarantee. Do not enable body logging
// against a host whose data you would not paste into a ticket.
//
// paths are extra dot-path segments (an endpoint's SensitivePaths) blanked at
// the body root and under a {"data": ...} response envelope.
func redactBody(b []byte, paths ...[]string) string {
	if len(b) == 0 {
		return "(empty)"
	}
	out := redactSecrets(b, paths...)
	if len(out) > maxLoggedBody {
		out = out[:maxLoggedBody] + fmt.Sprintf("... (truncated, %d bytes total)", len(b))
	}
	return out
}

// redactSecrets is redactBody without the log-size cap: the same secret
// blanking, for text shown to the user in full (an API error message).
func redactSecrets(b []byte, paths ...[]string) string {
	out := string(b)
	var doc any
	if err := json.Unmarshal(b, &doc); err == nil {
		redactJSONValue(doc)
		for _, p := range paths {
			redactPath(doc, p)
			if env, ok := doc.(map[string]any); ok {
				redactPath(env["data"], p)
			}
		}
		// No HTML escaping: this text reaches the user, and json.Marshal would turn
		// "name must be <= 63 chars" into "\u003c= 63".
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(doc); err == nil {
			out = strings.TrimSuffix(buf.String(), "\n")
		}
	} else {
		// Not JSON (an HTML error page, a plain-text message): fall back to the
		// field-name pattern, which is all that is possible without structure.
		out = secretJSONKeyRe.ReplaceAllString(out, `"$1":"REDACTED"`)
	}
	return out
}

// redactJSONValue walks a decoded body in place, blanking secret string values.
func redactJSONValue(v any) {
	switch t := v.(type) {
	case map[string]any:
		// Typed key/value pair — the secret lives under "value", named by a
		// sibling "key". The key name itself is left readable so the log still
		// says WHICH credential field was sent.
		if k, ok := t["key"].(string); ok && isSecretKeyName(k) {
			if _, isStr := t["value"].(string); isStr {
				t["value"] = "REDACTED"
			}
		}
		// A typed pair the body itself flags as sensitive ("isSensitive": true)
		// is a secret whatever its key is called ("accessKeyId", "clientId"):
		// write-only credential values are always sent this way.
		if sens, ok := t["isSensitive"].(bool); ok && sens {
			if v, isStr := t["value"].(string); isStr && v != "" {
				t["value"] = "REDACTED"
			}
		}
		// Azure Key Vault secret shape ({"name", "value", "contentType", ...}):
		// the secret itself sits under the neutral "value" key.
		if _, ok := t["contentType"]; ok {
			if v, isStr := t["value"].(string); isStr && v != "" {
				t["value"] = "REDACTED"
			}
		}
		for k, child := range t {
			if s, ok := child.(string); ok {
				if isSecretKeyName(k) && s != "" {
					t[k] = "REDACTED"
				}
				continue
			}
			redactJSONValue(child)
		}
	case []any:
		for _, child := range t {
			redactJSONValue(child)
		}
	}
}

// Client is the API client for the DuploCloud AI service.
type Client struct {
	httpClient *http.Client
	HostURL    string
	Token      string

	// timeout is the per-request deadline applied when a caller does not ask for
	// a longer one. It lives here rather than on http.Client.Timeout so a single
	// slow operation can be given more room without loosening every other call:
	// http.Client.Timeout is a hard ceiling that would clamp a longer per-request
	// context. See callAPIWithTimeout.
	timeout time.Duration

	// UserAgent, when set, is sent as the User-Agent header on every request.
	UserAgent string
}

// NewClient constructs a new Client. sslNoVerify disables certificate checking
// for development environments only. A timeout <= 0 falls back to
// defaultTimeout.
func NewClient(hostURL, token string, sslNoVerify bool, timeout time.Duration) (*Client, error) {
	if hostURL == "" {
		return nil, fmt.Errorf("duplo_host must not be empty")
	}
	if token == "" {
		return nil, fmt.Errorf("duplo_token must not be empty")
	}
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	transport := &http.Transport{
		Proxy:           http.ProxyFromEnvironment,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: sslNoVerify}, //nolint:gosec
	}
	return &Client{
		// No http.Client.Timeout: it is a ceiling over the whole call and would
		// clamp the longer per-request deadlines that slow operations need. Every
		// request instead carries a context deadline (c.timeout by default), so
		// nothing can hang indefinitely.
		httpClient: &http.Client{Transport: transport},
		HostURL:    strings.TrimRight(hostURL, "/"),
		Token:      token,
		timeout:    timeout,
	}, nil
}

// ── HTTP helpers ──────────────────────────────────────────────────────────

// doRequestWithTimeout issues one request under an explicit deadline. A
// non-positive or shorter-than-default timeout falls back to the client
// default, so a caller can only ever ask for MORE room, never less — pass 0 for
// the default.
func (c *Client) doRequestWithTimeout(ctx context.Context, timeout time.Duration, method, path string, body interface{}) ([]byte, ClientError) {
	// A Client built literally (rather than via NewClient) has a zero timeout,
	// which would make every context deadline already expired — a confusing
	// "context deadline exceeded" on the first call. Floor it.
	base := c.timeout
	if base <= 0 {
		base = defaultTimeout
	}
	if timeout < base {
		timeout = base
	}
	url := c.HostURL + path
	tflog.Trace(ctx, fmt.Sprintf("duplo-request: %s %s (deadline=%s)", method, url, timeout))

	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, newClientError(0, fmt.Errorf("marshalling request: %w", err))
		}
		if bodyLoggingEnabled() {
			tflog.Trace(ctx, fmt.Sprintf("duplo-request-body: %s %s: %s", method, url, logBody(ctx, b)))
		}
		reqBody = strings.NewReader(string(b))
	}

	// The request runs under its own per-call deadline and deliberately NOT
	// under the Terraform request's cancellation (WithoutCancel keeps only its
	// values, for logging). Cancelling an in-flight create on Ctrl-C could cut
	// a request the backend already acted on, leaving an object Terraform never
	// records; so backend calls behave exactly as before.
	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, method, url, reqBody)
	if err != nil {
		tflog.Trace(ctx, fmt.Sprintf("duplo-request: %s %s: cannot build request: %s", method, url, err))
		return nil, newClientError(0, fmt.Errorf("creating request: %w", err))
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		tflog.Trace(ctx, fmt.Sprintf("duplo-request: %s %s: failed: %s", method, url, err))
		return nil, newClientError(0, fmt.Errorf("executing request: %w", err))
	}
	defer resp.Body.Close() //nolint:errcheck

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, newClientError(resp.StatusCode, fmt.Errorf("reading response: %w", err))
	}

	tflog.Trace(ctx, fmt.Sprintf("duplo-response: %s %s: status=%d", method, url, resp.StatusCode))
	if bodyLoggingEnabled() {
		tflog.Trace(ctx, fmt.Sprintf("duplo-response-body: %s %s: status=%d: %s",
			method, url, resp.StatusCode, logBody(ctx, respBody)))
	}

	if resp.StatusCode == http.StatusNotFound {
		return nil, newClientError(resp.StatusCode, fmt.Errorf("not found"))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Surface whatever the backend returned. Many auth/permission failures
		// (401/403) come back with an empty body and put the reason in the
		// WWW-Authenticate header instead, so fall back to that + the HTTP
		// status text rather than emitting a blank message.
		// The message reaches the user's terminal and CI logs, so secrets an error
		// body echoes are blanked here too. The raw body stays on the error for
		// the endpoint's NotFound rules (asNotFound / errorBody).
		detail := strings.TrimSpace(redactFor(ctx, respBody))
		if detail == "" {
			detail = http.StatusText(resp.StatusCode)
			if wa := strings.TrimSpace(resp.Header.Get("WWW-Authenticate")); wa != "" {
				detail += " (WWW-Authenticate: " + wa + ")"
			}
		}
		// Redacted like a logged body: an error may echo the request (or a cloud
		// SDK error relayed by the backend may quote a secret field).
		tflog.Trace(ctx, fmt.Sprintf("duplo-response: %s %s: error body: %q", method, url, logBody(ctx, respBody)))
		return nil, newResponseError(resp.StatusCode, fmt.Errorf("API error %d: %s", resp.StatusCode, detail), string(respBody))
	}

	return respBody, nil
}

// callAPIWithTimeout issues a request with an arbitrary HTTP method and
// optionally decodes the response body into out. A nil req sends no body; a nil
// out discards the response. This one helper backs every CRUD verb, including
// the non-REST verbs a resource Endpoint may configure.
//
// timeout is the per-request deadline; pass 0 for the client default. Give a
// longer one to operations the backend performs synchronously and slowly — a
// cloud teardown can run for minutes, and disconnecting mid-flight does not
// merely lose the reply, it cancels the server's work.
func (c *Client) callAPIWithTimeout(ctx context.Context, timeout time.Duration, method, path string, req, out interface{}) ClientError {
	body, err := c.doRequestWithTimeout(ctx, timeout, method, path, req)
	if err != nil {
		return err
	}
	if out != nil {
		// UseNumber so JSON numbers decode as json.Number (not float64),
		// preserving int64 precision beyond 2^53.
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		if jsonErr := dec.Decode(out); jsonErr != nil {
			return newClientError(0, fmt.Errorf("unmarshalling response: %w", jsonErr))
		}
	}
	return nil
}
