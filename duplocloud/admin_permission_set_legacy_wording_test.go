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

// legacyClaimPhrases are the "this is not used / not consulted" claims, plus
// the "grants decide access" claims (resource_grants is only read from backend
// 0.2.23). Matched case-insensitively. "not enforced" deliberately does not
// match the conditioned "still enforce" wording.
var legacyClaimPhrases = []string{
	"access is expressed as",
	"decide what this permission set",
	"not enforced",
	"unused",
	"no longer read",
	"not consulted",
	"never read",
	"disregarded",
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

// clauseSplit splits text into clauses: sentence ends, semicolons, em dashes
// and ` -- `. The 0.2.23 condition must sit in the claim's own clause, so a
// condition in a neighbouring clause ("needs 0.2.23; entries have no effect")
// does not count.
var clauseSplit = regexp.MustCompile(`[.!?](\s+|$)|;|—| -- `)

// unconditionedLegacyClaims returns every clause of text that makes a legacy
// claim without mentioning 0.2.23 in that same clause.
func unconditionedLegacyClaims(text string) []string {
	var bad []string
	for _, s := range clauseSplit.Split(text, -1) {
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

// exampleCommentBlocks joins each run of consecutive `#` or `//` comment lines of a .tf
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
		if strings.HasPrefix(trim, "#") || strings.HasPrefix(trim, "//") {
			c := strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(trim, "#"), "/"))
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
				t.Errorf("%s description: claim without 0.2.23 in the same clause: %q", path, s)
			}
			for _, s := range unconditionedLegacyClaims(a.Deprecated) {
				t.Errorf("%s deprecated: claim without 0.2.23 in the same clause: %q", path, s)
			}
			walk(path+".", a.Attributes)
		}
	}
	walk("", spec.Attributes)
	for _, s := range unconditionedLegacyClaims(spec.Description) {
		t.Errorf("resource description: claim without 0.2.23 in the same clause: %q", s)
	}

	for _, f := range []string{
		"../examples/resources/duploai_admin_permission_set/resource.tf",
		"../examples/data-sources/duploai_admin_permission_set/data-source.tf",
	} {
		for _, b := range exampleCommentBlocks(t, f) {
			for _, s := range unconditionedLegacyClaims(b) {
				t.Errorf("%s comment: claim without 0.2.23 in the same clause: %q", f, s)
			}
		}
	}

	aw := spec.attr("allowed_workspaces")
	if aw == nil {
		t.Fatal("no allowed_workspaces attribute")
	}
	for _, n := range []string{"allowed_scopes", "denied_scopes", "allowed_agents", "denied_agents"} {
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
		if !strings.Contains(found.Description, "From DuploAI backend release 0.2.23") {
			t.Errorf("allowed_workspaces.%s description lacks %q: %q", n, "From DuploAI backend release 0.2.23", found.Description)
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
		{"condition in neighbouring clause (semicolon)", "`resource_grants` needs backend 0.2.23; entries in this list have no effect.", true},
		{"condition in neighbouring clause (em dash)", "Entries have no effect — see the 0.2.23 changelog for resource_grants.", true},
		{"condition in neighbouring clause (double dash)", "From 0.2.23 grants apply -- this list is unused.", true},
		{"grants-decide claim", "Access is expressed as hierarchical resource grants.", true},
		{"rule lists decide", "The rule lists that decide what this permission set reaches.", true},
		{"not enforced", "These patterns are not enforced.", true},
		{"unused", "This list is unused.", true},
		{"no longer read", "The list is no longer read.", true},
		{"not consulted", "The list is not consulted.", true},
		{"never read", "The list is never read.", true},
		{"disregarded", "Entries are disregarded.", true},
		{"still enforce is not a claim", "Backends older than 0.2.23 still enforce these denies.", false},
		{"node name never used is true on every backend", "Display name of the node, cached on the rule for the console's benefit. Never used to decide access — `node_id` alone is authoritative — so it may safely be left out.", false},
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

// Example comments are read from both `#` and `//` lines, wrapped lines joined.
func TestPSLegacyWording_ExampleCommentBlocksReadHashAndSlash(t *testing.T) {
	p := t.TempDir() + "/x.tf"
	src := "# This list is\n# unused.\nresource \"x\" \"y\" {}\n// Entries are\n// disregarded.\n"
	if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	blocks := exampleCommentBlocks(t, p)
	if len(blocks) != 2 || blocks[0] != "This list is unused." || blocks[1] != "Entries are disregarded." {
		t.Fatalf("blocks = %q", blocks)
	}
	for _, b := range blocks {
		if len(unconditionedLegacyClaims(b)) == 0 {
			t.Errorf("claim in comment block %q not flagged", b)
		}
	}
}
