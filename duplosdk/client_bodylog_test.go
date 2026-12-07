package duplosdk

import (
	"strings"
	"testing"
)

// Body logging is a local-debugging aid, so it must be OFF unless explicitly
// switched on — bodies routinely carry credentials.
func TestBodyLogging_DisabledByDefault(t *testing.T) {
	for _, v := range []string{"", "0", "false", "no", "  "} {
		t.Setenv(bodyLogEnv, v)
		if bodyLoggingEnabled() {
			t.Errorf("body logging must stay off for %q", v)
		}
	}
	for _, v := range []string{"1", "true", "yes", "on"} {
		t.Setenv(bodyLogEnv, v)
		if !bodyLoggingEnabled() {
			t.Errorf("body logging should be on for %q", v)
		}
	}
}

// Secret-looking values must never reach the log, whatever resource they belong
// to — the redaction keys off the JSON field name, not a known schema.
func TestRedactBody_HidesSecrets(t *testing.T) {
	in := []byte(`{"spec":{"administratorLogin":"pgadmin",` +
		`"administratorLoginPassword":"PLACEHOLDER-pg-password",` +
		`"authConfig":{"tenantId":"abc"},` +
		`"credentials":[{"key":"token","value":"PLACEHOLDER-provider-token"},` +
		`{"key":"certificateAuthorityData","value":"PLACEHOLDER-ca-data"},` +
		`{"key":"iamRoleArn","value":"arn:aws:iam::1234:role/NotASecret"}],` +
		`"apiKey":"PLACEHOLDER-api-key","storageSizeGB":32}}`)

	got := redactBody(in)

	for _, secret := range []string{
		"PLACEHOLDER-pg-password",
		"PLACEHOLDER-api-key",
		// Typed key/value pairs: the secret sits under a field named "value",
		// so a field-name match alone never fires — this is the case that
		// leaked provider credentials before the walk-the-document rewrite.
		"PLACEHOLDER-provider-token",
		"PLACEHOLDER-ca-data",
	} {
		if strings.Contains(got, secret) {
			t.Errorf("secret leaked into the log: %q\n%s", secret, got)
		}
	}
	// Non-secret fields must survive, or the log is useless for debugging.
	if !strings.Contains(got, `"administratorLogin":"pgadmin"`) {
		t.Errorf("non-secret field was redacted:\n%s", got)
	}
	// The credential's KEY name stays readable — you need to know which field
	// was sent — and a non-secret typed value is not blanked.
	if !strings.Contains(got, `"token"`) {
		t.Errorf("credential key name should stay visible:\n%s", got)
	}
	if !strings.Contains(got, "arn:aws:iam::1234:role/NotASecret") {
		t.Errorf("a non-secret typed value must not be redacted:\n%s", got)
	}
	if !strings.Contains(got, `"storageSizeGB":32`) {
		t.Errorf("numeric field was mangled:\n%s", got)
	}
}

func TestRedactBody_TruncatesAndHandlesEmpty(t *testing.T) {
	if got := redactBody(nil); got != "(empty)" {
		t.Errorf("empty body = %q, want (empty)", got)
	}
	big := []byte(`{"data":"` + strings.Repeat("x", maxLoggedBody*2) + `"}`)
	got := redactBody(big)
	if len(got) > maxLoggedBody+80 {
		t.Errorf("logged body not truncated: %d bytes", len(got))
	}
	if !strings.Contains(got, "truncated") {
		t.Errorf("truncation not signposted:\n%s", got[:120])
	}
}

// A body that is not JSON (an HTML error page, a plain message) still gets the
// field-name pass rather than being logged verbatim or dropped.
func TestRedactBody_NonJSONFallsBackToPatternMatch(t *testing.T) {
	in := []byte(`<html>oops "password":"PLACEHOLDER-leak" </html>`)
	got := redactBody(in)
	if strings.Contains(got, "PLACEHOLDER-leak") {
		t.Errorf("secret leaked from a non-JSON body:\n%s", got)
	}
	if !strings.Contains(got, "<html>") {
		t.Errorf("non-JSON body should still be readable:\n%s", got)
	}
}

// An endpoint's SensitivePaths blank a secret under a neutral key (a Key Vault
// secret "value" sent without contentType), at the root and under the
// {"data": ...} envelope, and also in a non-2xx error body; other fields stay.
func TestRedactBody_SensitivePaths(t *testing.T) {
	paths := [][]string{{"value"}, {"spec", "pw"}}
	got := redactBody([]byte(`{"name":"s1","value":"PLACEHOLDER-a","spec":{"pw":"PLACEHOLDER-b","n":"keep"}}`), paths...)
	got += redactBody([]byte(`{"data":{"value":"PLACEHOLDER-c"}}`), paths...)
	for _, s := range []string{"PLACEHOLDER-a", "PLACEHOLDER-b", "PLACEHOLDER-c"} {
		if strings.Contains(got, s) {
			t.Errorf("sensitive path not redacted: %s\n%s", s, got)
		}
	}
	if !strings.Contains(got, `"name":"s1"`) || !strings.Contains(got, `"n":"keep"`) {
		t.Errorf("non-sensitive fields must survive:\n%s", got)
	}
	if got := redactBody([]byte(`{"value":"plain"}`)); !strings.Contains(got, "plain") {
		t.Errorf("a neutral key with no sensitive path or contentType sibling must stay readable: %s", got)
	}
}

// A typed {key,value} pair flagged "isSensitive": true is redacted even when
// its key name gives no hint (write-only credential values such as
// accessKeyId/clientId), in a request body, under the {"data": ...} response
// envelope and in error text; an unflagged or isSensitive=false pair stays.
func TestRedactBody_IsSensitiveTypedPair(t *testing.T) {
	in := []byte(`{"credentials":[{"name":"prod","dataEx":[` +
		`{"key":"accessKeyId","value":"PLACEHOLDER-akid","isSensitive":true},` +
		`{"key":"region","value":"us-west-2","isSensitive":false},` +
		`{"key":"zone","value":"z1"}]}],` +
		`"systemCredential":{"dataEx":[{"key":"clientId","value":"PLACEHOLDER-cid","isSensitive":true}]}}`)
	got := redactBody(in)
	got += redactBody([]byte(`{"data":{"dataEx":[{"key":"clientId","value":"PLACEHOLDER-env","isSensitive":true}]}}`))
	got += redactSecrets([]byte(`{"error":{"key":"accessKeyId","value":"PLACEHOLDER-err","isSensitive":true}}`))
	for _, s := range []string{"PLACEHOLDER-akid", "PLACEHOLDER-cid", "PLACEHOLDER-env", "PLACEHOLDER-err"} {
		if strings.Contains(got, s) {
			t.Errorf("isSensitive value leaked: %s\n%s", s, got)
		}
	}
	for _, keep := range []string{`"accessKeyId"`, `"clientId"`, "us-west-2", "z1"} {
		if !strings.Contains(got, keep) {
			t.Errorf("%s must stay readable:\n%s", keep, got)
		}
	}
	// A string "true" is not the backend's bool flag and does not trigger.
	if got := redactBody([]byte(`{"key":"k","value":"plain","isSensitive":"true"}`)); !strings.Contains(got, "plain") {
		t.Errorf("only a bool isSensitive=true redacts: %s", got)
	}
}
