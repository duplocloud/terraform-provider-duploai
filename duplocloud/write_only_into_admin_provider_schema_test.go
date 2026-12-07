package duplocloud

// DUPLOAI-3043 L2 integration: the REAL provider (New()) served over
// protocol v6 must expose the write-only credential maps on
// duploai_admin_provider exactly as Terraform core will see them. Every test
// is protocol-level (GetProviderSchema / ValidateResourceConfig); no terraform
// CLI and no HTTP traffic, so the package runtime budget is unaffected.

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const woiAPType = "duploai_admin_provider"

var woiAPNewAttrs = []string{
	"credential_values_wo", "credential_values_wo_version",
	"system_credential_values_wo", "system_credential_values_wo_version",
}

type woiAP struct {
	ctx    context.Context
	srv    tfprotov6.ProviderServer
	schema *tfprotov6.GetProviderSchemaResponse
}

func newWOIAP(t *testing.T) *woiAP {
	t.Helper()
	srv, err := providerserver.NewProtocol6WithError(New())()
	if err != nil {
		t.Fatalf("NewProtocol6WithError: %v", err)
	}
	ctx := context.Background()
	s, err := srv.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatalf("GetProviderSchema: %v", err)
	}
	return &woiAP{ctx: ctx, srv: srv, schema: s}
}

func (a *woiAP) res(t *testing.T) *tfprotov6.Schema {
	t.Helper()
	rs, ok := a.schema.ResourceSchemas[woiAPType]
	if !ok || rs == nil {
		t.Fatalf("%s missing from ResourceSchemas", woiAPType)
	}
	return rs
}

func woiAPAttr(attrs []*tfprotov6.SchemaAttribute, name string) *tfprotov6.SchemaAttribute {
	for _, at := range attrs {
		if at.Name == name {
			return at
		}
	}
	return nil
}

// woiAPNested returns the nested attribute list of a nested attribute.
func woiAPNested(t *testing.T, at *tfprotov6.SchemaAttribute, path string) []*tfprotov6.SchemaAttribute {
	t.Helper()
	if at == nil || at.NestedType == nil {
		t.Fatalf("%s: not a nested attribute: %+v", path, at)
	}
	return at.NestedType.Attributes
}

// woiAPNullObj builds an object of typ with every attribute null except set.
func woiAPNullObj(typ tftypes.Object, set map[string]tftypes.Value) tftypes.Value {
	vals := make(map[string]tftypes.Value, len(typ.AttributeTypes))
	for n, at := range typ.AttributeTypes {
		if v, ok := set[n]; ok {
			vals[n] = v
		} else {
			vals[n] = tftypes.NewValue(at, nil)
		}
	}
	return tftypes.NewValue(typ, vals)
}

// woiAPConfig builds a duploai_admin_provider config. Every key in set must be
// an attribute of the real resource schema; a missing one fails the test with
// a message naming it (the "missing behaviour" reason).
func (a *woiAP) config(t *testing.T, set map[string]tftypes.Value) *tfprotov6.DynamicValue {
	t.Helper()
	typ := a.res(t).ValueType().(tftypes.Object)
	for k := range set {
		if _, ok := typ.AttributeTypes[k]; !ok {
			t.Fatalf("%s schema has no attribute %q", woiAPType, k)
		}
	}
	dv, err := tfprotov6.NewDynamicValue(typ, woiAPNullObj(typ, set))
	if err != nil {
		t.Fatalf("NewDynamicValue: %v", err)
	}
	return &dv
}

// credentials = [{ name = cred, credential_fields = [{ key = key, value = val }] }]
func (a *woiAP) credentialsWithValue(t *testing.T, cred, key, val string) tftypes.Value {
	t.Helper()
	typ := a.res(t).ValueType().(tftypes.Object)
	lt, ok := typ.AttributeTypes["credentials"].(tftypes.List)
	if !ok {
		t.Fatalf("credentials is not a list: %T", typ.AttributeTypes["credentials"])
	}
	ct := lt.ElementType.(tftypes.Object)
	ft := ct.AttributeTypes["credential_fields"].(tftypes.List)
	fe := ft.ElementType.(tftypes.Object)
	field := woiAPNullObj(fe, map[string]tftypes.Value{
		"key":   tftypes.NewValue(tftypes.String, key),
		"value": tftypes.NewValue(tftypes.String, val),
	})
	cr := woiAPNullObj(ct, map[string]tftypes.Value{
		"name":              tftypes.NewValue(tftypes.String, cred),
		"credential_fields": tftypes.NewValue(ft, []tftypes.Value{field}),
	})
	return tftypes.NewValue(lt, []tftypes.Value{cr})
}

// credentialsWithSlot declares credentials = [{ name = cred, credential_fields
// = [{ key = key }] }] with value left null, the slot a write-only key fills.
func (a *woiAP) credentialsWithSlot(t *testing.T, cred, key string) tftypes.Value {
	t.Helper()
	lt := a.res(t).ValueType().(tftypes.Object).AttributeTypes["credentials"].(tftypes.List)
	ct := lt.ElementType.(tftypes.Object)
	ft := ct.AttributeTypes["credential_fields"].(tftypes.List)
	field := woiAPNullObj(ft.ElementType.(tftypes.Object), map[string]tftypes.Value{
		"key": tftypes.NewValue(tftypes.String, key),
	})
	cr := woiAPNullObj(ct, map[string]tftypes.Value{
		"name":              tftypes.NewValue(tftypes.String, cred),
		"credential_fields": tftypes.NewValue(ft, []tftypes.Value{field}),
	})
	return tftypes.NewValue(lt, []tftypes.Value{cr})
}

// systemCredentialWithSlot declares system_credential = { name = name,
// credential_fields = [{ key = key }] } with value left null.
func (a *woiAP) systemCredentialWithSlot(t *testing.T, name, key string) tftypes.Value {
	t.Helper()
	ot := a.res(t).ValueType().(tftypes.Object).AttributeTypes["system_credential"].(tftypes.Object)
	ft := ot.AttributeTypes["credential_fields"].(tftypes.List)
	field := woiAPNullObj(ft.ElementType.(tftypes.Object), map[string]tftypes.Value{
		"key": tftypes.NewValue(tftypes.String, key),
	})
	return woiAPNullObj(ot, map[string]tftypes.Value{
		"name":              tftypes.NewValue(tftypes.String, name),
		"credential_fields": tftypes.NewValue(ft, []tftypes.Value{field}),
	})
}

func woiAPMap(kv ...string) tftypes.Value {
	m := map[string]tftypes.Value{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = tftypes.NewValue(tftypes.String, kv[i+1])
	}
	return tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, m)
}

func (a *woiAP) validate(t *testing.T, cfg *tfprotov6.DynamicValue, woAllowed bool) []*tfprotov6.Diagnostic {
	t.Helper()
	req := &tfprotov6.ValidateResourceConfigRequest{TypeName: woiAPType, Config: cfg}
	if woAllowed {
		req.ClientCapabilities = &tfprotov6.ValidateResourceConfigClientCapabilities{WriteOnlyAttributesAllowed: true}
	}
	resp, err := a.srv.ValidateResourceConfig(a.ctx, req)
	if err != nil {
		t.Fatalf("ValidateResourceConfig: %v", err)
	}
	return resp.Diagnostics
}

// Row 1 (regression): the real provider's schema builds with zero
// diagnostics of any severity, and duploai_admin_provider is registered.
func TestWOIAP_L2_ProviderSchemaZeroDiagnostics(t *testing.T) {
	t.Parallel()
	a := newWOIAP(t)
	if len(a.schema.Diagnostics) != 0 {
		for _, d := range a.schema.Diagnostics {
			t.Errorf("GetProviderSchema diagnostic (%v): %s: %s", d.Severity, d.Summary, d.Detail)
		}
	}
	a.res(t)
}

// Row 2: credential_values_wo / system_credential_values_wo are WriteOnly,
// Sensitive, Optional map(string), never Computed/Required; both _version
// attributes are optional Number and NOT write-only.
func TestWOIAP_L2_ProtocolSchemaNewAttributes(t *testing.T) {
	t.Parallel()
	a := newWOIAP(t)
	attrs := a.res(t).Block.Attributes
	for _, n := range []string{"credential_values_wo", "system_credential_values_wo"} {
		at := woiAPAttr(attrs, n)
		if at == nil {
			t.Errorf("%s: attribute %q missing from protocol schema", woiAPType, n)
			continue
		}
		if !at.WriteOnly || !at.Sensitive || !at.Optional || at.Computed || at.Required {
			t.Errorf("%s flags: writeOnly=%v sensitive=%v optional=%v computed=%v required=%v; want true,true,true,false,false",
				n, at.WriteOnly, at.Sensitive, at.Optional, at.Computed, at.Required)
		}
		if !at.Type.Equal(tftypes.Map{ElementType: tftypes.String}) {
			t.Errorf("%s type = %s, want map(string)", n, at.Type)
		}
		if at.NestedType != nil {
			t.Errorf("%s must be a plain map attribute, got nested type", n)
		}
	}
	for _, n := range []string{"credential_values_wo_version", "system_credential_values_wo_version"} {
		at := woiAPAttr(attrs, n)
		if at == nil {
			t.Errorf("%s: attribute %q missing from protocol schema", woiAPType, n)
			continue
		}
		if at.WriteOnly || !at.Optional || at.Required || at.Sensitive {
			t.Errorf("%s flags: writeOnly=%v optional=%v required=%v sensitive=%v; want false,true,false,false",
				n, at.WriteOnly, at.Optional, at.Required, at.Sensitive)
		}
		if !at.Type.Equal(tftypes.Number) {
			t.Errorf("%s type = %s, want number", n, at.Type)
		}
	}
}

// Row 3 (regression): the released credential_fields.value under both
// credentials and system_credential keeps the v0.7.0 flags (spec: optional,
// sensitive, preserveOnEmptyResponse; not computed/required/write-only/deprecated).
func TestWOIAP_L2_CredentialFieldValueUnchangedFromV070(t *testing.T) {
	t.Parallel()
	a := newWOIAP(t)
	attrs := a.res(t).Block.Attributes
	for _, parent := range []string{"credentials", "system_credential"} {
		p := woiAPAttr(attrs, parent)
		if p == nil {
			t.Errorf("%s missing", parent)
			continue
		}
		cf := woiAPAttr(woiAPNested(t, p, parent), "credential_fields")
		if cf == nil {
			t.Errorf("%s.credential_fields missing", parent)
			continue
		}
		v := woiAPAttr(woiAPNested(t, cf, parent+".credential_fields"), "value")
		path := parent + ".credential_fields.value"
		if v == nil {
			t.Errorf("%s missing", path)
			continue
		}
		if !v.Optional || !v.Sensitive || v.Computed || v.Required || v.WriteOnly || v.Deprecated {
			t.Errorf("%s flags: optional=%v sensitive=%v computed=%v required=%v writeOnly=%v deprecated=%v; want v0.7.0 true,true,false,false,false,false",
				path, v.Optional, v.Sensitive, v.Computed, v.Required, v.WriteOnly, v.Deprecated)
		}
		if !v.Type.Equal(tftypes.String) {
			t.Errorf("%s type = %s, want string", path, v.Type)
		}
	}
}

// Row 4: the data source (and the ephemeral twin, if one is registered) never
// carries the write-only maps or their version attributes. Precondition: the
// resource does carry them, so the check is not vacuous.
func TestWOIAP_L2_DataSourceAndEphemeralOmitNewAttributes(t *testing.T) {
	t.Parallel()
	a := newWOIAP(t)
	for _, n := range woiAPNewAttrs {
		if woiAPAttr(a.res(t).Block.Attributes, n) == nil {
			t.Errorf("precondition: resource %s lacks %q, so the data-source omission check is vacuous", woiAPType, n)
		}
	}
	ds, ok := a.schema.DataSourceSchemas[woiAPType]
	if !ok || ds == nil {
		t.Fatalf("data source %s not registered (admin_provider.json has dataSource:true)", woiAPType)
	}
	for _, n := range woiAPNewAttrs {
		if woiAPAttr(ds.Block.Attributes, n) != nil {
			t.Errorf("data source %s exposes %q", woiAPType, n)
		}
	}
	if es, ok := a.schema.EphemeralResourceSchemas[woiAPType]; ok && es != nil {
		for _, n := range woiAPNewAttrs {
			if woiAPAttr(es.Block.Attributes, n) != nil {
				t.Errorf("ephemeral %s exposes %q", woiAPType, n)
			}
		}
	}
}

// Row 5: Terraform >= 1.11 (WriteOnlyAttributesAllowed) with both maps and
// both versions set validates cleanly.
func TestWOIAP_L2_ValidateWithWriteOnlyCapability(t *testing.T) {
	t.Parallel()
	a := newWOIAP(t)
	cfg := a.config(t, map[string]tftypes.Value{
		"name":                                tftypes.NewValue(tftypes.String, "prov-3043"),
		"credentials":                         a.credentialsWithSlot(t, "aws-main", "secretAccessKey"),
		"credential_values_wo":                woiAPMap("aws-main/secretAccessKey", "PLACEHOLDER-sk"),
		"credential_values_wo_version":        tftypes.NewValue(tftypes.Number, 7),
		"system_credential":                   a.systemCredentialWithSlot(t, "sys", "apiKey"),
		"system_credential_values_wo":         woiAPMap("apiKey", "PLACEHOLDER-api"),
		"system_credential_values_wo_version": tftypes.NewValue(tftypes.Number, 3),
	})
	if e := qaAdvErr(a.validate(t, cfg, true)); e != "" {
		t.Fatalf("ValidateResourceConfig (WriteOnlyAttributesAllowed) errored: %s", e)
	}
}

// Row 6: Terraform < 1.11 (no WriteOnlyAttributesAllowed, e.g. 1.8.0) must
// reject a non-null write-only map with the framework's write-only error,
// while a config that leaves the maps null and uses credential_fields.value
// stays valid (released TF < 1.11 configs keep working).
func TestWOIAP_L2_ValidateWithoutWriteOnlyCapability(t *testing.T) {
	t.Parallel()
	a := newWOIAP(t)
	base := a.config(t, map[string]tftypes.Value{
		"name":        tftypes.NewValue(tftypes.String, "prov-3043"),
		"credentials": a.credentialsWithValue(t, "aws-main", "secretAccessKey", "PLACEHOLDER-sk"),
	})
	if e := qaAdvErr(a.validate(t, base, false)); e != "" {
		t.Errorf("released-style config (maps null, credential_fields.value) rejected on TF < 1.11: %s", e)
	}
	for _, n := range []string{"credential_values_wo", "system_credential_values_wo"} {
		key := "apiKey"
		if n == "credential_values_wo" {
			key = "aws-main/secretAccessKey"
		}
		cfg := a.config(t, map[string]tftypes.Value{
			"name": tftypes.NewValue(tftypes.String, "prov-3043"),
			n:      woiAPMap(key, "PLACEHOLDER-sk"),
		})
		e := qaAdvErr(a.validate(t, cfg, false))
		if e == "" {
			t.Errorf("%s set without WriteOnlyAttributesAllowed: want an error, got none", n)
		} else if !strings.Contains(strings.ToLower(e), "write-only") && !strings.Contains(strings.ToLower(e), "writeonly") {
			t.Errorf("%s set without WriteOnlyAttributesAllowed: error is not the write-only guard: %s", n, e)
		}
	}
}
