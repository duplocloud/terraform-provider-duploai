package duplocloud

import (
	"strings"
	"testing"
)

// DUPLOAI-3039 review: backends older than 0.2.23 still decide access from the
// legacy allowed_workspaces lists, so any description that says a list is
// unused/ineffective must condition that claim on backend release 0.2.23.
func TestPSLegacyWording_NoEffectClaimsConditionedOnBackendRelease(t *testing.T) {
	spec := customerManagedSpecs(t)["admin_permission_set"]
	if spec == nil {
		t.Fatal("no admin_permission_set spec")
	}
	claims := []string{"no effect", "block nothing", "no longer uses"}
	var walk func(prefix string, attrs []AttributeSpec)
	walk = func(prefix string, attrs []AttributeSpec) {
		for i := range attrs {
			a := &attrs[i]
			path := prefix + a.Name
			for _, c := range claims {
				if strings.Contains(a.Description, c) && !strings.Contains(a.Description, "0.2.23") {
					t.Errorf("%s description claims %q without the 0.2.23 condition: %q", path, c, a.Description)
					break
				}
			}
			walk(path+".", a.Attributes)
		}
	}
	walk("", spec.Attributes)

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
		for _, want := range []string{"0.2.23", "older than 0.2.23"} {
			if !strings.Contains(found.Description, want) {
				t.Errorf("allowed_workspaces.%s description lacks %q: %q", n, want, found.Description)
			}
		}
	}
}
