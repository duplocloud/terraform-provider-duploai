package duplocloud

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// DUPLOAI-3043: a writeOnlyInto map attribute has no create path, so
// keepShadowedNull must not treat every path-less attribute (here a URL
// parameter) as shadowed by it and null its refreshed value.
func TestWriteOnlyInto_KeepShadowedNullIgnoresIntoAttr(t *testing.T) {
	r := &dynamicResource{spec: ResourceSpec{Attributes: []AttributeSpec{
		{Name: "workspace_id", Type: "string", Optional: true},
		{Name: "secrets_wo", Type: "map(string)", Optional: true, WriteOnly: true, VersionAttribute: "secrets_wo_version",
			WriteOnlyInto: &WriteOnlyIntoSpec{Path: "credentials", MatchBy: "name", Fields: "dataEx", FieldKey: "key", Leaf: "value", SensitiveFlag: "isSensitive"}},
		{Name: "secrets_wo_version", Type: "int", Optional: true},
	}}}
	typ := tftypes.Object{AttributeTypes: map[string]tftypes.Type{
		"workspace_id": tftypes.String, "secrets_wo": tftypes.Map{ElementType: tftypes.String}, "secrets_wo_version": tftypes.Number,
	}}
	obj := func(ws any) tftypes.Value {
		return tftypes.NewValue(typ, map[string]tftypes.Value{
			"workspace_id":       tftypes.NewValue(tftypes.String, ws),
			"secrets_wo":         tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, nil),
			"secrets_wo_version": tftypes.NewValue(tftypes.Number, 1),
		})
	}
	got := r.keepShadowedNull(obj(nil), obj("ws1"))
	if !attrOf(got, "workspace_id").Equal(tftypes.NewValue(tftypes.String, "ws1")) {
		t.Fatalf("path-less attribute must keep its refreshed value, got %v", attrOf(got, "workspace_id"))
	}
}
