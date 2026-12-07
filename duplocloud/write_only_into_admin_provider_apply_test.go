package duplocloud

// DUPLOAI-3043 L2 attack round 1 (after d4e86fe): the REAL embedded
// admin_provider.json (loadResourceSpecs, not the fixture) served through the
// production dynamicResource on protocol v6, with an echoing fake backend on a
// non-default host + context path. Pins what d4e86fe adds to the shipped
// resource before L3/L4 land:
//   - the four new attributes never reach a request under their own names,
//     never become URL segments, and the secret only ever appears (once L3
//     lands) at credentials[name].dataEx[key].value / systemCredential.dataEx;
//   - the versions survive read-back (no apiPath, must keep prior);
//   - a version-only change is an in-place update (no RequiresReplace) that
//     sends a PUT and records the new version;
//   - released v0.7.0 admin_provider state (no new keys) upgrades.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/duplocloud/terraform-provider-duploai/duplosdk"
)

// newWOIRealAP serves the embedded admin_provider spec; the served schema is
// also registered under woiAtkType so the shared woiAtk helpers type values
// from the real resource schema.
func newWOIRealAP(t *testing.T, be *woiEchoBackend) *woiAtk {
	t.Helper()
	return newWOIRealAPWith(t, be.handle)
}

// newWOIRealAPWith serves the embedded admin_provider spec against handler on
// a non-default host with a /ctx/ context path.
func newWOIRealAPWith(t *testing.T, handler http.HandlerFunc) *woiAtk {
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
	srv, err := providerserver.NewProtocol6WithError(&woiAtkProvider{spec: *spec, client: client})()
	if err != nil {
		t.Fatal(err)
	}
	r := &woiAtk{t: t, ctx: context.Background(), srv: srv, hits: hits}
	if r.schema, err = srv.GetProviderSchema(r.ctx, &tfprotov6.GetProviderSchemaRequest{}); err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(r.schema.Diagnostics); e != "" {
		t.Fatalf("GetProviderSchema: %s", e)
	}
	rs := r.schema.ResourceSchemas[woiAPType]
	if rs == nil {
		t.Fatalf("%s not served", woiAPType)
	}
	r.schema.ResourceSchemas[woiAtkType] = rs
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
// than a dataEx[].value of credentials[]/systemCredential (the L3 target).
func woiSecretOnlyAtTarget(t *testing.T, rq string, body map[string]any) {
	t.Helper()
	strip := func(holder any) {
		h, _ := holder.(map[string]any)
		if h == nil {
			return
		}
		fs, _ := h["dataEx"].([]any)
		for _, f := range fs {
			if fm, ok := f.(map[string]any); ok && fm["value"] == woiAtkSecret {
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
	if strings.Contains(string(rest), woiAtkSecret) {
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
		if strings.Contains(uri, woiAtkSecret) || strings.Contains(uri, "_wo") {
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

func woiRealSysCred(a *woiAtk, name, key string) tftypes.Value {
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
	if _, ok := ot.AttributeTypes["name"]; ok {
		ov["name"] = tftypes.NewValue(tftypes.String, name)
	}
	ov["credential_fields"] = tftypes.NewValue(ft, []tftypes.Value{tftypes.NewValue(fet, fv)})
	return tftypes.NewValue(ot, ov)
}

func woiRealCfg(a *woiAtk, credVer, sysVer int) tftypes.Value {
	mapT := tftypes.Map{ElementType: tftypes.String}
	return a.obj(map[string]tftypes.Value{
		"name":                                tftypes.NewValue(tftypes.String, "p-real"),
		"type":                                tftypes.NewValue(tftypes.String, "aws"),
		"credentials":                         a.woiCreds("prod-eu", "secret_key"),
		"system_credential":                   woiRealSysCred(a, "sys-cred-x", "token"),
		"credential_values_wo":                woiStrMap("prod-eu/secret_key", woiAtkSecret),
		"credential_values_wo_version":        tftypes.NewValue(tftypes.Number, credVer),
		"system_credential_values_wo":         tftypes.NewValue(mapT, map[string]tftypes.Value{"token": tftypes.NewValue(tftypes.String, woiAtkSecret)}),
		"system_credential_values_wo_version": tftypes.NewValue(tftypes.Number, sysVer),
	})
}

// woiRealPlanApply runs Plan+Apply from prior (state dv or null) to cfgVal and
// returns the planned response and the apply response.
func woiRealPlanApply(t *testing.T, a *woiAtk, prior *tfprotov6.DynamicValue, priorPriv []byte, cfgVal tftypes.Value) (*tfprotov6.PlanResourceChangeResponse, *tfprotov6.ApplyResourceChangeResponse) {
	t.Helper()
	cfg := a.dv(cfgVal)
	proposed := cfg
	if pv, _ := prior.Unmarshal(a.typ()); !pv.IsNull() {
		proposed = qaAdvProposedWOI(t, a, pv, cfgVal)
	}
	pr, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName: woiAPType, PriorState: prior, PriorPrivate: priorPriv, ProposedNewState: proposed, Config: cfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(pr.Diagnostics); e != "" {
		t.Fatalf("plan: %s", e)
	}
	woiNoSecret(t, "planned state", woiStateJSON(t, a, pr.PlannedState), pr.PlannedPrivate)
	ar, err := a.srv.ApplyResourceChange(a.ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName: woiAPType, PriorState: prior, PlannedState: pr.PlannedState, Config: cfg,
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

// ATTACK L2-R1: create on the real admin_provider with both maps, both
// versions, non-default credential/system names: no request carries a key
// derived from the four new attributes, no URL segment, the secret only at the
// injection target; state keeps maps null and versions 3/7; refresh keeps the
// versions; same-config plan converges.
func TestWOIRealAP_L2_CreateRefreshNeverSendsNewAttrs(t *testing.T) {
	t.Parallel()
	be := &woiEchoBackend{}
	a := newWOIRealAP(t, be)
	cfgVal := woiRealCfg(a, 3, 7)
	null := a.dv(tftypes.NewValue(a.typ(), nil))
	_, ar := woiRealPlanApply(t, a, null, nil, cfgVal)
	ns := woiPlanned(t, a, ar.NewState)
	for n, want := range map[string]int{"credential_values_wo_version": 3, "system_credential_values_wo_version": 7} {
		if !ns[n].Equal(tftypes.NewValue(tftypes.Number, want)) {
			t.Errorf("%s in state = %v, want %d", n, ns[n], want)
		}
	}
	for _, n := range []string{"credential_values_wo", "system_credential_values_wo"} {
		if !ns[n].IsNull() {
			t.Errorf("state stores %s", n)
		}
	}
	lg := be.log()
	if len(lg) == 0 || !strings.HasPrefix(lg[0], "POST ") {
		t.Fatalf("create did not POST: %v", lg)
	}
	woiCheckRequests(t, lg)

	rr, err := a.srv.ReadResource(a.ctx, &tfprotov6.ReadResourceRequest{TypeName: woiAPType, CurrentState: ar.NewState, Private: ar.Private})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(rr.Diagnostics); e != "" {
		t.Fatalf("read: %s", e)
	}
	woiNoSecret(t, "refreshed state", woiStateJSON(t, a, rr.NewState), rr.Private)
	rs := woiPlanned(t, a, rr.NewState)
	for _, n := range woiAPNewAttrs {
		if !rs[n].Equal(ns[n]) {
			t.Errorf("refresh changed %s: %v -> %v", n, ns[n], rs[n])
		}
	}
	refreshed, _ := rr.NewState.Unmarshal(a.typ())
	pr2, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName: woiAPType, PriorState: rr.NewState, PriorPrivate: rr.Private,
		ProposedNewState: qaAdvProposedWOI(t, a, refreshed, cfgVal), Config: a.dv(cfgVal),
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(pr2.Diagnostics); e != "" {
		t.Fatalf("second plan: %s", e)
	}
	if p2, _ := pr2.PlannedState.Unmarshal(a.typ()); !p2.Equal(refreshed) {
		diffs, _ := refreshed.Diff(p2)
		var ps []string
		for _, d := range diffs {
			ps = append(ps, d.Path.String())
		}
		t.Errorf("same config after apply+refresh must plan no change; differing paths: %v", ps)
	}
}

// ATTACK L2-R2: a version-only change (credential 3->4, then system 7->2,
// lower) on the real resource is an in-place update: no RequiresReplace, a PUT
// reaches the backend (writeOnlyVersionChanged must report it, or the Update
// no-op skip silently drops the rotation), the new version is recorded and the
// other version is untouched. No request carries a new-attribute key.
func TestWOIRealAP_L2_VersionOnlyChangeIsInPlacePut(t *testing.T) {
	t.Parallel()
	be := &woiEchoBackend{}
	a := newWOIRealAP(t, be)
	null := a.dv(tftypes.NewValue(a.typ(), nil))
	_, ar := woiRealPlanApply(t, a, null, nil, woiRealCfg(a, 3, 7))
	state, priv := ar.NewState, ar.Private
	for _, step := range []struct {
		name          string
		credV, sysV   int
		changed, kept string
	}{
		{"credential 3->4", 4, 7, "credential_values_wo_version", "system_credential_values_wo_version"},
		{"system 7->2 (lower)", 4, 2, "system_credential_values_wo_version", "credential_values_wo_version"},
	} {
		before := len(be.log())
		prevState := woiPlanned(t, a, state)
		pr, ar2 := woiRealPlanApply(t, a, state, priv, woiRealCfg(a, step.credV, step.sysV))
		if len(pr.RequiresReplace) != 0 {
			t.Errorf("%s: plan requires replace: %v", step.name, pr.RequiresReplace)
		}
		lg := be.log()[before:]
		puts := 0
		for _, rq := range lg {
			if strings.HasPrefix(rq, "PUT ") {
				puts++
			}
			if strings.HasPrefix(rq, "POST ") || strings.HasPrefix(rq, "DELETE ") {
				t.Errorf("%s: version-only change sent %s", step.name, strings.SplitN(rq, " ", 3)[:2])
			}
		}
		if puts != 1 {
			t.Errorf("%s: want exactly one PUT for a version-only change, got %d: %v", step.name, puts, lg)
		}
		woiCheckRequests(t, lg)
		ns := woiPlanned(t, a, ar2.NewState)
		want := map[string]int{"credential_values_wo_version": step.credV, "system_credential_values_wo_version": step.sysV}
		for n, w := range want {
			if !ns[n].Equal(tftypes.NewValue(tftypes.Number, w)) {
				t.Errorf("%s: %s = %v, want %d", step.name, n, ns[n], w)
			}
		}
		if !ns[step.kept].Equal(prevState[step.kept]) {
			t.Errorf("%s: %s changed %v -> %v", step.name, step.kept, prevState[step.kept], ns[step.kept])
		}
		if !ns["id"].Equal(prevState["id"]) {
			t.Errorf("%s: id changed %v -> %v", step.name, prevState["id"], ns["id"])
		}
		state, priv = ar2.NewState, ar2.Private
	}
}

// ATTACK L2-R3: state persisted by v0.7.0 for the real admin_provider (every
// released attribute, a plaintext credential value, none of the four new keys)
// upgrades with the new attributes null and the plaintext value kept.
func TestWOIRealAP_L2_ReleasedV070StateUpgrades(t *testing.T) {
	t.Parallel()
	a := newWOIRealAP(t, &woiEchoBackend{})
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
		TypeName: woiAPType, Version: 0, RawState: &tfprotov6.RawState{JSON: raw},
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(ur.Diagnostics); e != "" {
		t.Fatalf("upgrade of v0.7.0 admin_provider state: %s", e)
	}
	st := woiPlanned(t, a, ur.UpgradedState)
	for _, n := range woiAPNewAttrs {
		if !st[n].IsNull() {
			t.Errorf("upgraded %s = %v, want null", n, st[n])
		}
	}
	if !strings.Contains(st["credentials"].String(), "legacy-plain") {
		t.Errorf("upgrade lost the released plaintext credential value: %v", st["credentials"])
	}
}
