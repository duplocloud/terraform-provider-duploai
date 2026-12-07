package duplocloud

// DUPLOAI-3043 layer L2, Red attack round 1 (after F-59): the write-only
// map(string) through apply / read / import / state upgrade on the real
// protocol server, with an echoing fake backend on a non-default host and
// context path. These pin the L2 guarantees that must hold for every later
// layer: the map is never persisted in state or private state, is never sent
// under its own name or as a URL segment, and released (v0.7.0) state without
// the four new attributes still decodes.

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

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

const woiAtkSecret = "s3cr3t-AKIA-L2-apply"

// woiNoSecret fails when the secret appears in any of the given byte blobs.
func woiNoSecret(t *testing.T, where string, blobs ...[]byte) {
	t.Helper()
	for _, b := range blobs {
		if strings.Contains(string(b), woiAtkSecret) {
			t.Errorf("%s carries the write-only secret: %s", where, b)
		}
	}
}

func woiStateJSON(t *testing.T, a *woiAtk, d *tfprotov6.DynamicValue) []byte {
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

// ATTACK L2-A4: create through Plan+Apply with credential_values_wo and
// system_credential_values_wo set. New state (and private state) holds both
// maps null and the versions as configured; no request is ever sent with a
// body key or URL segment named after the map or carrying its value outside
// the injection target; read-back keeps the maps null and the next plan with
// the same config converges.
func TestWOIAttack_L2_ApplyNeverPersistsOrLeaksMap(t *testing.T) {
	t.Parallel()
	be := &woiEchoBackend{}
	a := newWOIAtkWith(t, nil, be.handle)
	mapT := tftypes.Map{ElementType: tftypes.String}
	cfgVal := a.obj(map[string]tftypes.Value{
		"name":                                tftypes.NewValue(tftypes.String, "p1"),
		"credentials":                         a.woiCreds("prod-eu", "secret_key"),
		"credential_values_wo":                woiStrMap("prod-eu/secret_key", woiAtkSecret),
		"credential_values_wo_version":        tftypes.NewValue(tftypes.Number, 3),
		"system_credential":                   a.woiSysCred("sys", "token"),
		"system_credential_values_wo":         tftypes.NewValue(mapT, map[string]tftypes.Value{"token": tftypes.NewValue(tftypes.String, woiAtkSecret)}),
		"system_credential_values_wo_version": tftypes.NewValue(tftypes.Number, 7),
	})
	cfg := a.dv(cfgVal)
	prior := a.dv(tftypes.NewValue(a.typ(), nil))
	pr, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName: woiAtkType, PriorState: prior, ProposedNewState: cfg, Config: cfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(pr.Diagnostics); e != "" {
		t.Fatalf("plan: %s", e)
	}
	woiNoSecret(t, "planned state", woiStateJSON(t, a, pr.PlannedState), pr.PlannedPrivate)
	ar, err := a.srv.ApplyResourceChange(a.ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName: woiAtkType, PriorState: prior, PlannedState: pr.PlannedState, Config: cfg, PlannedPrivate: pr.PlannedPrivate,
	})
	if err != nil {
		t.Fatal(err)
	}
	// An apply-time error is acceptable only if it names the map (later layers
	// may reject); it must never echo the secret.
	for _, d := range ar.Diagnostics {
		woiNoSecret(t, "apply diagnostic", []byte(d.Summary+d.Detail))
	}
	if e := qaAdvErr(ar.Diagnostics); e != "" {
		t.Fatalf("apply: %s", e)
	}
	woiNoSecret(t, "new state", woiStateJSON(t, a, ar.NewState))
	ns := woiPlanned(t, a, ar.NewState)
	for _, n := range []string{"credential_values_wo", "system_credential_values_wo"} {
		if !ns[n].IsNull() {
			t.Errorf("new state stores %s: %v", n, ns[n])
		}
	}
	if v := ns["credential_values_wo_version"]; !v.Equal(tftypes.NewValue(tftypes.Number, 3)) {
		t.Errorf("credential_values_wo_version in state = %v, want 3", v)
	}
	if v := ns["system_credential_values_wo_version"]; !v.Equal(tftypes.NewValue(tftypes.Number, 7)) {
		t.Errorf("system_credential_values_wo_version in state = %v, want 7", v)
	}
	if v := ns["id"]; !v.Equal(tftypes.NewValue(tftypes.String, "prov-1")) {
		t.Errorf("id = %v, want prov-1", v)
	}
	woiNoSecret(t, "private state", ar.Private)
	if lg := be.log(); len(lg) == 0 || !strings.HasPrefix(lg[0], "POST ") {
		t.Fatalf("apply did not POST to the fake backend: %v", lg)
	}
	// The secret must reach both injection targets in the create body, with
	// isSensitive forced true (F-110 fix: system_credential is declared).
	{
		var body map[string]any
		if err := json.Unmarshal([]byte(strings.SplitN(be.log()[0], " ", 3)[2]), &body); err != nil {
			t.Fatalf("POST body not JSON: %v", err)
		}
		field := func(holder any) map[string]any {
			h, _ := holder.(map[string]any)
			de, _ := h["dataEx"].([]any)
			if len(de) != 1 {
				return nil
			}
			f, _ := de[0].(map[string]any)
			return f
		}
		creds, _ := body["credentials"].([]any)
		var cf map[string]any
		if len(creds) == 1 {
			cf = field(creds[0])
		}
		sf := field(body["systemCredential"])
		for where, f := range map[string]map[string]any{"credentials[0].dataEx[0]": cf, "systemCredential.dataEx[0]": sf} {
			if f == nil || f["value"] != woiAtkSecret || f["isSensitive"] != true {
				t.Errorf("POST %s = %v, want value=<secret> isSensitive=true", where, f)
			}
		}
	}
	for _, rq := range be.log() {
		if strings.Contains(rq, "credential_values_wo") || strings.Contains(rq, "_values_wo") {
			t.Errorf("request carries the write-only map under its own name: %s", rq)
		}
		if !strings.HasPrefix(strings.SplitN(rq, " ", 3)[1], "/ctx/v1/aiservicedesk/admin/data/Providers") {
			t.Errorf("request off the configured host context path: %s", rq)
		}
		uri := strings.SplitN(rq, " ", 3)[1]
		if strings.Contains(uri, woiAtkSecret) || strings.Contains(uri, "prod-eu") {
			t.Errorf("write-only map leaked into the URL: %s", uri)
		}
	}

	rr, err := a.srv.ReadResource(a.ctx, &tfprotov6.ReadResourceRequest{TypeName: woiAtkType, CurrentState: ar.NewState, Private: ar.Private})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(rr.Diagnostics); e != "" {
		t.Fatalf("read: %s", e)
	}
	woiNoSecret(t, "refreshed state", woiStateJSON(t, a, rr.NewState), rr.Private)
	rs := woiPlanned(t, a, rr.NewState)
	for _, n := range []string{"credential_values_wo", "system_credential_values_wo"} {
		if !rs[n].IsNull() {
			t.Errorf("refresh stores %s", n)
		}
	}
	for _, n := range []string{"credential_values_wo_version", "system_credential_values_wo_version"} {
		if !rs[n].Equal(ns[n]) {
			t.Errorf("refresh changed %s: %v -> %v (no apiPath: must keep prior)", n, ns[n], rs[n])
		}
	}
	refreshed, _ := rr.NewState.Unmarshal(a.typ())
	pr2, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName: woiAtkType, PriorState: rr.NewState, PriorPrivate: rr.Private,
		ProposedNewState: qaAdvProposedWOI(t, a, refreshed, cfgVal), Config: cfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(pr2.Diagnostics); e != "" {
		t.Fatalf("second plan: %s", e)
	}
	p2, _ := pr2.PlannedState.Unmarshal(a.typ())
	if !p2.Equal(refreshed) {
		diffs, _ := refreshed.Diff(p2)
		var ps []string
		for _, d := range diffs {
			ps = append(ps, d.Path.String())
		}
		t.Errorf("same config after apply+refresh must plan no change; differing paths: %v", ps)
	}
}

// ATTACK L2-A5: persisted state written by v0.7.0 (no credential_values_wo*,
// no system_credential_values_wo* keys) upgrades cleanly with the four new
// attributes null, and a refresh keeps them null.
func TestWOIAttack_L2_ReleasedStateWithoutNewAttrsUpgrades(t *testing.T) {
	t.Parallel()
	a := newWOIAtk(t, nil)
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
		TypeName: woiAtkType, Version: 0, RawState: &tfprotov6.RawState{JSON: raw},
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

// ATTACK L2-A6: import (ID only) + read leaves both maps and both versions
// null; the follow-up plan with the maps and versions configured is an
// in-place update (no RequiresReplace on any of the four), planned maps null.
func TestWOIAttack_L2_ImportThenPlanWithMapIsInPlace(t *testing.T) {
	t.Parallel()
	be := &woiEchoBackend{obj: map[string]any{"id": "prov-1", "name": "p1", "credentials": []any{
		map[string]any{"name": "prod-eu", "dataEx": []any{map[string]any{"key": "secret_key", "value": "", "isSensitive": true}}},
	}}}
	a := newWOIAtkWith(t, nil, be.handle)
	imp, err := a.srv.ImportResourceState(a.ctx, &tfprotov6.ImportResourceStateRequest{TypeName: woiAtkType, ID: "prov-1"})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(imp.Diagnostics); e != "" || len(imp.ImportedResources) != 1 {
		t.Fatalf("import: %s (%d resources)", e, len(imp.ImportedResources))
	}
	rr, err := a.srv.ReadResource(a.ctx, &tfprotov6.ReadResourceRequest{
		TypeName: woiAtkType, CurrentState: imp.ImportedResources[0].State, Private: imp.ImportedResources[0].Private,
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(rr.Diagnostics); e != "" {
		t.Fatalf("read after import: %s", e)
	}
	st := woiPlanned(t, a, rr.NewState)
	for _, n := range []string{"credential_values_wo", "credential_values_wo_version", "system_credential_values_wo", "system_credential_values_wo_version"} {
		if !st[n].IsNull() {
			t.Errorf("imported %s = %v, want null", n, st[n])
		}
	}
	refreshed, _ := rr.NewState.Unmarshal(a.typ())
	cfgVal := a.obj(map[string]tftypes.Value{
		"name":                         tftypes.NewValue(tftypes.String, "p1"),
		"credentials":                  a.woiCreds("prod-eu", "secret_key"),
		"credential_values_wo":         woiStrMap("prod-eu/secret_key", woiAtkSecret),
		"credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
	})
	pr, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName: woiAtkType, PriorState: rr.NewState, PriorPrivate: rr.Private,
		ProposedNewState: qaAdvProposedWOI(t, a, refreshed, cfgVal), Config: a.dv(cfgVal),
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(pr.Diagnostics); e != "" {
		t.Fatalf("plan after import: %s", e)
	}
	for _, rp := range pr.RequiresReplace {
		if strings.Contains(rp.String(), "_values_wo") {
			t.Errorf("plan after import replaces on %s", rp)
		}
	}
	p := woiPlanned(t, a, pr.PlannedState)
	if !p["credential_values_wo"].IsNull() {
		t.Errorf("planned credential_values_wo not null after import")
	}
	if !p["credential_values_wo_version"].Equal(tftypes.NewValue(tftypes.Number, 1)) {
		t.Errorf("planned version = %v, want 1", p["credential_values_wo_version"])
	}
	woiNoSecret(t, "plan after import", woiStateJSON(t, a, pr.PlannedState), pr.PlannedPrivate)
}

// ATTACK L2-A7: boundary states of the map at plan time. Empty map {},
// a null element value, an empty-string value, a whitespace key, a 1000-char
// key and a unicode key: each plans with the map null (never stored) and no
// secret in planned state; none panics or reaches the backend.
func TestWOIAttack_L2_PlanBoundaryMapStates(t *testing.T) {
	t.Parallel()
	a := newWOIAtk(t, nil)
	mapT := tftypes.Map{ElementType: tftypes.String}
	cases := map[string]tftypes.Value{
		"empty":      tftypes.NewValue(mapT, map[string]tftypes.Value{}),
		"null elem":  tftypes.NewValue(mapT, map[string]tftypes.Value{"prod-eu/secret_key": tftypes.NewValue(tftypes.String, nil)}),
		"blank":      woiStrMap("prod-eu/secret_key", ""),
		"ws key":     woiStrMap("   ", woiAtkSecret),
		"long key":   woiStrMap(strings.Repeat("k", 1000)+"/secret_key", woiAtkSecret),
		"unicode":    woiStrMap("prod-é/sécret_ключ", woiAtkSecret),
		"whole unkn": tftypes.NewValue(mapT, tftypes.UnknownValue),
	}
	for name, m := range cases {
		cfg := a.obj(map[string]tftypes.Value{
			"name":                         tftypes.NewValue(tftypes.String, "p1"),
			"credentials":                  a.woiCreds("prod-eu", "secret_key"),
			"credential_values_wo":         m,
			"credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
		})
		prior := tftypes.NewValue(a.typ(), nil)
		pr, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{
			TypeName: woiAtkType, PriorState: a.dv(prior), ProposedNewState: a.dv(cfg), Config: a.dv(cfg),
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if pr.PlannedState == nil {
			t.Logf("%s: rejected at plan: %s", name, qaAdvErr(pr.Diagnostics))
			// A plan-time error is acceptable for the bad states (later layers
			// validate keys/values); it must not echo the secret.
			for _, d := range pr.Diagnostics {
				woiNoSecret(t, name+" diagnostic", []byte(d.Summary+d.Detail))
			}
			continue
		}
		p := woiPlanned(t, a, pr.PlannedState)
		if !p["credential_values_wo"].IsNull() {
			t.Errorf("%s: planned credential_values_wo = %v, want null", name, p["credential_values_wo"])
		}
		woiNoSecret(t, name+" planned state", woiStateJSON(t, a, pr.PlannedState), pr.PlannedPrivate)
	}
	if n := a.hits.Load(); n != 0 {
		t.Errorf("plan reached the backend %d times", n)
	}
}

// woiSysCred is system_credential = {name, credential_fields = [{key}]} with
// value omitted, typed from the served schema.
func (a *woiAtk) woiSysCred(name, key string) tftypes.Value {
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
