package duplosdk

import (
	"strings"
	"testing"
)

// A SensitivePathEach segment blanks a leaf in every element of an array (or
// every value of an object), and the literal collected from the request is
// scrubbed from echoed text whatever the pair's key or isSensitive flag says.
func TestRedactPath_EachSegment(t *testing.T) {
	body := []byte(`{"credentials":[{"name":"a","dataEx":[{"key":"serviceAccountKey","value":"S1xyz"},{"key":"clientSecret","value":"S2+/=","isSensitive":false}]},{"name":"b","dataEx":[{"key":"region","value":"S3abc"}]}],` +
		`"systemCredential":{"dataEx":[{"key":"k","value":"S4def"}]},"byMap":{"x":{"value":"S5ghi"},"y":{"value":"S6jkl"}},"name":"keepme"}`)
	paths := [][]string{
		strings.Split("credentials.[].dataEx.[].value", "."),
		strings.Split("systemCredential.dataEx.[].value", "."),
		strings.Split("byMap.[].value", "."),
	}
	got := redactSecrets(body, paths...)
	for _, s := range []string{"S1xyz", "S2+/=", "S3abc", "S4def", "S5ghi", "S6jkl"} {
		if strings.Contains(got, s) {
			t.Errorf("redacted body still has %q: %s", s, got)
		}
	}
	if !strings.Contains(got, "keepme") || !strings.Contains(got, "serviceAccountKey") {
		t.Errorf("non-sensitive values were blanked: %s", got)
	}
	lits := requestSecretLiterals(body, paths...)
	if len(lits) != 6 {
		t.Fatalf("want 6 literals, got %v", lits)
	}
	echo := `error: bad payload ` + string(body)
	out := scrubLiterals(echo, lits)
	for _, s := range lits {
		if strings.Contains(out, s) {
			t.Errorf("scrubbed echo still has %q: %s", s, out)
		}
	}
	// Wildcard on a scalar or a missing key is a no-op, never a panic.
	redactPath("x", []string{SensitivePathEach, "value"})
	redactPath(map[string]any{"a": 1}, []string{"a", SensitivePathEach})
	redactPath([]any{"s", 2, nil}, []string{SensitivePathEach})
}
