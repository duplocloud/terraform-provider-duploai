package duplocloud

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// DUPLOAI-5638: the matches / notMatches condition operators of invalidWhen.
// Conditions are built from JSON the way a spec file declares them, so this file
// compiles before the operators exist and fails on behaviour instead.

func mnCond(t *testing.T, raw string) RequiredIfCondition {
	t.Helper()
	var c RequiredIfCondition
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatalf("condition json: %v", err)
	}
	return c
}

func mnSpec(conds ...RequiredIfCondition) ResourceSpec {
	return ResourceSpec{
		Name:     "thing",
		IDPath:   "id",
		Endpoint: EndpointSpec{UriBase: "/things"},
		Attributes: []AttributeSpec{
			{Name: "node", Type: "string", Optional: true, APIPath: "spec.node"},
			{Name: "dflt", Type: "string", Optional: true, Computed: true, Default: iwDefault(`"zzz"`), APIPath: "spec.dflt"},
			{Name: "count", Type: "int", Optional: true, APIPath: "spec.count"},
			{Name: "flag", Type: "bool", Optional: true, APIPath: "spec.flag"},
		},
		InvalidWhen: []InvalidWhenRule{{When: conds, Message: "rule fired", Attribute: "node"}},
	}
}

var mnObj = tftypes.Object{AttributeTypes: map[string]tftypes.Type{
	"node": tftypes.String, "dflt": tftypes.String, "count": tftypes.Number, "flag": tftypes.Bool,
}}

func mnCfg(node any, dflt any) tftypes.Value {
	return tftypes.NewValue(mnObj, map[string]tftypes.Value{
		"node":  tftypes.NewValue(tftypes.String, node),
		"dflt":  tftypes.NewValue(tftypes.String, dflt),
		"count": tftypes.NewValue(tftypes.Number, nil),
		"flag":  tftypes.NewValue(tftypes.Bool, nil),
	})
}

func mnRun(t *testing.T, spec ResourceSpec, raw tftypes.Value) []string {
	t.Helper()
	if err := spec.validateInvalidWhen(); err != nil {
		t.Fatalf("spec must load: %v", err)
	}
	r := &dynamicResource{spec: spec}
	sr := &resource.SchemaResponse{}
	r.Schema(context.Background(), resource.SchemaRequest{}, sr)
	resp := &resource.ValidateConfigResponse{}
	invalidWhenValidator{spec: spec}.ValidateResource(context.Background(),
		resource.ValidateConfigRequest{Config: tfsdk.Config{Raw: raw, Schema: sr.Schema}}, resp)
	var out []string
	for _, d := range resp.Diagnostics.Errors() {
		out = append(out, d.Detail())
	}
	return out
}

func TestInvalidWhenMatches_Semantics(t *testing.T) {
	const gd = `^cache\\.r[0-9]+gd\\.`
	notM := `{"attribute":"node","notMatches":"` + gd + `"}`
	m := `{"attribute":"node","matches":"` + gd + `"}`
	unk := tftypes.UnknownValue
	tests := []struct {
		name string
		cond string
		cfg  tftypes.Value
		fire bool
	}{
		{"notMatches fires on non-matching", notM, mnCfg("cache.t3.micro", nil), true},
		{"notMatches silent on matching", notM, mnCfg("cache.r7gd.xlarge", nil), false},
		{"notMatches silent on future generation", notM, mnCfg("cache.r9gd.xlarge", nil), false},
		{"notMatches silent on null", notM, mnCfg(nil, nil), false},
		{"notMatches silent on empty", notM, mnCfg("", nil), false},
		{"notMatches silent on unknown", notM, mnCfg(unk, nil), false},
		{"notMatches fires on whitespace-only", notM, mnCfg("   ", nil), true},
		{"matches fires on matching", m, mnCfg("cache.r8gd.large", nil), true},
		{"matches silent on non-matching", m, mnCfg("cache.m5.large", nil), false},
		{"matches silent on null", m, mnCfg(nil, nil), false},
		{"matches silent on empty", m, mnCfg("", nil), false},
		{"matches silent on unknown", m, mnCfg(unk, nil), false},
		{"anchored: xr6gd is not r6gd", m, mnCfg("cache.xr6gd.large", nil), false},
		{"case-sensitive", m, mnCfg("CACHE.R6GD.large", nil), false},
		{"partial match without anchor", `{"attribute":"node","matches":"gd"}`, mnCfg("cache.r6gd.large", nil), true},
		{"default is not applied to matches", `{"attribute":"dflt","matches":"^zzz$"}`, mnCfg("x", nil), false},
		{"default is not applied to notMatches", `{"attribute":"dflt","notMatches":"^abc$"}`, mnCfg("x", nil), false},
		{"configured value is judged", `{"attribute":"dflt","notMatches":"^abc$"}`, mnCfg("x", "zzz"), true},
		{"large input without hang", notM, mnCfg(strings.Repeat("a", 10000), nil), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mnRun(t, mnSpec(mnCond(t, tt.cond)), tt.cfg)
			if tt.fire && len(got) == 0 {
				t.Errorf("rule should fire")
			}
			if !tt.fire && len(got) != 0 {
				t.Errorf("rule should not fire, got %v", got)
			}
		})
	}
}

func TestInvalidWhenMatches_AndedWithOtherConditions(t *testing.T) {
	spec := mnSpec(
		mnCond(t, `{"attribute":"dflt","equals":"zzz"}`),
		mnCond(t, `{"attribute":"node","notMatches":"^cache\\.r"}`),
	)
	if got := mnRun(t, spec, mnCfg("cache.t3.micro", nil)); len(got) == 0 {
		t.Errorf("both conditions hold, must fire")
	}
	if got := mnRun(t, spec, mnCfg("cache.r6g.large", nil)); len(got) != 0 {
		t.Errorf("notMatches fails, must not fire: %v", got)
	}
}

func TestInvalidWhenMatches_LoadValidation(t *testing.T) {
	tests := []struct {
		name    string
		cond    string
		wantErr string // "" = must load
		notErr  string
	}{
		{"valid matches", `{"attribute":"node","matches":"^a"}`, "", ""},
		{"valid notMatches", `{"attribute":"node","notMatches":"^a"}`, "", ""},
		{"bad regex in matches", `{"attribute":"node","matches":"(["}`, "([", "exactly one operator"},
		{"bad regex in notMatches", `{"attribute":"node","notMatches":"(["}`, "([", "exactly one operator"},
		{"matches on int", `{"attribute":"count","matches":"^1"}`, "matches", "exactly one operator"},
		{"notMatches on bool", `{"attribute":"flag","notMatches":"^t"}`, "matches", "exactly one operator"},
		{"matches plus equals", `{"attribute":"node","matches":"^a","equals":"x"}`, "exactly one operator", ""},
		{"notMatches plus isNotEmpty", `{"attribute":"node","notMatches":"^a","isNotEmpty":true}`, "exactly one operator", ""},
		{"matches plus notMatches", `{"attribute":"node","matches":"^a","notMatches":"^b"}`, "exactly one operator", ""},
		{"no operator", `{"attribute":"node"}`, "exactly one operator", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := mnSpec(mnCond(t, tt.cond))
			err := spec.validateInvalidWhen()
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tt.wantErr != "" && err == nil:
				t.Fatalf("want error mentioning %q, got nil", tt.wantErr)
			case tt.wantErr != "" && !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tt.wantErr)):
				t.Fatalf("error %q should mention %q", err, tt.wantErr)
			case tt.notErr != "" && err != nil && strings.Contains(err.Error(), tt.notErr):
				t.Fatalf("error %q must not be the generic %q", err, tt.notErr)
			}
		})
	}
}
