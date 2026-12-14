package duplocloud

// Schema building for write-only map(string) attributes: the resource,
// data-source and ephemeral schemas, and persisted-state upgrades.

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/duplocloud/terraform-provider-duploai/duplosdk"
)

// woiSchemaSpec is the admin_provider-shaped spec carrying both write-only maps.
func woiSchemaSpec(t *testing.T) ResourceSpec {
	t.Helper()
	spec := woiSpec(t, nil,
		woiMapAttr("credential_values_wo", "credential_values_wo_version", "credentials"),
		woiVersionAttr("credential_values_wo_version"),
		woiMapAttr("system_credential_values_wo", "system_credential_values_wo_version", "system_credential"),
		woiVersionAttr("system_credential_values_wo_version"),
	)
	if err := spec.validate(); err != nil {
		t.Fatalf("fixture must pass validation: %v", err)
	}
	return spec
}

func woiResourceSchema(t *testing.T, spec ResourceSpec) schema.Schema {
	t.Helper()
	resp := &resource.SchemaResponse{}
	newDynamicResourceFactory(spec, duplosdk.Endpoint{})().Schema(context.Background(), resource.SchemaRequest{}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("resource Schema diagnostics: %v", resp.Diagnostics)
	}
	return resp.Schema
}

// map(string) with WriteOnly builds schema.MapAttribute{WriteOnly,
// Sensitive, Optional, ElementType String}, not Computed, no UseStateForUnknown;
// the whole resource schema passes the framework's ValidateImplementation.
func TestWriteOnlyInto_Schema_MapBuildsWriteOnlyMapAttribute(t *testing.T) {
	t.Parallel()
	sch := woiResourceSchema(t, woiSchemaSpec(t))

	for _, name := range []string{"credential_values_wo", "system_credential_values_wo"} {
		got, ok := sch.Attributes[name].(schema.MapAttribute)
		if !ok {
			t.Fatalf("%s: want schema.MapAttribute, got %T", name, sch.Attributes[name])
		}
		if !got.WriteOnly || !got.IsWriteOnly() {
			t.Errorf("%s: WriteOnly not set on the built MapAttribute (value would be stored in plan/state): %+v", name, got)
		}
		if !got.Sensitive {
			t.Errorf("%s: want Sensitive", name)
		}
		if !got.Optional || got.Required {
			t.Errorf("%s: want Optional (not Required), got Optional=%v Required=%v", name, got.Optional, got.Required)
		}
		if got.Computed {
			t.Errorf("%s: write-only map must not be Computed", name)
		}
		if got.ElementType != types.StringType {
			t.Errorf("%s: ElementType = %v, want types.StringType", name, got.ElementType)
		}
		if len(got.PlanModifiers) != 0 {
			t.Errorf("%s: want no plan modifiers (no UseStateForUnknown on a write-only value), got %d", name, len(got.PlanModifiers))
		}
		if got.Default != nil {
			t.Errorf("%s: want no default", name)
		}
	}
	for _, name := range []string{"credential_values_wo_version", "system_credential_values_wo_version"} {
		v, ok := sch.Attributes[name].(schema.Int64Attribute)
		if !ok {
			t.Fatalf("%s: want schema.Int64Attribute, got %T", name, sch.Attributes[name])
		}
		if !v.Optional || v.Computed || v.WriteOnly {
			t.Errorf("%s: want plain Optional int (stored in state), got %+v", name, v)
		}
	}
	if diags := sch.ValidateImplementation(context.Background()); diags.HasError() {
		t.Errorf("resource schema with write-only maps must pass ValidateImplementation: %v", diags)
	}
}

// A map(string) without WriteOnly builds exactly as
// today: tags-style optional+computed keeps UseStateForUnknown and is not
// write-only; every non-writeOnly map in the shipped specs stays non-write-only.
func TestWriteOnlyInto_Schema_PlainMapUnchanged(t *testing.T) {
	t.Parallel()
	tags := AttributeSpec{Name: "tags", Type: "map(string)", Optional: true, Computed: true, APIPath: "tags", Description: "Tags."}
	got, ok := attrSchema(tags).(schema.MapAttribute)
	if !ok {
		t.Fatalf("want schema.MapAttribute, got %T", attrSchema(tags))
	}
	if got.WriteOnly || got.Sensitive || got.Required || !got.Optional || !got.Computed {
		t.Errorf("tags map flags changed: %+v", got)
	}
	if got.ElementType != types.StringType || got.Description != "Tags." {
		t.Errorf("tags map element/description changed: %+v", got)
	}
	if len(got.PlanModifiers) != 1 {
		t.Fatalf("tags map: want exactly the UseStateForUnknown modifier, got %d", len(got.PlanModifiers))
	}
	assertUseStateForUnknownMap(t, got.PlanModifiers[0])

	plain := AttributeSpec{Name: "labels", Type: "map(string)", Optional: true, Sensitive: true, APIPath: "labels"}
	p := attrSchema(plain).(schema.MapAttribute)
	if p.WriteOnly || p.Computed || !p.Sensitive || !p.Optional || len(p.PlanModifiers) != 0 {
		t.Errorf("optional sensitive map changed: %+v", p)
	}

	specs, err := loadResourceSpecs()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range specs {
		walkSpecAttrs(s.Attributes, func(a AttributeSpec) {
			if a.WriteOnly || !strings.HasPrefix(a.Type, "map(") || strings.Contains(a.Type, "object") {
				return
			}
			if m, ok := attrSchema(a).(schema.MapAttribute); ok && m.WriteOnly {
				t.Errorf("%s.%s: non-writeOnly map built as WriteOnly", s.Name, a.Name)
			}
		})
	}
}

func assertUseStateForUnknownMap(t *testing.T, m planmodifier.Map) {
	t.Helper()
	ctx := context.Background()
	want := mapplanmodifier.UseStateForUnknown()
	if m.Description(ctx) != want.Description(ctx) || reflect.TypeOf(m) != reflect.TypeOf(want) {
		t.Errorf("tags map modifier is not UseStateForUnknown: %T %q", m, m.Description(ctx))
	}
}

func walkSpecAttrs(attrs []AttributeSpec, fn func(AttributeSpec)) {
	for _, a := range attrs {
		fn(a)
		walkSpecAttrs(a.Attributes, fn)
	}
}

// list(string)/set(string) builders are unchanged:
// same flags, element type and modifiers, never WriteOnly.
func TestWriteOnlyInto_Schema_ListAndSetUnchanged(t *testing.T) {
	t.Parallel()
	l := attrSchema(AttributeSpec{Name: "ids", Type: "list(string)", Optional: true, Computed: true, APIPath: "ids", MinItems: 1}).(schema.ListAttribute)
	if l.WriteOnly || !l.Optional || !l.Computed || l.ElementType != types.StringType {
		t.Errorf("list(string) flags changed: %+v", l)
	}
	if len(l.PlanModifiers) != 1 || len(l.Validators) != 1 {
		t.Errorf("list(string): want 1 modifier (UseStateForUnknown) + 1 validator (minItems), got %d/%d", len(l.PlanModifiers), len(l.Validators))
	}
	s := attrSchema(AttributeSpec{Name: "roles", Type: "set(string)", Required: true, Sensitive: true, APIPath: "roles", OneOf: []string{"A", "B"}}).(schema.SetAttribute)
	if s.IsWriteOnly() || !s.Required || s.Computed || !s.Sensitive || s.ElementType != types.StringType {
		t.Errorf("set(string) flags changed: %+v", s)
	}
	if len(s.PlanModifiers) != 0 || len(s.Validators) != 1 {
		t.Errorf("set(string): want 0 modifiers + 1 element validator, got %d/%d", len(s.PlanModifiers), len(s.Validators))
	}

	specs, err := loadResourceSpecs()
	if err != nil {
		t.Fatal(err)
	}
	for _, sp := range specs {
		walkSpecAttrs(sp.Attributes, func(a AttributeSpec) {
			if strings.Contains(a.Type, "object") {
				return
			}
			switch b := attrSchema(a).(type) {
			case schema.ListAttribute:
				if b.WriteOnly {
					t.Errorf("%s.%s: list built as WriteOnly", sp.Name, a.Name)
				}
			case schema.SetAttribute:
				if b.IsWriteOnly() {
					t.Errorf("%s.%s: set built as WriteOnly", sp.Name, a.Name)
				}
			}
		})
	}
}

// The data-source schema built from a spec with a writeOnly map
// omits the map and its version attribute (neither is ever returned), keeps
// the target, and passes the framework's ValidateImplementation.
func TestWriteOnlyInto_Schema_DataSourceOmitsMapAndVersion(t *testing.T) {
	t.Parallel()
	spec := woiSchemaSpec(t)
	resp := &datasource.SchemaResponse{}
	newDynamicDataSourceFactory(spec, duplosdk.Endpoint{})().Schema(context.Background(), datasource.SchemaRequest{}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("data source Schema diagnostics: %v", resp.Diagnostics)
	}
	for _, name := range []string{"credential_values_wo", "credential_values_wo_version", "system_credential_values_wo", "system_credential_values_wo_version"} {
		if _, ok := resp.Schema.Attributes[name]; ok {
			t.Errorf("data source must not expose %s", name)
		}
	}
	for _, name := range []string{"credentials", "system_credential"} {
		if _, ok := resp.Schema.Attributes[name]; !ok {
			t.Errorf("data source lost target %s", name)
		}
	}
	if diags := resp.Schema.ValidateImplementation(context.Background()); diags.HasError() {
		t.Errorf("data source schema must pass ValidateImplementation: %v", diags)
	}
}

// A WriteOnly map inside a Computed
// SingleNestedAttribute fails ValidateImplementation. Proves why the spec
// rule keeps the write-only map top-level.
func TestWriteOnlyInto_Schema_FrameworkRejectsMapUnderComputedNested(t *testing.T) {
	t.Parallel()
	sch := schema.Schema{Attributes: map[string]schema.Attribute{
		"system_credential": schema.SingleNestedAttribute{
			Optional: true, Computed: true,
			Attributes: map[string]schema.Attribute{
				"name":      schema.StringAttribute{Optional: true},
				"values_wo": schema.MapAttribute{ElementType: types.StringType, Optional: true, Sensitive: true, WriteOnly: true},
			},
		},
	}}
	diags := sch.ValidateImplementation(context.Background())
	if !diags.HasError() {
		t.Fatal("want ValidateImplementation error for a WriteOnly map under a Computed nested attribute")
	}
	found := false
	for _, d := range diags.Errors() {
		if strings.Contains(strings.ToLower(d.Summary()+d.Detail()), "write") {
			found = true
		}
	}
	if !found {
		t.Errorf("error does not name the write-only rule: %v", diags)
	}
}

// A top-level WriteOnly map passes
// ValidateImplementation.
func TestWriteOnlyInto_Schema_FrameworkAcceptsTopLevelMap(t *testing.T) {
	t.Parallel()
	sch := schema.Schema{Attributes: map[string]schema.Attribute{
		"credential_values_wo":         schema.MapAttribute{ElementType: types.StringType, Optional: true, Sensitive: true, WriteOnly: true},
		"credential_values_wo_version": schema.Int64Attribute{Optional: true},
	}}
	if diags := sch.ValidateImplementation(context.Background()); diags.HasError() {
		t.Errorf("top-level WriteOnly map must pass ValidateImplementation: %v", diags)
	}
}

// The served protocol schema (what Terraform core sees) marks
// both maps WriteOnly+Sensitive Map(String) optional, the versions plain
// optional numbers, and the data source + ephemeral twin carry none of the
// four attributes. A spec with ephemeral:true exercises toEphemeralAttr.
func TestWriteOnlyInto_Schema_ProtocolSchemaAndTwins(t *testing.T) {
	t.Parallel()
	a := newWOIServer(t, map[string]any{"dataSource": true, "ephemeral": true})
	rs := a.schema.ResourceSchemas[woiFixtureType]
	if rs == nil {
		t.Fatalf("resource %s not served", woiFixtureType)
	}
	got := map[string]*tfprotov6.SchemaAttribute{}
	for _, at := range rs.Block.Attributes {
		got[at.Name] = at
	}
	for _, n := range []string{"credential_values_wo", "system_credential_values_wo"} {
		at := got[n]
		if at == nil {
			t.Fatalf("%s missing from protocol schema", n)
		}
		if !at.WriteOnly || !at.Sensitive || !at.Optional || at.Computed || at.Required {
			t.Errorf("%s protocol flags: writeOnly=%v sensitive=%v optional=%v computed=%v required=%v", n, at.WriteOnly, at.Sensitive, at.Optional, at.Computed, at.Required)
		}
		if !at.Type.Equal(tftypes.Map{ElementType: tftypes.String}) {
			t.Errorf("%s protocol type %v, want map(string)", n, at.Type)
		}
	}
	for _, n := range []string{"credential_values_wo_version", "system_credential_values_wo_version"} {
		at := got[n]
		if at == nil || at.WriteOnly || !at.Optional || at.Computed || !at.Type.Equal(tftypes.Number) {
			t.Errorf("%s protocol attribute wrong: %+v", n, at)
		}
	}
	for kind, s := range map[string]*tfprotov6.Schema{
		"data source": a.schema.DataSourceSchemas[woiFixtureType],
		"ephemeral":   a.schema.EphemeralResourceSchemas[woiFixtureType],
	} {
		if s == nil {
			t.Errorf("%s twin not served", kind)
			continue
		}
		for _, at := range s.Block.Attributes {
			if strings.Contains(at.Name, "_values_wo") {
				t.Errorf("%s twin exposes %s", kind, at.Name)
			}
			if at.WriteOnly {
				t.Errorf("%s twin has a write-only attribute %s", kind, at.Name)
			}
		}
	}
}

// The real provider's schema builds with zero
// diagnostics of any severity, and duploai_admin_provider is registered.
func TestWriteOnlyInto_Schema_ProviderHasNoDiagnostics(t *testing.T) {
	t.Parallel()
	a := newWOIFullProvider(t)
	if len(a.schema.Diagnostics) != 0 {
		for _, d := range a.schema.Diagnostics {
			t.Errorf("GetProviderSchema diagnostic (%v): %s: %s", d.Severity, d.Summary, d.Detail)
		}
	}
	a.res(t)
}

// credential_values_wo / system_credential_values_wo are WriteOnly,
// Sensitive, Optional map(string), never Computed/Required; both _version
// attributes are optional Number and NOT write-only.
func TestWriteOnlyInto_Schema_AdminProviderNewAttributes(t *testing.T) {
	t.Parallel()
	a := newWOIFullProvider(t)
	attrs := a.res(t).Block.Attributes
	for _, n := range []string{"credential_values_wo", "system_credential_values_wo"} {
		at := woiSchemaAttr(attrs, n)
		if at == nil {
			t.Errorf("%s: attribute %q missing from protocol schema", woiAdminProviderType, n)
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
		at := woiSchemaAttr(attrs, n)
		if at == nil {
			t.Errorf("%s: attribute %q missing from protocol schema", woiAdminProviderType, n)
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

// The released credential_fields.value under both
// credentials and system_credential keeps the v0.7.0 flags (spec: optional,
// sensitive, preserveOnEmptyResponse; not computed/required/write-only/deprecated).
func TestWriteOnlyInto_Schema_AdminProviderValueUnchangedFromV070(t *testing.T) {
	t.Parallel()
	a := newWOIFullProvider(t)
	attrs := a.res(t).Block.Attributes
	for _, parent := range []string{"credentials", "system_credential"} {
		p := woiSchemaAttr(attrs, parent)
		if p == nil {
			t.Errorf("%s missing", parent)
			continue
		}
		cf := woiSchemaAttr(woiNestedAttrs(t, p, parent), "credential_fields")
		if cf == nil {
			t.Errorf("%s.credential_fields missing", parent)
			continue
		}
		v := woiSchemaAttr(woiNestedAttrs(t, cf, parent+".credential_fields"), "value")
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

// The data source (and the ephemeral twin, if one is registered) never
// carries the write-only maps or their version attributes. Precondition: the
// resource does carry them, so the check is not vacuous.
func TestWriteOnlyInto_Schema_AdminProviderTwinsOmitNewAttributes(t *testing.T) {
	t.Parallel()
	a := newWOIFullProvider(t)
	for _, n := range woiNewAttrs {
		if woiSchemaAttr(a.res(t).Block.Attributes, n) == nil {
			t.Errorf("precondition: resource %s lacks %q, so the data-source omission check is vacuous", woiAdminProviderType, n)
		}
	}
	ds, ok := a.schema.DataSourceSchemas[woiAdminProviderType]
	if !ok || ds == nil {
		t.Fatalf("data source %s not registered (admin_provider.json has dataSource:true)", woiAdminProviderType)
	}
	for _, n := range woiNewAttrs {
		if woiSchemaAttr(ds.Block.Attributes, n) != nil {
			t.Errorf("data source %s exposes %q", woiAdminProviderType, n)
		}
	}
	if es, ok := a.schema.EphemeralResourceSchemas[woiAdminProviderType]; ok && es != nil {
		for _, n := range woiNewAttrs {
			if woiSchemaAttr(es.Block.Attributes, n) != nil {
				t.Errorf("ephemeral %s exposes %q", woiAdminProviderType, n)
			}
		}
	}
}

// Persisted state written by v0.7.0 (no credential_values_wo*,
// no system_credential_values_wo* keys) upgrades cleanly with the four new
// attributes null, and a refresh keeps them null.
func TestWriteOnlyInto_State_ReleasedStateUpgrades(t *testing.T) {
	t.Parallel()
	a := newWOIServer(t, nil)
	old := map[string]any{"id": "prov-1", "name": "p1", "credentials": []any{
		map[string]any{"name": "prod-eu", "credential_fields": []any{
			map[string]any{"key": "secret_key", "value": "legacy-plain", "type": nil, "is_sensitive": true},
		}},
	}, "system_credential": nil}
	// Fill every other released attribute with null so only the four new
	// attributes are missing from the JSON.
	for n := range a.typ().AttributeTypes {
		if _, ok := old[n]; !ok && !strings.Contains(n, "_values_wo") {
			old[n] = nil
		}
	}
	raw, _ := json.Marshal(old)
	ur, err := a.srv.UpgradeResourceState(a.ctx, &tfprotov6.UpgradeResourceStateRequest{
		TypeName: woiFixtureType, Version: 0, RawState: &tfprotov6.RawState{JSON: raw},
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(ur.Diagnostics); e != "" {
		t.Fatalf("upgrade of released state without the new attributes: %s", e)
	}
	st := woiPlanned(t, a, ur.UpgradedState)
	for _, n := range []string{"credential_values_wo", "credential_values_wo_version", "system_credential_values_wo", "system_credential_values_wo_version"} {
		if !st[n].IsNull() {
			t.Errorf("upgraded %s = %v, want null", n, st[n])
		}
	}
	if !st["name"].Equal(tftypes.NewValue(tftypes.String, "p1")) {
		t.Errorf("upgrade lost name: %v", st["name"])
	}
}

// State persisted by v0.7.0 for the real admin_provider (every
// released attribute, a plaintext credential value, none of the four new keys)
// upgrades with the new attributes null and the plaintext value kept.
func TestWriteOnlyInto_State_AdminProviderV070StateUpgrades(t *testing.T) {
	t.Parallel()
	a := newWOIAdminProviderServer(t, &woiEchoBackend{})
	old := map[string]any{"id": "prov-1", "name": "p-real", "credentials": []any{
		map[string]any{"name": "prod-eu", "credential_fields": []any{
			map[string]any{"key": "secret_key", "value": "legacy-plain", "type": nil, "is_sensitive": true},
		}, "metadata": nil},
	}}
	ct := a.typ().AttributeTypes["credentials"].(tftypes.List).ElementType.(tftypes.Object)
	for n := range ct.AttributeTypes {
		if _, ok := old["credentials"].([]any)[0].(map[string]any)[n]; !ok {
			old["credentials"].([]any)[0].(map[string]any)[n] = nil
		}
	}
	ft := ct.AttributeTypes["credential_fields"].(tftypes.List).ElementType.(tftypes.Object)
	f0 := old["credentials"].([]any)[0].(map[string]any)["credential_fields"].([]any)[0].(map[string]any)
	for n := range ft.AttributeTypes {
		if _, ok := f0[n]; !ok {
			f0[n] = nil
		}
	}
	for n := range a.typ().AttributeTypes {
		if _, ok := old[n]; !ok && !strings.Contains(n, "_values_wo") {
			old[n] = nil
		}
	}
	raw, _ := json.Marshal(old)
	ur, err := a.srv.UpgradeResourceState(a.ctx, &tfprotov6.UpgradeResourceStateRequest{
		TypeName: woiAdminProviderType, Version: 0, RawState: &tfprotov6.RawState{JSON: raw},
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(ur.Diagnostics); e != "" {
		t.Fatalf("upgrade of v0.7.0 admin_provider state: %s", e)
	}
	st := woiPlanned(t, a, ur.UpgradedState)
	for _, n := range woiNewAttrs {
		if !st[n].IsNull() {
			t.Errorf("upgraded %s = %v, want null", n, st[n])
		}
	}
	if !strings.Contains(st["credentials"].String(), "legacy-plain") {
		t.Errorf("upgrade lost the released plaintext credential value: %v", st["credentials"])
	}
}
