package duplocloud

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// DUPLOAI-3039 review: backends older than 0.2.23 still decide access from the
// legacy allowed_workspaces lists and do not know resource_grants, so any text
// that says a list is unused/ineffective (or that resource_grants is the only
// thing consulted) must condition that claim on backend release 0.2.23 in the
// same sentence.

// legacyClaimPhrases are the "this is not used / not consulted" claims. Matched
// case-insensitively.
var legacyClaimPhrases = []string{
	"no effect",
	"block nothing",
	"no longer uses",
	"no longer used",
	"not used",
	"does not use",
	"nothing reads",
	"only thing consulted",
	"ignored",
}

// legacyClaimAllowlist holds structural phrases that contain a claim word but
// say nothing about which backend release reads a list. Each is removed from a
// sentence (case-insensitively) before the claim match, so any other claim in
// the same sentence is still caught.
//   - "ignored on any other rule": resource_grants allow/deny `scopes` are read
//     only from rules whose path ends at a workspace.
//   - "ignored on a deny rule": resource_grants deny `allow_all_children` has
//     no meaning on a deny (spec description).
//   - "(and is ignored) on a deny rule": same fact, resource example comment.
var legacyClaimAllowlist = []string{
	"ignored on any other rule",
	"(and is ignored) on a deny rule",
	"ignored on a deny rule",
}

var sentenceSplit = regexp.MustCompile(`[.!?](\s+|$)`)

// unconditionedLegacyClaims returns every sentence of text that makes a legacy
// claim without mentioning 0.2.23 in that same sentence.
func unconditionedLegacyClaims(text string) []string {
	var bad []string
	for _, s := range sentenceSplit.Split(text, -1) {
		l := strings.ToLower(s)
		for _, a := range legacyClaimAllowlist {
			l = strings.ReplaceAll(l, a, "")
		}
		for _, c := range legacyClaimPhrases {
			if strings.Contains(l, c) && !strings.Contains(s, "0.2.23") {
				bad = append(bad, strings.TrimSpace(s))
				break
			}
		}
	}
	return bad
}

// exampleCommentBlocks joins each run of consecutive `#` comment lines of a .tf
// file into one text, so a sentence wrapped across lines is checked whole.
func exampleCommentBlocks(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var blocks []string
	var cur []string
	flush := func() {
		if len(cur) > 0 {
			blocks = append(blocks, strings.Join(cur, " "))
			cur = nil
		}
	}
	for _, line := range strings.Split(string(raw), "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "#") {
			c := strings.TrimSpace(strings.TrimLeft(trim, "#"))
			if c == "" {
				flush()
				continue
			}
			cur = append(cur, c)
			continue
		}
		flush()
	}
	flush()
	return blocks
}

func TestPSLegacyWording_NoEffectClaimsConditionedOnBackendRelease(t *testing.T) {
	spec := customerManagedSpecs(t)["admin_permission_set"]
	if spec == nil {
		t.Fatal("no admin_permission_set spec")
	}
	var walk func(prefix string, attrs []AttributeSpec)
	walk = func(prefix string, attrs []AttributeSpec) {
		for i := range attrs {
			a := &attrs[i]
			path := prefix + a.Name
			for _, s := range unconditionedLegacyClaims(a.Description) {
				t.Errorf("%s description: claim without 0.2.23 in the same sentence: %q", path, s)
			}
			for _, s := range unconditionedLegacyClaims(a.Deprecated) {
				t.Errorf("%s deprecated: claim without 0.2.23 in the same sentence: %q", path, s)
			}
			walk(path+".", a.Attributes)
		}
	}
	walk("", spec.Attributes)
	for _, s := range unconditionedLegacyClaims(spec.Description) {
		t.Errorf("resource description: claim without 0.2.23 in the same sentence: %q", s)
	}

	for _, f := range []string{
		"../examples/resources/duploai_admin_permission_set/resource.tf",
		"../examples/data-sources/duploai_admin_permission_set/data-source.tf",
	} {
		for _, b := range exampleCommentBlocks(t, f) {
			for _, s := range unconditionedLegacyClaims(b) {
				t.Errorf("%s comment: claim without 0.2.23 in the same sentence: %q", f, s)
			}
		}
	}

	aw := spec.attr("allowed_workspaces")
	if aw == nil {
		t.Fatal("no allowed_workspaces attribute")
	}
	for _, n := range []string{"denied_scopes", "allowed_agents", "denied_agents"} {
		var found *AttributeSpec
		for i := range aw.Attributes {
			if aw.Attributes[i].Name == n {
				found = &aw.Attributes[i]
			}
		}
		if found == nil {
			t.Errorf("allowed_workspaces.%s missing", n)
			continue
		}
		if !strings.Contains(found.Description, "older than 0.2.23") {
			t.Errorf("allowed_workspaces.%s description lacks %q: %q", n, "older than 0.2.23", found.Description)
		}
	}
}

// The checker itself must reject the bypasses the review found.
func TestPSLegacyWording_CheckerRejectsBypasses(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		wantBad    bool
	}{
		{"deprecated claim, no release", "Deprecated: entries are not used to decide access.", true},
		{"claim and release in different sentences", "Entries here have no effect and block nothing. See backend 0.2.23 notes.", true},
		{"case-insensitive", "Nothing Reads it when deciding access.", true},
		{"only thing consulted", "Grants are the only thing consulted.", true},
		{"allowlist does not hide another claim", "Ignored on any other rule, and this list is not used.", true},
		{"claim conditioned in sentence", "From backend 0.2.23 entries have no effect.", false},
		{"structural ignored", "Read only from workspace rules and ignored on any other rule.", false},
		{"structural ignored on deny", "Ignored on a deny rule — a deny covers the subtree.", false},
	} {
		got := len(unconditionedLegacyClaims(tc.text)) > 0
		if got != tc.wantBad {
			t.Errorf("%s: flagged=%v, want %v (%q)", tc.name, got, tc.wantBad, tc.text)
		}
	}
}
