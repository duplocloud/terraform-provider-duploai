package duplocloud

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// DUPLOAI-3043: a writeOnlyInto map attribute has no create path, so
// keepShadowedNull must not treat every path-less attribute (here a URL
// parameter) as shadowed by it and null its refreshed value. The attribute is
// decoded from JSON (writeOnlyInto: "credentials") so the test compiles
// whatever Go type the field has.
func TestWriteOnlyInto_KeepShadowedNullIgnoresIntoAttr(t *testing.T) {
	var attrs []AttributeSpec
	raw := `[
		{"name": "workspace_id", "type": "string", "optional": true},
		{"name": "secrets_wo", "type": "map(string)", "optional": true, "writeOnly": true,
		 "versionAttribute": "secrets_wo_version", "writeOnlyInto": "credentials"},
		{"name": "secrets_wo_version", "type": "int", "optional": true}
	]`
	if err := json.Unmarshal([]byte(raw), &attrs); err != nil {
		if strings.Contains(err.Error(), "writeOnlyInto") {
			t.Fatalf("string writeOnlyInto is not decodable into AttributeSpec (string form missing): %v", err)
		}
		t.Fatalf("fixture must decode: %v", err)
	}
	r := &dynamicResource{spec: ResourceSpec{Attributes: attrs}}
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
