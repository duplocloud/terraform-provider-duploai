package duplocloud

// DUPLOAI-3043 layer L2, Red attack round 1: the writeOnly map(string) schema
// driven through the real terraform-plugin-framework protocol server
// (providerserver.NewProtocol6WithError) with the L1 fixture spec wired into a
// minimal provider that registers only that spec's real dynamicResource /
// dynamicDataSource / ephemeral twin. No terraform CLI, no HTTP: every call
// below is plan/validate/schema only, so a request reaching the backend is a
// failure.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/duplocloud/terraform-provider-duploai/duplosdk"
)

const woiAtkType = "duploai_probe_provider"

// woiAtkProvider registers exactly one spec through the production factories.
type woiAtkProvider struct {
	spec   ResourceSpec
	client *duplosdk.Client
}

func (p *woiAtkProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "duploai"
}
func (p *woiAtkProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}
func (p *woiAtkProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	resp.ResourceData, resp.DataSourceData, resp.EphemeralResourceData = p.client, p.client, p.client
}
func (p *woiAtkProvider) endpoint() duplosdk.Endpoint {
	ep, err := p.spec.BuildEndpoint()
	if err != nil {
		panic(err)
	}
	return ep
}
func (p *woiAtkProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{newDynamicResourceFactory(p.spec, p.endpoint())}
}
func (p *woiAtkProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{newDynamicDataSourceFactory(p.spec, p.endpoint())}
}
func (p *woiAtkProvider) EphemeralResources(context.Context) []func() ephemeral.EphemeralResource {
	return []func() ephemeral.EphemeralResource{newDynamicEphemeralResourceFactory(p.spec, p.endpoint())}
}

type woiAtk struct {
	t      *testing.T
	ctx    context.Context
	srv    tfprotov6.ProviderServer
	schema *tfprotov6.GetProviderSchemaResponse
	hits   *atomic.Int64
}

// newWOIAtk serves the fixture spec (non-default host with a context path) and
// fails the test on any HTTP call reaching the fake backend.
func newWOIAtk(t *testing.T, specExtra map[string]any) *woiAtk {
	t.Helper()
	return newWOIAtkWith(t, specExtra, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no HTTP expected at plan/validate", http.StatusTeapot)
	})
}

// newWOIAtkWith is newWOIAtk with a caller-supplied fake backend; hits still
// counts every request.
func newWOIAtkWith(t *testing.T, specExtra map[string]any, h http.HandlerFunc) *woiAtk {
	t.Helper()
	hits := &atomic.Int64{}
	be := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		h(w, r)
	}))
	t.Cleanup(be.Close)
	client, err := duplosdk.NewClient(be.URL+"/ctx/", "tok", false, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	spec := woiSpec(t, specExtra,
		woiMapAttr("credential_values_wo", "credential_values_wo_version", woiListInto()),
		woiVersionAttr("credential_values_wo_version"),
		woiMapAttr("system_credential_values_wo", "system_credential_values_wo_version", woiObjectInto()),
		woiVersionAttr("system_credential_values_wo_version"),
	)
	if err := spec.validate(); err != nil {
		t.Fatalf("fixture must pass validation: %v", err)
	}
	srv, err := providerserver.NewProtocol6WithError(&woiAtkProvider{spec: spec, client: client})()
	if err != nil {
		t.Fatal(err)
	}
	a := &woiAtk{t: t, ctx: context.Background(), srv: srv, hits: hits}
	if a.schema, err = srv.GetProviderSchema(a.ctx, &tfprotov6.GetProviderSchemaRequest{}); err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(a.schema.Diagnostics); e != "" {
		t.Fatalf("GetProviderSchema diagnostics: %s", e)
	}
	if _, err := srv.ConfigureProvider(a.ctx, &tfprotov6.ConfigureProviderRequest{}); err != nil {
		t.Fatal(err)
	}
	return a
}

func (a *woiAtk) typ() tftypes.Object {
	return a.schema.ResourceSchemas[woiAtkType].ValueType().(tftypes.Object)
}

func (a *woiAtk) obj(set map[string]tftypes.Value) tftypes.Value {
	typ := a.typ()
	vals := map[string]tftypes.Value{}
	for n, at := range typ.AttributeTypes {
		if v, ok := set[n]; ok {
			vals[n] = v
		} else {
			vals[n] = tftypes.NewValue(at, nil)
		}
	}
	return tftypes.NewValue(typ, vals)
}

func (a *woiAtk) dv(v tftypes.Value) *tfprotov6.DynamicValue {
	d, err := tfprotov6.NewDynamicValue(a.typ(), v)
	if err != nil {
		a.t.Fatal(err)
	}
	return &d
}

func woiStrMap(kv ...string) tftypes.Value {
	m := map[string]tftypes.Value{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = tftypes.NewValue(tftypes.String, kv[i+1])
	}
	return tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, m)
}

// woiCreds is credentials = [{name, credential_fields = [{key}]}] with value
// omitted, typed from the served schema.
func (a *woiAtk) woiCreds(name, key string) tftypes.Value {
	lt := a.typ().AttributeTypes["credentials"].(tftypes.List)
	et := lt.ElementType.(tftypes.Object)
	ft := et.AttributeTypes["credential_fields"].(tftypes.List)
	fet := ft.ElementType.(tftypes.Object)
	fv := map[string]tftypes.Value{}
	for n, at := range fet.AttributeTypes {
		fv[n] = tftypes.NewValue(at, nil)
	}
	fv["key"] = tftypes.NewValue(tftypes.String, key)
	ev := map[string]tftypes.Value{}
	for n, at := range et.AttributeTypes {
		ev[n] = tftypes.NewValue(at, nil)
	}
	ev["name"] = tftypes.NewValue(tftypes.String, name)
	ev["credential_fields"] = tftypes.NewValue(ft, []tftypes.Value{tftypes.NewValue(fet, fv)})
	return tftypes.NewValue(lt, []tftypes.Value{tftypes.NewValue(et, ev)})
}

func woiPlanned(t *testing.T, a *woiAtk, d *tfprotov6.DynamicValue) map[string]tftypes.Value {
	t.Helper()
	v, err := d.Unmarshal(a.typ())
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]tftypes.Value
	if err := v.As(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

// ATTACK L2-A1: the served protocol schema (what Terraform core sees) marks
// both maps WriteOnly+Sensitive Map(String) optional, the versions plain
// optional numbers, and the data source + ephemeral twin carry none of the
// four attributes. A spec with ephemeral:true exercises toEphemeralAttr.
func TestWOIAttack_L2_ProtocolSchemaAndTwins(t *testing.T) {
	t.Parallel()
	a := newWOIAtk(t, map[string]any{"dataSource": true, "ephemeral": true})
	rs := a.schema.ResourceSchemas[woiAtkType]
	if rs == nil {
		t.Fatalf("resource %s not served", woiAtkType)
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
		"data source": a.schema.DataSourceSchemas[woiAtkType],
		"ephemeral":   a.schema.EphemeralResourceSchemas[woiAtkType],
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

// ATTACK L2-A2: Terraform < 1.11 (no WriteOnlyAttributesAllowed capability)
// with the map set must fail ValidateResourceConfig (the framework guard the
// docs rely on); with the map null it must not.
func TestWOIAttack_L2_OldTerraformRejectsMapOnly(t *testing.T) {
	t.Parallel()
	a := newWOIAtk(t, nil)
	set := a.obj(map[string]tftypes.Value{
		"name":                         tftypes.NewValue(tftypes.String, "p1"),
		"credentials":                  a.woiCreds("prod-eu", "secret_key"),
		"credential_values_wo":         woiStrMap("prod-eu/secret_key", "s3cr3t-AKIA"),
		"credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
	})
	resp, err := a.srv.ValidateResourceConfig(a.ctx, &tfprotov6.ValidateResourceConfigRequest{TypeName: woiAtkType, Config: a.dv(set)})
	if err != nil {
		t.Fatal(err)
	}
	if qaAdvErr(resp.Diagnostics) == "" {
		t.Errorf("TF<1.11 (no WriteOnlyAttributesAllowed) with credential_values_wo set: want error, got none")
	}
	for _, d := range resp.Diagnostics {
		if strings.Contains(d.Summary+d.Detail, "s3cr3t-AKIA") {
			t.Errorf("diagnostic echoes the secret: %s %s", d.Summary, d.Detail)
		}
	}
	null := a.obj(map[string]tftypes.Value{"name": tftypes.NewValue(tftypes.String, "p1")})
	resp, err = a.srv.ValidateResourceConfig(a.ctx, &tfprotov6.ValidateResourceConfigRequest{TypeName: woiAtkType, Config: a.dv(null)})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(resp.Diagnostics); e != "" {
		t.Errorf("TF<1.11 with no write-only map: want no error, got %s", e)
	}
	if n := a.hits.Load(); n != 0 {
		t.Errorf("validate reached the backend %d times", n)
	}
}

// ATTACK L2-A3: create plan with the map set (and an unknown entry value):
// planned state carries the map as null (never stored), no RequiresReplace,
// no HTTP. Update plan from a prior state built by that create, same config,
// same version: the plan equals the prior state (the write-only map alone
// never causes a perpetual diff).
func TestWOIAttack_L2_PlanNullsMapAndConverges(t *testing.T) {
	t.Parallel()
	a := newWOIAtk(t, nil)
	mapT := tftypes.Map{ElementType: tftypes.String}
	cfg := a.obj(map[string]tftypes.Value{
		"name":        tftypes.NewValue(tftypes.String, "p1"),
		"credentials": a.woiCreds("prod-eu", "secret_key"),
		"credential_values_wo": tftypes.NewValue(mapT, map[string]tftypes.Value{
			"prod-eu/secret_key": tftypes.NewValue(tftypes.String, "s3cr3t-AKIA"),
			"prod-eu/token":      tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
		}),
		"credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
	})
	prior := tftypes.NewValue(a.typ(), nil)
	pr, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName: woiAtkType, PriorState: a.dv(prior), ProposedNewState: a.dv(cfg), Config: a.dv(cfg),
		ClientCapabilities: &tfprotov6.PlanResourceChangeClientCapabilities{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(pr.Diagnostics); e != "" {
		t.Fatalf("create plan error: %s", e)
	}
	planned := woiPlanned(t, a, pr.PlannedState)
	if !planned["credential_values_wo"].IsNull() {
		t.Errorf("create plan stores credential_values_wo: %v", planned["credential_values_wo"])
	}
	if !planned["system_credential_values_wo"].IsNull() {
		t.Errorf("create plan stores system_credential_values_wo")
	}
	if v := planned["credential_values_wo_version"]; !v.Equal(tftypes.NewValue(tftypes.Number, 1)) {
		t.Errorf("create plan version = %v, want 1", v)
	}

	// Prior state as an apply would leave it: plan values with computed
	// attributes resolved to null/known and the write-only map null.
	st := map[string]tftypes.Value{}
	for n, v := range planned {
		if !v.IsKnown() {
			v = tftypes.NewValue(a.typ().AttributeTypes[n], nil)
		}
		st[n] = v
	}
	st["id"] = tftypes.NewValue(tftypes.String, "prov-1")
	st["credentials"] = a.woiCreds("prod-eu", "secret_key")
	priorState := tftypes.NewValue(a.typ(), st)
	cfg2 := a.obj(map[string]tftypes.Value{
		"name":                         tftypes.NewValue(tftypes.String, "p1"),
		"credentials":                  a.woiCreds("prod-eu", "secret_key"),
		"credential_values_wo":         woiStrMap("prod-eu/secret_key", "s3cr3t-AKIA"),
		"credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
	})
	pr2, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName: woiAtkType, PriorState: a.dv(priorState), ProposedNewState: qaAdvProposedWOI(t, a, priorState, cfg2), Config: a.dv(cfg2),
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(pr2.Diagnostics); e != "" {
		t.Fatalf("update plan error: %s", e)
	}
	if len(pr2.RequiresReplace) != 0 {
		t.Errorf("unchanged write-only map plans a replacement: %v", pr2.RequiresReplace)
	}
	p2, err := pr2.PlannedState.Unmarshal(a.typ())
	if err != nil {
		t.Fatal(err)
	}
	if !p2.Equal(priorState) {
		diffs, _ := priorState.Diff(p2)
		var ps []string
		for _, d := range diffs {
			ps = append(ps, d.Path.String())
		}
		t.Errorf("same config + same version must plan no change; differing paths: %v", ps)
	}
	if n := a.hits.Load(); n != 0 {
		t.Errorf("plan reached the backend %d times", n)
	}
}

// qaAdvProposedWOI is core's ProposedNewState for an update: config values for
// non-computed attributes, prior values for computed ones left null in config.
// Write-only attributes are carried from config (core nulls them only after
// the provider plans).
func qaAdvProposedWOI(t *testing.T, a *woiAtk, prior, cfg tftypes.Value) *tfprotov6.DynamicValue {
	t.Helper()
	var pm, cm map[string]tftypes.Value
	_ = prior.As(&pm)
	_ = cfg.As(&cm)
	rs := a.schema.ResourceSchemas[woiAtkType]
	out := map[string]tftypes.Value{}
	for _, at := range rs.Block.Attributes {
		v := cm[at.Name]
		if at.Computed && v.IsNull() {
			v = pm[at.Name]
		}
		out[at.Name] = v
	}
	return a.dv(tftypes.NewValue(a.typ(), out))
}
