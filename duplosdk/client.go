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
	"unicode/utf16"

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

// SensitivePathEach is a SensitivePaths segment matching every element of an
// array (or every value of an object) at that level, so a sensitive leaf nested
// in a list of objects ("credentials.[].dataEx.[].value") is reachable.
const SensitivePathEach = "[]"

// redactPath blanks the string value at path in doc, if there is one. A
// SensitivePathEach segment fans out over every array element or object value.
func redactPath(doc any, path []string) {
	for i, seg := range path {
		if seg == SensitivePathEach {
			switch t := doc.(type) {
			case []any:
				for _, e := range t {
					redactPath(e, path[i+1:])
				}
			case map[string]any:
				for _, e := range t {
					redactPath(e, path[i+1:])
				}
			}
			return
		}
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
	return redactBodyScrubbed(b, nil, paths...)
}

// redactBodyScrubbed is redactBody that also removes every literal in secrets
// (see requestSecretLiterals) BEFORE truncating, so a cut never leaves a
// secret's prefix in the log.
func redactBodyScrubbed(b []byte, secrets []string, paths ...[]string) string {
	if len(b) == 0 {
		return "(empty)"
	}
	out := scrubLiterals(redactSecrets(b, paths...), secrets)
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

// requestSecretLiterals returns the string values in a request body that the
// request or the spec DECLARES secret: typed pairs flagged "isSensitive": true,
// typed pairs whose key names a secret (unless flagged "isSensitive": false),
// Key Vault secret values, and the endpoint's SensitivePaths. A response may
// quote the request as TEXT (a plain-text error page with the raw JSON
// appended, or a JSON error whose "message" string embeds the serialized
// request); there the structure is lost and only a literal scrub of the values
// that were actually sent can keep them out of logs and errors.
//
// Plain fields that are blanked in logs only because their NAME looks secret
// (a metadata entry "tokenAccount" = "123456789012") are NOT collected: the name
// heuristic is a log-safety guess, and scrubbing such a value as a substring
// from free text would rewrite ordinary words in the backend's error message.
// Spec-declared secrets reach this list through SensitivePaths instead.
func requestSecretLiterals(b []byte, paths ...[]string) []string {
	var orig, red any
	if json.Unmarshal(b, &orig) != nil || json.Unmarshal(b, &red) != nil {
		return nil
	}
	redactDeclaredSecrets(red)
	for _, p := range paths {
		redactPath(red, p)
		if env, ok := red.(map[string]any); ok {
			redactPath(env["data"], p)
		}
	}
	seen := map[string]bool{}
	var out []string
	var walk func(o, r any)
	walk = func(o, r any) {
		switch ot := o.(type) {
		case map[string]any:
			rt, _ := r.(map[string]any)
			for k, ov := range ot {
				walk(ov, rt[k])
			}
		case []any:
			rt, _ := r.([]any)
			for i, ov := range ot {
				if i < len(rt) {
					walk(ov, rt[i])
				}
			}
		case string:
			if rs, ok := r.(string); ok && rs == "REDACTED" && ot != "" && ot != "REDACTED" && !seen[ot] {
				seen[ot] = true
				out = append(out, ot)
			}
		}
	}
	walk(orig, red)
	// Longest first, so a secret that contains a shorter one is removed whole.
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// scrubLiterals replaces every occurrence of each secret in text with REDACTED:
// raw, and JSON-string-escaped once or twice (a request quoted inside a JSON
// string, and that string re-quoted) in ANY common encoder's dialect — Go's
// encoding/json (lowercase \u003c, '+' and non-ASCII raw) and .NET
// System.Text.Json's default encoder (plus, apostrophe, backtick, angle
// brackets, ampersand, double quote and every non-ASCII rune as \uXXXX,
// uppercase hex), or a mix of the two.
func scrubLiterals(text string, secrets []string) string {
	for _, s := range secrets {
		if s == "" {
			continue
		}
		if isAlnum(s) {
			// No encoder escapes letters or digits: every form is the raw one.
			text = strings.ReplaceAll(text, s, "REDACTED")
			continue
		}
		re, err := regexp.Compile(secretLiteralPattern(s))
		if err != nil {
			text = strings.ReplaceAll(text, s, "REDACTED")
			continue
		}
		text = re.ReplaceAllLiteralString(text, "REDACTED")
	}
	return text
}

func isAlnumRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

func isAlnum(s string) bool {
	for _, r := range s {
		if !isAlnumRune(r) {
			return false
		}
	}
	return true
}

// maxScrubDepth is how many JSON-string escapings of a secret are matched.
const maxScrubDepth = 2

// secretLiteralPattern is a regexp matching s raw or escaped 1..maxScrubDepth
// times. Deeper forms come first so the longest encoding is removed whole.
func secretLiteralPattern(s string) string {
	alts := make([]string, 0, maxScrubDepth+1)
	for d := maxScrubDepth; d >= 0; d-- {
		var b strings.Builder
		for _, r := range s {
			b.WriteString(escapedRunePattern(r, d))
		}
		alts = append(alts, "(?:"+b.String()+")")
	}
	return strings.Join(alts, "|")
}

// jsonShortEscapes maps a rune to the letter of its two-character JSON escape.
var jsonShortEscapes = map[rune]rune{'"': '"', '\\': '\\', '/': '/', '\b': 'b', '\f': 'f', '\n': 'n', '\r': 'r', '\t': 't'}

// escapedRunePattern matches rune r after depth JSON-string escapings, each by
// any encoder: r raw where JSON allows it, its short escape (\" \\ \/ \n ...),
// or \uXXXX (UTF-16 units, either hex case).
func escapedRunePattern(r rune, depth int) string {
	if depth == 0 {
		return regexp.QuoteMeta(string(r))
	}
	// Letters and digits are never escaped by any JSON encoder.
	if isAlnumRune(r) {
		return string(r)
	}
	var forms []string
	if r >= 0x20 && r != '"' && r != '\\' {
		forms = append(forms, escapedRunePattern(r, depth-1))
	}
	if c, ok := jsonShortEscapes[r]; ok {
		forms = append(forms, escapedRunePattern('\\', depth-1)+escapedRunePattern(c, depth-1))
	}
	var u strings.Builder
	for _, unit := range utf16.Encode([]rune{r}) {
		u.WriteString(escapedRunePattern('\\', depth-1) + escapedRunePattern('u', depth-1))
		for _, h := range fmt.Sprintf("%04x", unit) {
			if h >= 'a' {
				u.WriteString("[" + string(h) + string(h-'a'+'A') + "]")
			} else {
				u.WriteRune(h)
			}
		}
	}
	forms = append(forms, u.String())
	return "(?:" + strings.Join(forms, "|") + ")"
}

// redactJSONValue walks a decoded body in place, blanking secret string values.
func redactJSONValue(v any) { redactJSONValueMode(v, true) }

// redactDeclaredSecrets is redactJSONValue without the field-NAME heuristic:
// only values the body itself declares secret (typed pairs) are blanked.
func redactDeclaredSecrets(v any) { redactJSONValueMode(v, false) }

func redactJSONValueMode(v any, byFieldName bool) {
	switch t := v.(type) {
	case map[string]any:
		// Typed key/value pair — the secret lives under "value", named by a
		// sibling "key". The key name itself is left readable so the log still
		// says WHICH credential field was sent.
		// In declared-only mode a pair explicitly flagged "isSensitive": false is
		// taken at its word.
		sens, hasSens := t["isSensitive"].(bool)
		if k, ok := t["key"].(string); ok && isSecretKeyName(k) && (byFieldName || !hasSens || sens) {
			if _, isStr := t["value"].(string); isStr {
				t["value"] = "REDACTED"
			}
		}
		// A typed pair the body itself flags as sensitive ("isSensitive": true)
		// is a secret whatever its key is called ("accessKeyId", "clientId"):
		// write-only credential values are always sent this way.
		if hasSens && sens {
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
				if byFieldName && isSecretKeyName(k) && s != "" {
					t[k] = "REDACTED"
				}
				continue
			}
			redactJSONValueMode(child, byFieldName)
		}
	case []any:
		for _, child := range t {
			redactJSONValueMode(child, byFieldName)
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

	paths := sensitivePathsFrom(ctx)
	// secrets are the literal values this request carries that redaction blanks;
	// they are scrubbed from every response text we log or surface, in case the
	// backend quotes the request back as plain text.
	var secrets []string
	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, newClientError(0, fmt.Errorf("marshalling request: %w", err))
		}
		if bodyLoggingEnabled() {
			tflog.Trace(ctx, fmt.Sprintf("duplo-request-body: %s %s: %s", method, url, redactBody(b, paths...)))
		}
		secrets = requestSecretLiterals(b, paths...)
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
			method, url, resp.StatusCode, redactBodyScrubbed(respBody, secrets, paths...)))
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
		detail := strings.TrimSpace(scrubLiterals(redactSecrets(respBody, paths...), secrets))
		if detail == "" {
			detail = http.StatusText(resp.StatusCode)
			if wa := strings.TrimSpace(resp.Header.Get("WWW-Authenticate")); wa != "" {
				detail += " (WWW-Authenticate: " + wa + ")"
			}
		}
		// Redacted like a logged body: an error may echo the request (or a cloud
		// SDK error relayed by the backend may quote a secret field).
		tflog.Trace(ctx, fmt.Sprintf("duplo-response: %s %s: error body: %q", method, url, redactBodyScrubbed(respBody, secrets, paths...)))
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
