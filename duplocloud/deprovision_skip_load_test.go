package duplocloud

import (
	"encoding/json"
	"strings"
	"testing"
)

// DUPLOAI-5638 review: skipWhen conditions share RequiredIfCondition with
// invalidWhen, but deprovisionSkipped evaluates exactly one of equals / notEquals /
// isEmpty / isNotEmpty on a top-level attribute. Any other shape is misread and
// skips (or never skips) the deprovision step silently, so spec load rejects it.
func TestDeprovisionSkipWhen_LoadRejectsUnsupportedOperators(t *testing.T) {
	tests := []struct {
		name    string
		cond    string
		wantErr string // "" = must load
	}{
		{"equals loads", `{"attribute":"cloud","equals":"K8S_ONLY"}`, ""},
		{"notEquals loads", `{"attribute":"cloud","notEquals":"Aws"}`, ""},
		{"isEmpty loads", `{"attribute":"cloud","isEmpty":true}`, ""},
		{"isNotEmpty loads", `{"attribute":"cloud","isNotEmpty":true}`, ""},
		{"matches rejected", `{"attribute":"cloud","matches":"^K8S"}`, "matches"},
		{"notMatches rejected", `{"attribute":"cloud","notMatches":"^Aws"}`, "notMatches"},
		{"matches beside equals rejected", `{"attribute":"cloud","equals":"K8S_ONLY","matches":"^K8S"}`, "matches"},
		{"greaterThan rejected", `{"attribute":"size","greaterThan":1}`, "greaterThan"},
		{"lessThan rejected", `{"attribute":"size","lessThan":1}`, "lessThan"},
		{"lessThanAttribute rejected", `{"attribute":"size","lessThanAttribute":"max"}`, "lessThanAttribute"},
		// Shapes deprovisionSkipped also misreads: no operator reads as `equals ""`
		// (a null prior value then SKIPS deprovision), a second operator is dropped,
		// and an unknown or dotted attribute makes the rule never fire.
		{"no operator rejected", `{"attribute":"cloud"}`, "exactly one"},
		{"equals plus notEquals rejected", `{"attribute":"cloud","equals":"a","notEquals":"b"}`, "exactly one"},
		{"equals plus isEmpty rejected", `{"attribute":"cloud","equals":"a","isEmpty":true}`, "exactly one"},
		{"isEmpty plus isNotEmpty rejected", `{"attribute":"cloud","isEmpty":true,"isNotEmpty":true}`, "exactly one"},
		{"unknown attribute rejected", `{"attribute":"clowd","equals":"K8S_ONLY"}`, "unknown attribute"},
		{"dot-path attribute rejected", `{"attribute":"cloud.kind","equals":"K8S_ONLY"}`, "unknown attribute"},
		// A write-only attribute is never in state, so it always reads null:
		// notEquals / isEmpty would skip deprovision on every destroy.
		{"write-only attribute rejected", `{"attribute":"secret","isEmpty":true}`, "write-only"},
		// equals / notEquals compare a scalar rendering; on a collection that is a
		// %v dump (or "" for list(object)), so notEquals always holds.
		{"equals on list rejected", `{"attribute":"tags","equals":"a"}`, "scalar"},
		{"notEquals on map rejected", `{"attribute":"labels","notEquals":"a"}`, "scalar"},
		{"isNotEmpty on list loads", `{"attribute":"tags","isNotEmpty":true}`, ""},
		{"equals on int loads", `{"attribute":"size","equals":"3"}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var c RequiredIfCondition
			if err := json.Unmarshal([]byte(tt.cond), &c); err != nil {
				t.Fatalf("condition json: %v", err)
			}
			spec := ResourceSpec{
				Name: "cluster", IDPath: "id",
				Endpoint: EndpointSpec{
					UriBase:     "/clusters",
					Deprovision: &OperationSpec{SkipWhen: []RequiredIfCondition{c}},
				},
				Attributes: []AttributeSpec{
					{Name: "cloud", Type: "string", Optional: true, APIPath: "spec.cloud"},
					{Name: "size", Type: "int", Optional: true, APIPath: "spec.size"},
					{Name: "max", Type: "int", Optional: true, APIPath: "spec.max"},
					{Name: "secret", Type: "string", Optional: true, Sensitive: true, WriteOnly: true,
						VersionAttribute: "secret_version", CreatePath: "spec.secret", UpdatePath: "spec.secret"},
					{Name: "secret_version", Type: "int", Optional: true},
					{Name: "tags", Type: "list(string)", Optional: true, APIPath: "spec.tags"},
					{Name: "labels", Type: "map(string)", Optional: true, APIPath: "spec.labels"},
				},
				Waiter: &WaiterSpec{DeprovisionedState: "DeProvisioned"},
			}
			err := spec.validate()
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tt.wantErr != "" && err == nil:
				t.Fatalf("want a load error naming %q, got nil", tt.wantErr)
			case tt.wantErr != "":
				msg := err.Error()
				for _, frag := range []string{"skipWhen", `"` + c.Attribute + `"`, tt.wantErr} {
					if !strings.Contains(msg, frag) {
						t.Fatalf("error %q should mention %q", msg, frag)
					}
				}
			}
		})
	}
}

// The one shipped skipWhen (cluster_baseline: cloud=K8S_ONLY AND mode=Import) still loads.
func TestDeprovisionSkipWhen_ShippedSpecStillLoads(t *testing.T) {
	s := specByName(t, "cluster_baseline")
	if s.Endpoint.Deprovision == nil || len(s.Endpoint.Deprovision.SkipWhen) == 0 {
		t.Fatal("cluster_baseline lost its skipWhen")
	}
}
