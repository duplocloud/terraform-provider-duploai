package duplocloud

// DUPLOAI-3043 layer L3 harness: write_only.go helpers (split, resolve from
// apiPaths, inject-or-error, send selection, read guard) driven through the
// REAL dynamicResource Create / Update / Read methods, called directly (no
// terraform CLI, no protocol server), against a recording fake backend on a
// non-default host + context path. Nothing here re-implements the logic under
// test: the body assertions read the captured HTTP request, the state
// assertions read the state the engine produced.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/duplocloud/terraform-provider-duploai/duplosdk"
)

const woi3Secret = "AKIA-L3-s3cr3t"

// woi3Unknown marks a value that must be built as unknown.
type woi3UnknownT struct{}

var woi3Unknown = woi3UnknownT{}

type woi3Req struct {
	method, uri string
	body        map[string]any
}

// woi3 is a dynamicResource plus a recording backend. POST/PUT bodies are
// stored (id prov-1) and echoed on GET unless get is set.
type woi3 struct {
	t   *testing.T
	r   *dynamicResource
	sch schema.Schema
	typ tftypes.Object

	mu     sync.Mutex
	reqs   []woi3Req
	stored map[string]any
	get    map[string]any
}

var (
	woi3RealOnce sync.Once
	woi3RealSpec ResourceSpec
	woi3RealErr  error
)

func woi3AdminProviderSpec(t *testing.T) ResourceSpec {
	t.Helper()
	woi3RealOnce.Do(func() {
		specs, err := loadResourceSpecs()
		if err != nil {
			woi3RealErr = err
			return
		}
		for i := range specs {
			if specs[i].Name == "admin_provider" {
				woi3RealSpec = specs[i]
				return
			}
		}
		woi3RealErr = io.ErrUnexpectedEOF
	})
	if woi3RealErr != nil {
		t.Fatalf("admin_provider spec: %v", woi3RealErr)
	}
	return woi3RealSpec
}

// newWOI3Real serves the embedded admin_provider spec.
func newWOI3Real(t *testing.T) *woi3 { return newWOI3(t, woi3AdminProviderSpec(t)) }

// newWOI3Fixture serves the L1 fixture (admin_provider-shaped base attrs or
// the given base) with both write-only maps, plus top-level spec extras.
func newWOI3Fixture(t *testing.T, specExtra map[string]any, base []any) *woi3 {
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
		t.Fatalf("fixture spec must pass L1 validation: %v", err)
	}
	return newWOI3(t, spec)
}

func newWOI3(t *testing.T, spec ResourceSpec) *woi3 {
	t.Helper()
	h := &woi3{t: t}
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

func (h *woi3) handle(w http.ResponseWriter, rq *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	raw, _ := io.ReadAll(rq.Body)
	rec := woi3Req{method: rq.Method, uri: rq.URL.RequestURI()}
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

func (h *woi3) requests() []woi3Req {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]woi3Req(nil), h.reqs...)
}

// writes returns the captured POST/PUT requests.
func (h *woi3) writes() []woi3Req {
	var out []woi3Req
	for _, r := range h.requests() {
		if r.method == http.MethodPost || r.method == http.MethodPut {
			out = append(out, r)
		}
	}
	return out
}

func (h *woi3) lastWrite(method string) map[string]any {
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

type woi3F struct {
	key   string
	value any // nil = null, string, woi3Unknown
	sens  any // nil = null, bool, woi3Unknown
}

type woi3C struct {
	name       string
	fields     []woi3F
	nullFields bool
}

func woi3Val(typ tftypes.Type, v any) tftypes.Value {
	if v == nil {
		return tftypes.NewValue(typ, nil)
	}
	if _, ok := v.(woi3UnknownT); ok {
		return tftypes.NewValue(typ, tftypes.UnknownValue)
	}
	return tftypes.NewValue(typ, v)
}

func woi3NullObj(ot tftypes.Object) map[string]tftypes.Value {
	m := map[string]tftypes.Value{}
	for n, at := range ot.AttributeTypes {
		m[n] = tftypes.NewValue(at, nil)
	}
	return m
}

func woi3Fields(ft tftypes.List, fs []woi3F, null bool) tftypes.Value {
	if null {
		return tftypes.NewValue(ft, nil)
	}
	fet := ft.ElementType.(tftypes.Object)
	var out []tftypes.Value
	for _, f := range fs {
		fv := woi3NullObj(fet)
		fv["key"] = tftypes.NewValue(tftypes.String, f.key)
		fv["value"] = woi3Val(tftypes.String, f.value)
		fv["is_sensitive"] = woi3Val(tftypes.Bool, f.sens)
		out = append(out, tftypes.NewValue(fet, fv))
	}
	return tftypes.NewValue(ft, out)
}

func (h *woi3) creds(cs ...woi3C) tftypes.Value {
	lt := h.typ.AttributeTypes["credentials"].(tftypes.List)
	et := lt.ElementType.(tftypes.Object)
	ft := et.AttributeTypes["credential_fields"].(tftypes.List)
	var out []tftypes.Value
	for _, c := range cs {
		ev := woi3NullObj(et)
		ev["name"] = tftypes.NewValue(tftypes.String, c.name)
		ev["credential_fields"] = woi3Fields(ft, c.fields, c.nullFields)
		out = append(out, tftypes.NewValue(et, ev))
	}
	return tftypes.NewValue(lt, out)
}

func (h *woi3) sysCred(name string, fs ...woi3F) tftypes.Value {
	ot := h.typ.AttributeTypes["system_credential"].(tftypes.Object)
	ft := ot.AttributeTypes["credential_fields"].(tftypes.List)
	ov := woi3NullObj(ot)
	ov["name"] = tftypes.NewValue(tftypes.String, name)
	ov["credential_fields"] = woi3Fields(ft, fs, fs == nil)
	return tftypes.NewValue(ot, ov)
}

func woi3Map(kv ...string) tftypes.Value {
	m := map[string]tftypes.Value{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = tftypes.NewValue(tftypes.String, kv[i+1])
	}
	return tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, m)
}

func woi3Num(n int) tftypes.Value { return tftypes.NewValue(tftypes.Number, n) }

// obj builds a resource value: name "p-l3", everything else null unless set.
func (h *woi3) obj(set map[string]tftypes.Value) tftypes.Value {
	vals := woi3NullObj(h.typ)
	vals["name"] = tftypes.NewValue(tftypes.String, "p-l3")
	for k, v := range set {
		vals[k] = v
	}
	return tftypes.NewValue(h.typ, vals)
}

// planOf is the config with every write-only attribute nulled (as the
// framework does) and id set to id (nil = unknown).
func (h *woi3) planOf(cfg tftypes.Value, id any) tftypes.Value {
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

func (h *woi3) create(cfg tftypes.Value) diag.Diagnostics {
	return h.createWithPlan(cfg, h.planOf(cfg, nil))
}

func (h *woi3) createWithPlan(cfg, plan tftypes.Value) diag.Diagnostics {
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: h.sch}}
	h.r.Create(context.Background(), resource.CreateRequest{
		Config: tfsdk.Config{Schema: h.sch, Raw: cfg},
		Plan:   tfsdk.Plan{Schema: h.sch, Raw: plan},
	}, resp)
	return resp.Diagnostics
}

// createState runs Create and returns its state too.
func (h *woi3) createState(cfg tftypes.Value) (tftypes.Value, diag.Diagnostics) {
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: h.sch}}
	h.r.Create(context.Background(), resource.CreateRequest{
		Config: tfsdk.Config{Schema: h.sch, Raw: cfg},
		Plan:   tfsdk.Plan{Schema: h.sch, Raw: h.planOf(cfg, nil)},
	}, resp)
	return resp.State.Raw, resp.Diagnostics
}

// update runs Update from prior state to cfg (plan = cfg minus write-only).
func (h *woi3) update(prior, cfg tftypes.Value) diag.Diagnostics {
	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: h.sch}}
	h.r.Update(context.Background(), resource.UpdateRequest{
		Config: tfsdk.Config{Schema: h.sch, Raw: cfg},
		Plan:   tfsdk.Plan{Schema: h.sch, Raw: h.planOf(cfg, "prov-1")},
		State:  tfsdk.State{Schema: h.sch, Raw: prior},
	}, resp)
	return resp.Diagnostics
}

func (h *woi3) read(prior tftypes.Value, get map[string]any) (tftypes.Value, diag.Diagnostics) {
	h.mu.Lock()
	h.get = get
	h.mu.Unlock()
	resp := &resource.ReadResponse{State: tfsdk.State{Schema: h.sch, Raw: prior}}
	h.r.Read(context.Background(), resource.ReadRequest{State: tfsdk.State{Schema: h.sch, Raw: prior}}, resp)
	return resp.State.Raw, resp.Diagnostics
}

// prior is a state value with id prov-1.
func (h *woi3) prior(set map[string]tftypes.Value) tftypes.Value {
	set["id"] = tftypes.NewValue(tftypes.String, "prov-1")
	return h.obj(set)
}

// ── body assertions ───────────────────────────────────────────────────────────

// woi3Keys are the body keys a target resolves to.
type woi3Keys struct{ target, name, fields, key, value, sens string }

var woi3APKeys = woi3Keys{"credentials", "name", "dataEx", "key", "value", "isSensitive"}
var woi3APSysKeys = woi3Keys{"systemCredential", "name", "dataEx", "key", "value", "isSensitive"}

// woi3BodyField returns the body field object at target[name=cred].fields[key=field]
// (object target when cred == "").
func woi3BodyField(t *testing.T, body map[string]any, k woi3Keys, cred, field string) map[string]any {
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

// woi3WantSent asserts the pair carries want and isSensitive=true.
func woi3WantSent(t *testing.T, body map[string]any, k woi3Keys, cred, field, want string) {
	t.Helper()
	f := woi3BodyField(t, body, k, cred, field)
	if f[k.value] != want {
		t.Errorf("%s[%q].%s[%q].%s = %v, want the write-only map value %q", k.target, cred, k.fields, field, k.value, f[k.value], want)
	}
	if f[k.sens] != true {
		t.Errorf("%s[%q].%s[%q].%s = %v, want true on every injected element", k.target, cred, k.fields, field, k.sens, f[k.sens])
	}
}

// woi3WantNotSent asserts the pair carries no value key at all.
func woi3WantNotSent(t *testing.T, body map[string]any, k woi3Keys, cred, field string) {
	t.Helper()
	f := woi3BodyField(t, body, k, cred, field)
	if v, ok := f[k.value]; ok {
		t.Errorf("%s[%q].%s[%q] must carry no %s (not selected for this update), got %v", k.target, cred, k.fields, field, k.value, v)
	}
}

// woi3WantKeyErr asserts an error diagnostic names the attribute and the exact
// map key, and that no HTTP request reached the backend.
func woi3WantKeyErr(t *testing.T, h *woi3, diags diag.Diagnostics, attr, key string) {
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

func woi3NoErr(t *testing.T, diags diag.Diagnostics) {
	t.Helper()
	if diags.HasError() {
		t.Fatalf("unexpected error: %v", diags)
	}
}

// ── state assertions ──────────────────────────────────────────────────────────

// woi3StateValue returns credentials[name=cred].credential_fields[key=field].value
// (system_credential when cred == "") from a state value.
func woi3StateValue(t *testing.T, st tftypes.Value, cred, field string) tftypes.Value {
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
