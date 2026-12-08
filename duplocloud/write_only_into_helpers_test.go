package duplocloud

// Shared fixtures for the writeOnlyInto tests: spec builders, a protocol
// server over a fixture or the embedded admin_provider spec, the full provider,
// and a direct dynamicResource harness with a recording fake backend.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/duplocloud/terraform-provider-duploai/duplosdk"
)

type woiAttr = map[string]any

func woiDataEx() woiAttr {
	return woiAttr{
		"name": "credential_fields", "type": "list(object)", "optional": true, "computed": true,
		"apiPath": "dataEx", "matchByKey": "key",
		"attributes": []any{
			woiAttr{"name": "key", "type": "string", "required": true, "apiPath": "key"},
			woiAttr{"name": "value", "type": "string", "optional": true, "sensitive": true, "apiPath": "value", "preserveOnEmptyResponse": true},
			woiAttr{"name": "type", "type": "string", "optional": true, "computed": true, "apiPath": "type"},
			woiAttr{"name": "is_sensitive", "type": "bool", "optional": true, "computed": true, "apiPath": "isSensitive"},
		},
	}
}

// woiBaseAttrs is the admin_provider-shaped target structure.
func woiBaseAttrs() []any {
	return []any{
		woiAttr{"name": "name", "type": "string", "required": true, "apiPath": "name"},
		woiAttr{"name": "credentials", "type": "list(object)", "optional": true, "computed": true, "apiPath": "credentials",
			"attributes": []any{
				woiAttr{"name": "name", "type": "string", "required": true, "apiPath": "name"},
				woiDataEx(),
			}},
		woiAttr{"name": "system_credential", "type": "object", "optional": true, "computed": true, "apiPath": "systemCredential",
			"attributes": []any{
				woiAttr{"name": "name", "type": "string", "required": true, "apiPath": "name"},
				woiDataEx(),
			}},
	}
}

// woiMapAttr is a valid map(string) write-only attribute. into == nil leaves
// writeOnlyInto out of the JSON; any other value (string, "" or an object for
// the old form) is written verbatim.
func woiMapAttr(name, version string, into any) woiAttr {
	a := woiAttr{"name": name, "type": "map(string)", "optional": true, "sensitive": true,
		"writeOnly": true, "versionAttribute": version}
	if into != nil {
		a["writeOnlyInto"] = into
	}
	return a
}

func woiVersionAttr(name string) woiAttr {
	return woiAttr{"name": name, "type": "int", "optional": true}
}

func woiRawSpec(specExtra map[string]any, extra ...woiAttr) []byte {
	attrs := woiBaseAttrs()
	for _, a := range extra {
		attrs = append(attrs, a)
	}
	raw := map[string]any{
		"name": "probe_provider", "description": "probe", "idPath": "id",
		"endpoint":   map[string]any{"uriBase": "/v1/aiservicedesk/admin/data/Providers"},
		"attributes": attrs,
	}
	for k, v := range specExtra {
		raw[k] = v
	}
	b, err := json.Marshal(raw)
	if err != nil {
		panic(err)
	}
	return b
}

// woiSpec decodes {base attrs + extra attrs} (plus top-level spec fields) into
// a ResourceSpec exactly as loadResourceSpecs does. A decode error naming
// writeOnlyInto means the string form is not a spec field yet (the missing
// behaviour); any other decode error is a broken fixture.
func woiSpec(t *testing.T, specExtra map[string]any, extra ...woiAttr) ResourceSpec {
	t.Helper()
	var spec ResourceSpec
	if err := json.Unmarshal(woiRawSpec(specExtra, extra...), &spec); err != nil {
		if strings.Contains(err.Error(), "writeOnlyInto") {
			t.Fatalf("string writeOnlyInto is not decodable into AttributeSpec (string form missing): %v", err)
		}
		t.Fatalf("fixture must decode: %v", err)
	}
	return spec
}

func woiWithAttr(a woiAttr, k string, v any) woiAttr {
	out := woiAttr{}
	for kk, vv := range a {
		out[kk] = vv
	}
	if v == nil {
		delete(out, k)
	} else {
		out[k] = v
	}
	return out
}

// woiTweakTarget returns the base attrs with the named top-level target tweaked.
func woiTweakTarget(target string, tweak func(a woiAttr) woiAttr) []any {
	out := []any{}
	for _, raw := range woiBaseAttrs() {
		a := raw.(woiAttr)
		if a["name"] == target {
			a = tweak(a)
		}
		out = append(out, a)
	}
	return out
}

// woiTweakNested sets k=v on the nested attribute reached by the names path.
func woiTweakNested(a woiAttr, names []string, k string, v any) woiAttr {
	out := woiWithAttr(a, "name", a["name"])
	children := a["attributes"].([]any)
	newChildren := make([]any, 0, len(children))
	for _, c := range children {
		ca := c.(woiAttr)
		if ca["name"] == names[0] {
			if len(names) == 1 {
				ca = woiWithAttr(ca, k, v)
			} else {
				ca = woiTweakNested(ca, names[1:], k, v)
			}
		}
		newChildren = append(newChildren, ca)
	}
	out["attributes"] = newChildren
	return out
}

// woiDropNested removes the child named drop from the nested attribute at names.
func woiDropNested(a woiAttr, names []string, drop string) woiAttr {
	out := woiWithAttr(a, "name", a["name"])
	children := a["attributes"].([]any)
	newChildren := make([]any, 0, len(children))
	for _, c := range children {
		ca := c.(woiAttr)
		if len(names) == 0 {
			if ca["name"] == drop {
				continue
			}
		} else if ca["name"] == names[0] {
			ca = woiDropNested(ca, names[1:], drop)
		}
		newChildren = append(newChildren, ca)
	}
	out["attributes"] = newChildren
	return out
}

// woiSpecAttrs is woiSpec with a caller-built base attribute list.
func woiSpecAttrs(t *testing.T, base []any, extra ...woiAttr) ResourceSpec {
	t.Helper()
	attrs := append([]any{}, base...)
	for _, a := range extra {
		attrs = append(attrs, a)
	}
	return woiSpec(t, map[string]any{"attributes": attrs})
}

const woiFixtureType = "duploai_probe_provider"

// woiTestProvider registers exactly one spec through the production factories.
type woiTestProvider struct {
	spec   ResourceSpec
	client *duplosdk.Client
}

func (p *woiTestProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "duploai"
}

func (p *woiTestProvider) Schema(context.Context, provider.SchemaRequest, *provider.SchemaResponse) {}

func (p *woiTestProvider) Configure(_ context.Context, _ provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	resp.ResourceData, resp.DataSourceData, resp.EphemeralResourceData = p.client, p.client, p.client
}

func (p *woiTestProvider) endpoint() duplosdk.Endpoint {
	ep, err := p.spec.BuildEndpoint()
	if err != nil {
		panic(err)
	}
	return ep
}

func (p *woiTestProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{newDynamicResourceFactory(p.spec, p.endpoint())}
}

func (p *woiTestProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{newDynamicDataSourceFactory(p.spec, p.endpoint())}
}

func (p *woiTestProvider) EphemeralResources(context.Context) []func() ephemeral.EphemeralResource {
	return []func() ephemeral.EphemeralResource{newDynamicEphemeralResourceFactory(p.spec, p.endpoint())}
}

type woiServer struct {
	t      *testing.T
	ctx    context.Context
	srv    tfprotov6.ProviderServer
	schema *tfprotov6.GetProviderSchemaResponse
	hits   *atomic.Int64
}

// newWOIServer serves the fixture spec (non-default host with a context path) and
// fails the test on any HTTP call reaching the fake backend.
func newWOIServer(t *testing.T, specExtra map[string]any) *woiServer {
	t.Helper()
	return newWOIServerWith(t, specExtra, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no HTTP expected at plan/validate", http.StatusTeapot)
	})
}

// newWOIServerWith is newWOIServer with a caller-supplied fake backend; hits still
// counts every request.
func newWOIServerWith(t *testing.T, specExtra map[string]any, h http.HandlerFunc) *woiServer {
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
		woiMapAttr("credential_values_wo", "credential_values_wo_version", "credentials"),
		woiVersionAttr("credential_values_wo_version"),
		woiMapAttr("system_credential_values_wo", "system_credential_values_wo_version", "system_credential"),
		woiVersionAttr("system_credential_values_wo_version"),
	)
	if err := spec.validate(); err != nil {
		t.Fatalf("fixture must pass validation: %v", err)
	}
	srv, err := providerserver.NewProtocol6WithError(&woiTestProvider{spec: spec, client: client})()
	if err != nil {
		t.Fatal(err)
	}
	a := &woiServer{t: t, ctx: context.Background(), srv: srv, hits: hits}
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

func (a *woiServer) typ() tftypes.Object {
	return a.schema.ResourceSchemas[woiFixtureType].ValueType().(tftypes.Object)
}

func (a *woiServer) obj(set map[string]tftypes.Value) tftypes.Value {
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

func (a *woiServer) dv(v tftypes.Value) *tfprotov6.DynamicValue {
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
func (a *woiServer) woiCreds(name, key string) tftypes.Value {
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

// woiSysCred is system_credential = {name, credential_fields = [{key}]} with
// value omitted, typed from the served schema.
func (a *woiServer) woiSysCred(name, key string) tftypes.Value {
	ot := a.typ().AttributeTypes["system_credential"].(tftypes.Object)
	ft := ot.AttributeTypes["credential_fields"].(tftypes.List)
	fet := ft.ElementType.(tftypes.Object)
	fv := map[string]tftypes.Value{}
	for n, at := range fet.AttributeTypes {
		fv[n] = tftypes.NewValue(at, nil)
	}
	fv["key"] = tftypes.NewValue(tftypes.String, key)
	ov := map[string]tftypes.Value{}
	for n, at := range ot.AttributeTypes {
		ov[n] = tftypes.NewValue(at, nil)
	}
	ov["name"] = tftypes.NewValue(tftypes.String, name)
	ov["credential_fields"] = tftypes.NewValue(ft, []tftypes.Value{tftypes.NewValue(fet, fv)})
	return tftypes.NewValue(ot, ov)
}

// woiCredsWithKeys is credentials = [{name, credential_fields = [{key}...]}] with
// every value omitted, in the given credential order.
func woiCredsWithKeys(a *woiServer, creds ...[]string) tftypes.Value {
	lt := a.typ().AttributeTypes["credentials"].(tftypes.List)
	et := lt.ElementType.(tftypes.Object)
	ft := et.AttributeTypes["credential_fields"].(tftypes.List)
	fet := ft.ElementType.(tftypes.Object)
	var elems []tftypes.Value
	for _, c := range creds {
		var fields []tftypes.Value
		for _, k := range c[1:] {
			fv := map[string]tftypes.Value{}
			for n, at := range fet.AttributeTypes {
				fv[n] = tftypes.NewValue(at, nil)
			}
			fv["key"] = tftypes.NewValue(tftypes.String, k)
			fields = append(fields, tftypes.NewValue(fet, fv))
		}
		ev := map[string]tftypes.Value{}
		for n, at := range et.AttributeTypes {
			ev[n] = tftypes.NewValue(at, nil)
		}
		ev["name"] = tftypes.NewValue(tftypes.String, c[0])
		ev["credential_fields"] = tftypes.NewValue(ft, fields)
		elems = append(elems, tftypes.NewValue(et, ev))
	}
	return tftypes.NewValue(lt, elems)
}

func woiPlanned(t *testing.T, a *woiServer, d *tfprotov6.DynamicValue) map[string]tftypes.Value {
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

// woiProposedNewState is core's ProposedNewState for an update: config values for
// non-computed attributes, prior values for computed ones left null in config.
// Write-only attributes are carried from config (core nulls them only after
// the provider plans).
func woiProposedNewState(t *testing.T, a *woiServer, prior, cfg tftypes.Value) *tfprotov6.DynamicValue {
	t.Helper()
	var pm, cm map[string]tftypes.Value
	_ = prior.As(&pm)
	_ = cfg.As(&cm)
	rs := a.schema.ResourceSchemas[woiFixtureType]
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

// woiEchoBackend stores the last POST/PUT body under id prov-1 and returns it
// on every read (in the {"data": ...} envelope), so whatever the provider sends comes back in the response.
type woiEchoBackend struct {
	mu   sync.Mutex
	obj  map[string]any
	reqs []string // "METHOD path?query body"
}

func (b *woiEchoBackend) handle(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	b.reqs = append(b.reqs, r.Method+" "+r.URL.RequestURI()+" "+string(raw))
	switch r.Method {
	case http.MethodPost, http.MethodPut:
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		m["id"] = "prov-1"
		b.obj = m
	case http.MethodDelete:
		b.obj = nil
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if b.obj == nil {
		http.NotFound(w, r)
		return
	}
	// The DuploAI client reads the {"data": ...} envelope.
	out, _ := json.Marshal(map[string]any{"data": b.obj})
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(out)
}

func (b *woiEchoBackend) log() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.reqs...)
}

const woiApplySecret = "s3cr3t-AKIA-apply"

// woiNoSecret fails when the secret appears in any of the given byte blobs.
func woiNoSecret(t *testing.T, where string, blobs ...[]byte) {
	t.Helper()
	for _, b := range blobs {
		if strings.Contains(string(b), woiApplySecret) {
			t.Errorf("%s carries the write-only secret: %s", where, b)
		}
	}
}

func woiStateJSON(t *testing.T, a *woiServer, d *tfprotov6.DynamicValue) []byte {
	t.Helper()
	if d == nil {
		return nil
	}
	v, err := d.Unmarshal(a.typ())
	if err != nil {
		t.Fatal(err)
	}
	return []byte(v.String())
}

// newWOIAdminProviderServer serves the embedded admin_provider spec; the served schema is
// also registered under woiFixtureType so the shared woiServer helpers type values
// from the real resource schema.
func newWOIAdminProviderServer(t *testing.T, be *woiEchoBackend) *woiServer {
	t.Helper()
	return newWOIAdminProviderServerWith(t, be.handle)
}

// newWOIAdminProviderServerWith serves the embedded admin_provider spec against handler on
// a non-default host with a /ctx/ context path.
func newWOIAdminProviderServerWith(t *testing.T, handler http.HandlerFunc) *woiServer {
	t.Helper()
	specs, err := loadResourceSpecs()
	if err != nil {
		t.Fatal(err)
	}
	var spec *ResourceSpec
	for i := range specs {
		if specs[i].Name == "admin_provider" {
			spec = &specs[i]
		}
	}
	if spec == nil {
		t.Fatal("admin_provider spec not embedded")
	}
	hits := &atomic.Int64{}
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
		hits.Add(1)
		handler(w, rq)
	}))
	t.Cleanup(hs.Close)
	client, err := duplosdk.NewClient(hs.URL+"/ctx/", "tok", false, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := providerserver.NewProtocol6WithError(&woiTestProvider{spec: *spec, client: client})()
	if err != nil {
		t.Fatal(err)
	}
	r := &woiServer{t: t, ctx: context.Background(), srv: srv, hits: hits}
	if r.schema, err = srv.GetProviderSchema(r.ctx, &tfprotov6.GetProviderSchemaRequest{}); err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(r.schema.Diagnostics); e != "" {
		t.Fatalf("GetProviderSchema: %s", e)
	}
	rs := r.schema.ResourceSchemas[woiAdminProviderType]
	if rs == nil {
		t.Fatalf("%s not served", woiAdminProviderType)
	}
	r.schema.ResourceSchemas[woiFixtureType] = rs
	if _, err := srv.ConfigureProvider(r.ctx, &tfprotov6.ConfigureProviderRequest{}); err != nil {
		t.Fatal(err)
	}
	return r
}

// woiBodyKeys collects every object key at any depth of a JSON body.
func woiBodyKeys(v any, out map[string]bool) {
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			out[k] = true
			woiBodyKeys(c, out)
		}
	case []any:
		for _, c := range x {
			woiBodyKeys(c, out)
		}
	}
}

// woiSecretOnlyAtTarget fails when the secret appears anywhere in body other
// than a dataEx[].value of credentials[]/systemCredential (the write-only target).
func woiSecretOnlyAtTarget(t *testing.T, rq string, body map[string]any) {
	t.Helper()
	strip := func(holder any) {
		h, _ := holder.(map[string]any)
		if h == nil {
			return
		}
		fs, _ := h["dataEx"].([]any)
		for _, f := range fs {
			if fm, ok := f.(map[string]any); ok && fm["value"] == woiApplySecret {
				delete(fm, "value")
			}
		}
	}
	if cs, ok := body["credentials"].([]any); ok {
		for _, c := range cs {
			strip(c)
		}
	}
	strip(body["systemCredential"])
	rest, _ := json.Marshal(body)
	if strings.Contains(string(rest), woiApplySecret) {
		t.Errorf("secret sent outside credentials[].dataEx[].value / systemCredential.dataEx[].value: %s", rq)
	}
}

func woiCheckRequests(t *testing.T, reqs []string) {
	t.Helper()
	for _, rq := range reqs {
		parts := strings.SplitN(rq, " ", 3)
		uri := parts[1]
		if !strings.HasPrefix(uri, "/ctx/v1/aiservicedesk/admin/data/Providers") {
			t.Errorf("request off the configured host context path: %s", rq)
		}
		if strings.Contains(uri, woiApplySecret) || strings.Contains(uri, "_wo") {
			t.Errorf("write-only data leaked into the URL: %s", uri)
		}
		if len(parts) < 3 || parts[2] == "" {
			continue
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(parts[2]), &body); err != nil {
			t.Errorf("request body is not JSON: %s", rq)
			continue
		}
		keys := map[string]bool{}
		woiBodyKeys(body, keys)
		for k := range keys {
			lk := strings.ToLower(k)
			if strings.Contains(lk, "values_wo") || strings.Contains(lk, "valueswo") || strings.Contains(lk, "_version") {
				t.Errorf("request body carries key %q from a new attribute: %s", k, rq)
			}
		}
		woiSecretOnlyAtTarget(t, rq, body)
	}
}

func woiAdminProviderConfig(a *woiServer, credVer, sysVer int) tftypes.Value {
	mapT := tftypes.Map{ElementType: tftypes.String}
	return a.obj(map[string]tftypes.Value{
		"name":                                tftypes.NewValue(tftypes.String, "p-real"),
		"type":                                tftypes.NewValue(tftypes.String, "aws"),
		"credentials":                         a.woiCreds("prod-eu", "secret_key"),
		"system_credential":                   a.woiSysCred("sys-cred-x", "token"),
		"credential_values_wo":                woiStrMap("prod-eu/secret_key", woiApplySecret),
		"credential_values_wo_version":        tftypes.NewValue(tftypes.Number, credVer),
		"system_credential_values_wo":         tftypes.NewValue(mapT, map[string]tftypes.Value{"token": tftypes.NewValue(tftypes.String, woiApplySecret)}),
		"system_credential_values_wo_version": tftypes.NewValue(tftypes.Number, sysVer),
	})
}

// woiPlanApply runs Plan+Apply from prior (state dv or null) to cfgVal and
// returns the planned response and the apply response.
func woiPlanApply(t *testing.T, a *woiServer, prior *tfprotov6.DynamicValue, priorPriv []byte, cfgVal tftypes.Value) (*tfprotov6.PlanResourceChangeResponse, *tfprotov6.ApplyResourceChangeResponse) {
	t.Helper()
	cfg := a.dv(cfgVal)
	proposed := cfg
	if pv, _ := prior.Unmarshal(a.typ()); !pv.IsNull() {
		proposed = woiProposedNewState(t, a, pv, cfgVal)
	}
	pr, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName: woiAdminProviderType, PriorState: prior, PriorPrivate: priorPriv, ProposedNewState: proposed, Config: cfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(pr.Diagnostics); e != "" {
		t.Fatalf("plan: %s", e)
	}
	woiNoSecret(t, "planned state", woiStateJSON(t, a, pr.PlannedState), pr.PlannedPrivate)
	ar, err := a.srv.ApplyResourceChange(a.ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName: woiAdminProviderType, PriorState: prior, PlannedState: pr.PlannedState, Config: cfg,
		PlannedPrivate: pr.PlannedPrivate,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ar.Diagnostics {
		woiNoSecret(t, "apply diagnostic", []byte(d.Summary+d.Detail))
	}
	if e := qaAdvErr(ar.Diagnostics); e != "" {
		t.Fatalf("apply: %s", e)
	}
	woiNoSecret(t, "new state", woiStateJSON(t, a, ar.NewState), ar.Private)
	return pr, ar
}

// woiPlanApplyNoLeak runs Plan+Apply from prior to cfgVal and fails on any error
// diagnostic; it returns the new state and private state, and asserts none of
// the given secrets is in planned/new state or private state.
func woiPlanApplyNoLeak(t *testing.T, a *woiServer, prior *tfprotov6.DynamicValue, priv []byte, cfgVal tftypes.Value, secrets ...string) (*tfprotov6.DynamicValue, []byte) {
	t.Helper()
	cfg := a.dv(cfgVal)
	proposed := cfg
	if pv, _ := prior.Unmarshal(a.typ()); !pv.IsNull() {
		proposed = woiProposedNewState(t, a, pv, cfgVal)
	}
	pr, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName: woiAdminProviderType, PriorState: prior, PriorPrivate: priv, ProposedNewState: proposed, Config: cfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(pr.Diagnostics); e != "" {
		t.Fatalf("plan: %s", e)
	}
	ar, err := a.srv.ApplyResourceChange(a.ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName: woiAdminProviderType, PriorState: prior, PlannedState: pr.PlannedState, Config: cfg, PlannedPrivate: pr.PlannedPrivate,
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(ar.Diagnostics); e != "" {
		t.Fatalf("apply: %s", e)
	}
	blobs := [][]byte{woiStateJSON(t, a, pr.PlannedState), pr.PlannedPrivate, woiStateJSON(t, a, ar.NewState), ar.Private}
	for _, s := range secrets {
		for _, b := range blobs {
			if strings.Contains(string(b), s) {
				t.Errorf("secret %q reached plan/state/private state", s)
			}
		}
	}
	return ar.NewState, ar.Private
}

// woiBodyCredField returns the dataEx element with key under the named credential
// (cred "" = systemCredential) of a JSON request body, or nil.
func woiBodyCredField(body map[string]any, cred, key string) map[string]any {
	var holder map[string]any
	if cred == "" {
		holder, _ = body["systemCredential"].(map[string]any)
	} else {
		cs, _ := body["credentials"].([]any)
		for _, c := range cs {
			if cm, ok := c.(map[string]any); ok && cm["name"] == cred {
				holder = cm
			}
		}
	}
	if holder == nil {
		return nil
	}
	fs, _ := holder["dataEx"].([]any)
	for _, f := range fs {
		if fm, ok := f.(map[string]any); ok && fm["key"] == key {
			return fm
		}
	}
	return nil
}

func woiRequestBody(t *testing.T, rq string) map[string]any {
	t.Helper()
	parts := strings.SplitN(rq, " ", 3)
	var body map[string]any
	if len(parts) < 3 || json.Unmarshal([]byte(parts[2]), &body) != nil {
		t.Fatalf("request has no JSON body: %s", rq)
	}
	return body
}

const woiAdminProviderType = "duploai_admin_provider"

var woiNewAttrs = []string{
	"credential_values_wo", "credential_values_wo_version",
	"system_credential_values_wo", "system_credential_values_wo_version",
}

type woiFullProvider struct {
	ctx    context.Context
	srv    tfprotov6.ProviderServer
	schema *tfprotov6.GetProviderSchemaResponse
}

func newWOIFullProvider(t *testing.T) *woiFullProvider {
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
	return &woiFullProvider{ctx: ctx, srv: srv, schema: s}
}

func (a *woiFullProvider) res(t *testing.T) *tfprotov6.Schema {
	t.Helper()
	rs, ok := a.schema.ResourceSchemas[woiAdminProviderType]
	if !ok || rs == nil {
		t.Fatalf("%s missing from ResourceSchemas", woiAdminProviderType)
	}
	return rs
}

func woiSchemaAttr(attrs []*tfprotov6.SchemaAttribute, name string) *tfprotov6.SchemaAttribute {
	for _, at := range attrs {
		if at.Name == name {
			return at
		}
	}
	return nil
}

// woiNestedAttrs returns the nested attribute list of a nested attribute.
func woiNestedAttrs(t *testing.T, at *tfprotov6.SchemaAttribute, path string) []*tfprotov6.SchemaAttribute {
	t.Helper()
	if at == nil || at.NestedType == nil {
		t.Fatalf("%s: not a nested attribute: %+v", path, at)
	}
	return at.NestedType.Attributes
}

// woiObjWith builds an object of typ with every attribute null except set.
func woiObjWith(typ tftypes.Object, set map[string]tftypes.Value) tftypes.Value {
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
func (a *woiFullProvider) config(t *testing.T, set map[string]tftypes.Value) *tfprotov6.DynamicValue {
	t.Helper()
	typ := a.res(t).ValueType().(tftypes.Object)
	for k := range set {
		if _, ok := typ.AttributeTypes[k]; !ok {
			t.Fatalf("%s schema has no attribute %q", woiAdminProviderType, k)
		}
	}
	dv, err := tfprotov6.NewDynamicValue(typ, woiObjWith(typ, set))
	if err != nil {
		t.Fatalf("NewDynamicValue: %v", err)
	}
	return &dv
}

func (a *woiFullProvider) validate(t *testing.T, cfg *tfprotov6.DynamicValue, woAllowed bool) []*tfprotov6.Diagnostic {
	t.Helper()
	req := &tfprotov6.ValidateResourceConfigRequest{TypeName: woiAdminProviderType, Config: cfg}
	if woAllowed {
		req.ClientCapabilities = &tfprotov6.ValidateResourceConfigClientCapabilities{WriteOnlyAttributesAllowed: true}
	}
	resp, err := a.srv.ValidateResourceConfig(a.ctx, req)
	if err != nil {
		t.Fatalf("ValidateResourceConfig: %v", err)
	}
	return resp.Diagnostics
}

const woiSecret = "AKIA-wo-s3cr3t"

// woiUnknown marks a value that must be built as unknown.
type woiUnknownT struct{}

var woiUnknown = woiUnknownT{}

type woiEngineReq struct {
	method, uri string
	body        map[string]any
}

// woiEngine is a dynamicResource plus a recording backend. POST/PUT bodies are
// stored (id prov-1) and echoed on GET unless get is set.
type woiEngine struct {
	t   *testing.T
	r   *dynamicResource
	sch schema.Schema
	typ tftypes.Object

	mu     sync.Mutex
	reqs   []woiEngineReq
	stored map[string]any
	get    map[string]any
}

var (
	woiAdminSpecOnce sync.Once
	woiAdminSpec     ResourceSpec
	woiAdminSpecErr  error
)

func woiAdminProviderSpec(t *testing.T) ResourceSpec {
	t.Helper()
	woiAdminSpecOnce.Do(func() {
		specs, err := loadResourceSpecs()
		if err != nil {
			woiAdminSpecErr = err
			return
		}
		for i := range specs {
			if specs[i].Name == "admin_provider" {
				woiAdminSpec = specs[i]
				return
			}
		}
		woiAdminSpecErr = io.ErrUnexpectedEOF
	})
	if woiAdminSpecErr != nil {
		t.Fatalf("admin_provider spec: %v", woiAdminSpecErr)
	}
	return woiAdminSpec
}

// newWOIEngineAdminProvider serves the embedded admin_provider spec.
func newWOIEngineAdminProvider(t *testing.T) *woiEngine {
	return newWOIEngine(t, woiAdminProviderSpec(t))
}

// newWOIEngineFixture serves the spec fixture (admin_provider-shaped base attrs or
// the given base) with both write-only maps, plus top-level spec extras.
func newWOIEngineFixture(t *testing.T, specExtra map[string]any, base []any) *woiEngine {
	t.Helper()
	if base == nil {
		base = woiBaseAttrs()
	}
	attrs := append([]any{}, base...)
	attrs = append(attrs,
		woiAttr{"name": "description", "type": "string", "optional": true, "apiPath": "description"},
		woiMapAttr("credential_values_wo", "credential_values_wo_version", "credentials"),
		woiVersionAttr("credential_values_wo_version"),
		woiMapAttr("system_credential_values_wo", "system_credential_values_wo_version", "system_credential"),
		woiVersionAttr("system_credential_values_wo_version"),
	)
	extra := map[string]any{"attributes": attrs}
	for k, v := range specExtra {
		extra[k] = v
	}
	spec := woiSpec(t, extra)
	if err := spec.validate(); err != nil {
		t.Fatalf("fixture spec must pass validation: %v", err)
	}
	return newWOIEngine(t, spec)
}

func newWOIEngine(t *testing.T, spec ResourceSpec) *woiEngine {
	t.Helper()
	h := &woiEngine{t: t}
	srv := httptest.NewServer(http.HandlerFunc(h.handle))
	t.Cleanup(srv.Close)
	client, err := duplosdk.NewClient(srv.URL+"/ctx/", "tok", false, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ep, err := spec.BuildEndpoint()
	if err != nil {
		t.Fatal(err)
	}
	h.r = &dynamicResource{baseResource: baseResource{Client: client}, spec: spec, endpoint: ep}
	var sr resource.SchemaResponse
	h.r.Schema(context.Background(), resource.SchemaRequest{}, &sr)
	if sr.Diagnostics.HasError() {
		t.Fatalf("schema: %v", sr.Diagnostics)
	}
	h.sch = sr.Schema
	h.typ = sr.Schema.Type().TerraformType(context.Background()).(tftypes.Object)
	return h
}

func (h *woiEngine) handle(w http.ResponseWriter, rq *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	raw, _ := io.ReadAll(rq.Body)
	rec := woiEngineReq{method: rq.Method, uri: rq.URL.RequestURI()}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &rec.body)
	}
	h.reqs = append(h.reqs, rec)
	var out map[string]any
	switch rq.Method {
	case http.MethodPost, http.MethodPut:
		m := map[string]any{}
		_ = json.Unmarshal(raw, &m)
		m["id"] = "prov-1"
		h.stored = m
		out = m
	case http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
		return
	default:
		out = h.stored
		if h.get != nil {
			out = h.get
		}
	}
	if out == nil {
		http.NotFound(w, rq)
		return
	}
	b, _ := json.Marshal(map[string]any{"data": out})
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
}

func (h *woiEngine) requests() []woiEngineReq {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]woiEngineReq(nil), h.reqs...)
}

// writes returns the captured POST/PUT requests.
func (h *woiEngine) writes() []woiEngineReq {
	var out []woiEngineReq
	for _, r := range h.requests() {
		if r.method == http.MethodPost || r.method == http.MethodPut {
			out = append(out, r)
		}
	}
	return out
}

func (h *woiEngine) lastWrite(method string) map[string]any {
	h.t.Helper()
	var got map[string]any
	for _, r := range h.writes() {
		if r.method == method {
			got = r.body
		}
	}
	if got == nil {
		h.t.Fatalf("no %s request was sent; requests: %v", method, h.requests())
	}
	if !strings.HasPrefix(h.writes()[0].uri, "/ctx/") {
		h.t.Fatalf("request off the configured host context path: %v", h.writes()[0].uri)
	}
	return got
}

// ── tftypes builders (typed from the served schema) ───────────────────────────

type woiField struct {
	key   string
	value any // nil = null, string, woiUnknown
	sens  any // nil = null, bool, woiUnknown
}

type woiCred struct {
	name       string
	fields     []woiField
	nullFields bool
}

func woiVal(typ tftypes.Type, v any) tftypes.Value {
	if v == nil {
		return tftypes.NewValue(typ, nil)
	}
	if _, ok := v.(woiUnknownT); ok {
		return tftypes.NewValue(typ, tftypes.UnknownValue)
	}
	return tftypes.NewValue(typ, v)
}

func woiNullAttrs(ot tftypes.Object) map[string]tftypes.Value {
	m := map[string]tftypes.Value{}
	for n, at := range ot.AttributeTypes {
		m[n] = tftypes.NewValue(at, nil)
	}
	return m
}

func woiFieldsValue(ft tftypes.List, fs []woiField, null bool) tftypes.Value {
	if null {
		return tftypes.NewValue(ft, nil)
	}
	fet := ft.ElementType.(tftypes.Object)
	var out []tftypes.Value
	for _, f := range fs {
		fv := woiNullAttrs(fet)
		fv["key"] = tftypes.NewValue(tftypes.String, f.key)
		fv["value"] = woiVal(tftypes.String, f.value)
		fv["is_sensitive"] = woiVal(tftypes.Bool, f.sens)
		out = append(out, tftypes.NewValue(fet, fv))
	}
	return tftypes.NewValue(ft, out)
}

func (h *woiEngine) creds(cs ...woiCred) tftypes.Value {
	lt := h.typ.AttributeTypes["credentials"].(tftypes.List)
	et := lt.ElementType.(tftypes.Object)
	ft := et.AttributeTypes["credential_fields"].(tftypes.List)
	var out []tftypes.Value
	for _, c := range cs {
		ev := woiNullAttrs(et)
		ev["name"] = tftypes.NewValue(tftypes.String, c.name)
		ev["credential_fields"] = woiFieldsValue(ft, c.fields, c.nullFields)
		out = append(out, tftypes.NewValue(et, ev))
	}
	return tftypes.NewValue(lt, out)
}

func (h *woiEngine) sysCred(name string, fs ...woiField) tftypes.Value {
	ot := h.typ.AttributeTypes["system_credential"].(tftypes.Object)
	ft := ot.AttributeTypes["credential_fields"].(tftypes.List)
	ov := woiNullAttrs(ot)
	ov["name"] = tftypes.NewValue(tftypes.String, name)
	ov["credential_fields"] = woiFieldsValue(ft, fs, fs == nil)
	return tftypes.NewValue(ot, ov)
}

func woiNum(n int) tftypes.Value { return tftypes.NewValue(tftypes.Number, n) }

// obj builds a resource value: name "p-wo", everything else null unless set.
func (h *woiEngine) obj(set map[string]tftypes.Value) tftypes.Value {
	vals := woiNullAttrs(h.typ)
	vals["name"] = tftypes.NewValue(tftypes.String, "p-wo")
	for k, v := range set {
		vals[k] = v
	}
	return tftypes.NewValue(h.typ, vals)
}

// planOf is the config with every write-only attribute nulled (as the
// framework does) and id set to id (nil = unknown).
func (h *woiEngine) planOf(cfg tftypes.Value, id any) tftypes.Value {
	var m map[string]tftypes.Value
	if err := cfg.As(&m); err != nil {
		h.t.Fatal(err)
	}
	out := map[string]tftypes.Value{}
	for k, v := range m {
		out[k] = v
	}
	for _, a := range h.r.spec.Attributes {
		if a.WriteOnly {
			out[a.Name] = tftypes.NewValue(h.typ.AttributeTypes[a.Name], nil)
		}
	}
	if id == nil {
		out["id"] = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
	} else {
		out["id"] = tftypes.NewValue(tftypes.String, id)
	}
	return tftypes.NewValue(h.typ, out)
}

// ── calls ─────────────────────────────────────────────────────────────────────

func (h *woiEngine) create(cfg tftypes.Value) diag.Diagnostics {
	return h.createWithPlan(cfg, h.planOf(cfg, nil))
}

func (h *woiEngine) createWithPlan(cfg, plan tftypes.Value) diag.Diagnostics {
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: h.sch}}
	h.r.Create(context.Background(), resource.CreateRequest{
		Config: tfsdk.Config{Schema: h.sch, Raw: cfg},
		Plan:   tfsdk.Plan{Schema: h.sch, Raw: plan},
	}, resp)
	return resp.Diagnostics
}

// createState runs Create and returns its state too.
func (h *woiEngine) createState(cfg tftypes.Value) (tftypes.Value, diag.Diagnostics) {
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: h.sch}}
	h.r.Create(context.Background(), resource.CreateRequest{
		Config: tfsdk.Config{Schema: h.sch, Raw: cfg},
		Plan:   tfsdk.Plan{Schema: h.sch, Raw: h.planOf(cfg, nil)},
	}, resp)
	return resp.State.Raw, resp.Diagnostics
}

// update runs Update from prior state to cfg (plan = cfg minus write-only).
func (h *woiEngine) update(prior, cfg tftypes.Value) diag.Diagnostics {
	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: h.sch}}
	h.r.Update(context.Background(), resource.UpdateRequest{
		Config: tfsdk.Config{Schema: h.sch, Raw: cfg},
		Plan:   tfsdk.Plan{Schema: h.sch, Raw: h.planOf(cfg, "prov-1")},
		State:  tfsdk.State{Schema: h.sch, Raw: prior},
	}, resp)
	return resp.Diagnostics
}

func (h *woiEngine) read(prior tftypes.Value, get map[string]any) (tftypes.Value, diag.Diagnostics) {
	h.mu.Lock()
	h.get = get
	h.mu.Unlock()
	resp := &resource.ReadResponse{State: tfsdk.State{Schema: h.sch, Raw: prior}}
	h.r.Read(context.Background(), resource.ReadRequest{State: tfsdk.State{Schema: h.sch, Raw: prior}}, resp)
	return resp.State.Raw, resp.Diagnostics
}

// prior is a state value with id prov-1.
func (h *woiEngine) prior(set map[string]tftypes.Value) tftypes.Value {
	set["id"] = tftypes.NewValue(tftypes.String, "prov-1")
	return h.obj(set)
}

// ── body assertions ───────────────────────────────────────────────────────────

// woiBodyNames are the body keys a target resolves to.
type woiBodyNames struct{ target, name, fields, key, value, sens string }

var woiCredNames = woiBodyNames{"credentials", "name", "dataEx", "key", "value", "isSensitive"}

var woiSysCredNames = woiBodyNames{"systemCredential", "name", "dataEx", "key", "value", "isSensitive"}

// woiBodyField returns the body field object at target[name=cred].fields[key=field]
// (object target when cred == "").
func woiBodyField(t *testing.T, body map[string]any, k woiBodyNames, cred, field string) map[string]any {
	t.Helper()
	var holder map[string]any
	if cred == "" {
		holder, _ = body[k.target].(map[string]any)
	} else {
		list, _ := body[k.target].([]any)
		for _, e := range list {
			if m, ok := e.(map[string]any); ok && m[k.name] == cred {
				holder = m
			}
		}
	}
	if holder == nil {
		t.Fatalf("body has no %s element %q: %v", k.target, cred, body)
	}
	fs, _ := holder[k.fields].([]any)
	for _, f := range fs {
		if m, ok := f.(map[string]any); ok && m[k.key] == field {
			return m
		}
	}
	t.Fatalf("body %s[%q].%s has no key %q: %v", k.target, cred, k.fields, field, holder)
	return nil
}

// woiWantSent asserts the pair carries want and isSensitive=true.
func woiWantSent(t *testing.T, body map[string]any, k woiBodyNames, cred, field, want string) {
	t.Helper()
	f := woiBodyField(t, body, k, cred, field)
	if f[k.value] != want {
		t.Errorf("%s[%q].%s[%q].%s = %v, want the write-only map value %q", k.target, cred, k.fields, field, k.value, f[k.value], want)
	}
	if f[k.sens] != true {
		t.Errorf("%s[%q].%s[%q].%s = %v, want true on every injected element", k.target, cred, k.fields, field, k.sens, f[k.sens])
	}
}

// woiWantNotSent asserts the pair carries no value key at all.
func woiWantNotSent(t *testing.T, body map[string]any, k woiBodyNames, cred, field string) {
	t.Helper()
	f := woiBodyField(t, body, k, cred, field)
	if v, ok := f[k.value]; ok {
		t.Errorf("%s[%q].%s[%q] must carry no %s (not selected for this update), got %v", k.target, cred, k.fields, field, k.value, v)
	}
}

const woiCredAttr = "credential_values_wo"

const woiSysCredAttr = "system_credential_values_wo"

// woiWantKeyErr asserts an error diagnostic names the attribute and the exact
// map key, and that no HTTP request reached the backend.
func woiWantKeyErr(t *testing.T, h *woiEngine, diags diag.Diagnostics, attr, key string) {
	t.Helper()
	if !diags.HasError() {
		t.Fatalf("expected an error naming %s[%q] before any HTTP call; got no error, requests: %v", attr, key, h.requests())
	}
	found := false
	for _, d := range diags.Errors() {
		txt := d.Summary() + " " + d.Detail()
		if strings.Contains(txt, attr) && (strings.Contains(txt, `"`+key+`"`) || strings.Contains(txt, fmt.Sprintf("%q", key))) {
			found = true
		}
	}
	if !found {
		t.Errorf("no error diagnostic names %s and the exact key %q: %v", attr, key, diags)
	}
	for _, r := range h.requests() {
		if r.method == http.MethodPost || r.method == http.MethodPut {
			t.Errorf("a %s was sent although injection failed: %v", r.method, r.body)
		}
	}
}

func woiNoErr(t *testing.T, diags diag.Diagnostics) {
	t.Helper()
	if diags.HasError() {
		t.Fatalf("unexpected error: %v", diags)
	}
}

// ── state assertions ──────────────────────────────────────────────────────────

// woiStateValue returns credentials[name=cred].credential_fields[key=field].value
// (system_credential when cred == "") from a state value.
func woiStateValue(t *testing.T, st tftypes.Value, cred, field string) tftypes.Value {
	t.Helper()
	var holder map[string]tftypes.Value
	if cred == "" {
		_ = attrOf(st, "system_credential").As(&holder)
	} else {
		var list []tftypes.Value
		_ = attrOf(st, "credentials").As(&list)
		for _, e := range list {
			var m map[string]tftypes.Value
			_ = e.As(&m)
			var n string
			if m["name"].IsKnown() && !m["name"].IsNull() {
				_ = m["name"].As(&n)
			}
			if n == cred {
				holder = m
			}
		}
	}
	if holder == nil {
		t.Fatalf("state has no credential %q: %v", cred, st)
	}
	var fs []tftypes.Value
	_ = holder["credential_fields"].As(&fs)
	for _, f := range fs {
		var m map[string]tftypes.Value
		_ = f.As(&m)
		var k string
		_ = m["key"].As(&k)
		if k == field {
			return m["value"]
		}
	}
	t.Fatalf("state credential %q has no field %q", cred, field)
	return tftypes.Value{}
}
