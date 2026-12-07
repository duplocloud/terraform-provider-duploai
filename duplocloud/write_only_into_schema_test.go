package duplocloud

// DUPLOAI-3043 layer L2: schema building for a writeOnly map(string)
// attribute (primitiveCollectionSchema "map" case in typesystem.go) and its
// exclusion from the data-source schema.
//
// Specs come from the L1 fixtures (woiSpec / woiMapAttr / woiVersionAttr in
// write_only_into_spec_test.go): JSON decoded into the real ResourceSpec and
// accepted by the real validate(). Schemas are built by the real
// dynamicResource.Schema / dynamicDataSource.Schema. Every test is direct (no
// terraform CLI) and parallel, per the F-58 runtime budget.

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/duplocloud/terraform-provider-duploai/duplosdk"
)

// woiSchemaSpec is the admin_provider-shaped spec carrying both write-only maps.
func woiSchemaSpec(t *testing.T) ResourceSpec {
	t.Helper()
	spec := woiSpec(t, nil,
		woiMapAttr("credential_values_wo", "credential_values_wo_version", woiListInto()),
		woiVersionAttr("credential_values_wo_version"),
		woiMapAttr("system_credential_values_wo", "system_credential_values_wo_version", woiObjectInto()),
		woiVersionAttr("system_credential_values_wo_version"),
	)
	if err := spec.validate(); err != nil {
		t.Fatalf("fixture must pass L1 validation: %v", err)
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

// L2 row 1: map(string) with WriteOnly builds schema.MapAttribute{WriteOnly,
// Sensitive, Optional, ElementType String}, not Computed, no UseStateForUnknown;
// the whole resource schema passes the framework's ValidateImplementation.
func TestWriteOnlyIntoSchema_MapWriteOnlyBuildsWriteOnlyMapAttribute(t *testing.T) {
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

// L2 row 2 (REGRESSION): a map(string) without WriteOnly builds exactly as
// today: tags-style optional+computed keeps UseStateForUnknown and is not
// write-only; every non-writeOnly map in the shipped specs stays non-write-only.
func TestWriteOnlyIntoSchema_PlainMapUnchanged(t *testing.T) {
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

// L2 row 3 (REGRESSION): list(string)/set(string) builders are unchanged:
// same flags, element type and modifiers, never WriteOnly.
func TestWriteOnlyIntoSchema_ListSetBuildersUnchanged(t *testing.T) {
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

// L2 row 4: the data-source schema built from a spec with a writeOnly map
// omits the map and its version attribute (neither is ever returned), keeps
// the target, and passes the framework's ValidateImplementation.
func TestWriteOnlyIntoSchema_DataSourceOmitsWriteOnlyMapAndVersion(t *testing.T) {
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

// L2 row 5 (framework fact): a WriteOnly map inside a Computed
// SingleNestedAttribute fails ValidateImplementation. Proves why the spec
// rule keeps the write-only map top-level.
func TestWriteOnlyIntoSchema_FrameworkRejectsWriteOnlyMapUnderComputedNested(t *testing.T) {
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

// L2 row 6 (framework fact): a top-level WriteOnly map passes
// ValidateImplementation.
func TestWriteOnlyIntoSchema_FrameworkAcceptsTopLevelWriteOnlyMap(t *testing.T) {
	t.Parallel()
	sch := schema.Schema{Attributes: map[string]schema.Attribute{
		"credential_values_wo":         schema.MapAttribute{ElementType: types.StringType, Optional: true, Sensitive: true, WriteOnly: true},
		"credential_values_wo_version": schema.Int64Attribute{Optional: true},
	}}
	if diags := sch.ValidateImplementation(context.Background()); diags.HasError() {
		t.Errorf("top-level WriteOnly map must pass ValidateImplementation: %v", diags)
	}
}
