package duplocloud

// DUPLOAI-3043 layer L3, Red attack round 1 (after 92f2143): the injection,
// send selection and read guard driven through the real admin_provider spec on
// the protocol server, against a fake backend on a non-default host with a
// context path. Attacks: per-map send rule across a lifecycle (no bump, bump
// one map, new field without bump), the opt-in body log, and concurrent
// applies on one provider instance.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-log/tflogtest"
)

// woiL3aCreds is credentials = [{name, credential_fields = [{key}...]}] with
// every value omitted, in the given credential order.
func woiL3aCreds(a *woiAtk, creds ...[]string) tftypes.Value {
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

// woiL3aField returns the dataEx element with key under the named credential
// (cred "" = systemCredential) of a JSON request body, or nil.
func woiL3aField(body map[string]any, cred, key string) map[string]any {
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

func woiL3aBody(t *testing.T, rq string) map[string]any {
	t.Helper()
	parts := strings.SplitN(rq, " ", 3)
	var body map[string]any
	if len(parts) < 3 || json.Unmarshal([]byte(parts[2]), &body) != nil {
		t.Fatalf("request has no JSON body: %s", rq)
	}
	return body
}

// woiL3aApply runs Plan+Apply from prior to cfgVal and fails on any error
// diagnostic; it returns the new state and private state, and asserts none of
// the given secrets is in planned/new state or private state.
func woiL3aApply(t *testing.T, a *woiAtk, prior *tfprotov6.DynamicValue, priv []byte, cfgVal tftypes.Value, secrets ...string) (*tfprotov6.DynamicValue, []byte) {
	t.Helper()
	cfg := a.dv(cfgVal)
	proposed := cfg
	if pv, _ := prior.Unmarshal(a.typ()); !pv.IsNull() {
		proposed = qaAdvProposedWOI(t, a, pv, cfgVal)
	}
	pr, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName: woiAPType, PriorState: prior, PriorPrivate: priv, ProposedNewState: proposed, Config: cfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(pr.Diagnostics); e != "" {
		t.Fatalf("plan: %s", e)
	}
	ar, err := a.srv.ApplyResourceChange(a.ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName: woiAPType, PriorState: prior, PlannedState: pr.PlannedState, Config: cfg, PlannedPrivate: pr.PlannedPrivate,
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

// ATTACK L3-A1: the send rule per map through real Plan/Apply on the real
// spec. Create sends both maps. Then:
//
//	(a) description change, map values changed WITHOUT a version bump: the PUT
//	    carries neither new value (the backend keeps the stored secret);
//	(b) credential version bump only: the PUT carries the new credential
//	    secret with isSensitive=true and NO system value (its version is
//	    unchanged);
//	(c) a new credential field (mixed-case key) with its map entry, no bump:
//	    the PUT carries only that new pair's value.
func TestWOIL3Atk_SendRulePerMapAcrossLifecycle(t *testing.T) {
	t.Parallel()
	be := &woiEchoBackend{}
	a := newWOIRealAP(t, be)
	mapT := tftypes.Map{ElementType: tftypes.String}
	cfg := func(desc string, credVer, sysVer int, creds tftypes.Value, credMap map[string]string, sysSecret string) tftypes.Value {
		cm := map[string]tftypes.Value{}
		for k, v := range credMap {
			cm[k] = tftypes.NewValue(tftypes.String, v)
		}
		return a.obj(map[string]tftypes.Value{
			"name":                                tftypes.NewValue(tftypes.String, "p-l3a"),
			"type":                                tftypes.NewValue(tftypes.String, "aws"),
			"description":                         tftypes.NewValue(tftypes.String, desc),
			"credentials":                         creds,
			"system_credential":                   woiRealSysCred(a, "sys-cred-x", "token"),
			"credential_values_wo":                tftypes.NewValue(mapT, cm),
			"credential_values_wo_version":        tftypes.NewValue(tftypes.Number, credVer),
			"system_credential_values_wo":         tftypes.NewValue(mapT, map[string]tftypes.Value{"token": tftypes.NewValue(tftypes.String, sysSecret)}),
			"system_credential_values_wo_version": tftypes.NewValue(tftypes.Number, sysVer),
		})
	}
	const (
		c1, s1 = "L3A-cred-one", "L3A-sys-one"
		c2, s2 = "L3A-cred-two", "L3A-sys-two"
		c3     = "L3A-cred-three"
		c4     = "L3A-cred-new-field"
	)
	all := []string{c1, s1, c2, s2, c3, c4}
	creds1 := woiL3aCreds(a, []string{"prod-eu", "secret_key"})
	null := a.dv(tftypes.NewValue(a.typ(), nil))

	st, priv := woiL3aApply(t, a, null, nil, cfg("d1", 3, 7, creds1, map[string]string{"prod-eu/secret_key": c1}, s1), all...)
	lg := be.log()
	if len(lg) == 0 || !strings.HasPrefix(lg[0], "POST ") {
		t.Fatalf("create did not POST: %v", lg)
	}
	body := woiL3aBody(t, lg[0])
	if f := woiL3aField(body, "prod-eu", "secret_key"); f == nil || f["value"] != c1 || f["isSensitive"] != true {
		t.Errorf("create: credentials[prod-eu].dataEx[secret_key] = %v, want value=%s isSensitive=true", f, c1)
	}
	if f := woiL3aField(body, "", "token"); f == nil || f["value"] != s1 || f["isSensitive"] != true {
		t.Errorf("create: systemCredential.dataEx[token] = %v, want value=%s isSensitive=true", f, s1)
	}

	puts := func(from int) []string {
		var out []string
		for _, rq := range be.log()[from:] {
			if strings.HasPrefix(rq, "PUT ") {
				out = append(out, rq)
			}
			if strings.HasPrefix(rq, "POST ") || strings.HasPrefix(rq, "DELETE ") {
				t.Errorf("in-place change sent %s", strings.SplitN(rq, " ", 3)[:2])
			}
		}
		return out
	}

	// (a) values changed, versions unchanged, description changed.
	n := len(be.log())
	st, priv = woiL3aApply(t, a, st, priv, cfg("d2", 3, 7, creds1, map[string]string{"prod-eu/secret_key": c2}, s2), all...)
	p := puts(n)
	if len(p) != 1 {
		t.Fatalf("(a) want one PUT, got %d", len(p))
	}
	if strings.Contains(p[0], c2) || strings.Contains(p[0], s2) {
		t.Errorf("(a) un-bumped map value sent on a description-only update: %s", p[0])
	}
	if strings.Contains(p[0], c1) || strings.Contains(p[0], s1) {
		t.Errorf("(a) old secret re-sent (from echo/state) on a description-only update: %s", p[0])
	}
	body = woiL3aBody(t, p[0])
	if f := woiL3aField(body, "prod-eu", "secret_key"); f == nil {
		t.Errorf("(a) PUT dropped credentials[prod-eu].dataEx[secret_key] (backend would delete the field): %s", p[0])
	} else if v, ok := f["value"]; ok && v != nil && v != "" {
		t.Errorf("(a) PUT carries a value for the targeted field: %v", f)
	}

	// (b) credential version bump only.
	n = len(be.log())
	st, priv = woiL3aApply(t, a, st, priv, cfg("d2", 4, 7, creds1, map[string]string{"prod-eu/secret_key": c3}, s2), all...)
	p = puts(n)
	if len(p) != 1 {
		t.Fatalf("(b) want one PUT, got %d", len(p))
	}
	body = woiL3aBody(t, p[0])
	if f := woiL3aField(body, "prod-eu", "secret_key"); f == nil || f["value"] != c3 || f["isSensitive"] != true {
		t.Errorf("(b) bumped credential map: dataEx[secret_key] = %v, want value=%s isSensitive=true", f, c3)
	}
	if strings.Contains(p[0], s2) || strings.Contains(p[0], s1) {
		t.Errorf("(b) system map sent although only the credential version changed: %s", p[0])
	}

	// (c) new mixed-case field with its entry, no bump.
	creds2 := woiL3aCreds(a, []string{"prod-eu", "secret_key", "AccessKeyId"})
	n = len(be.log())
	_, _ = woiL3aApply(t, a, st, priv, cfg("d2", 4, 7, creds2, map[string]string{"prod-eu/secret_key": c3, "prod-eu/AccessKeyId": c4}, s2), all...)
	p = puts(n)
	if len(p) != 1 {
		t.Fatalf("(c) want one PUT, got %d", len(p))
	}
	body = woiL3aBody(t, p[0])
	if f := woiL3aField(body, "prod-eu", "AccessKeyId"); f == nil || f["value"] != c4 || f["isSensitive"] != true {
		t.Errorf("(c) new field without bump: dataEx[AccessKeyId] = %v, want value=%s isSensitive=true", f, c4)
	}
	if strings.Contains(p[0], c3) {
		t.Errorf("(c) existing pair re-sent although its version is unchanged: %s", p[0])
	}
	woiCheckRequests(t, be.log())
}

// ATTACK L3-A2: with DUPLO_LOG_HTTP_BODIES=1 the provider logs request bodies.
// A secret supplied through the write-only map lands in a typed
// {"key": ..., "value": ...} field that the engine itself marks isSensitive.
// The log must not carry it, whatever the field key is called. "accessKeyId"
// is the field example the admin_provider docs give, and "clientId" is a
// common system field; neither key name contains a secret word.
func TestWOIL3Atk_BodyLogNeverCarriesInjectedSecret(t *testing.T) {
	t.Setenv("DUPLO_LOG_HTTP_BODIES", "1")
	be := &woiEchoBackend{}
	a := newWOIRealAP(t, be)
	var out bytes.Buffer
	a.ctx = tflogtest.RootLogger(context.Background(), &out)
	const cs, ss = "L3A-LOG-cred-AKIAEXAMPLE", "L3A-LOG-sys-clientid"
	mapT := tftypes.Map{ElementType: tftypes.String}
	cfgVal := a.obj(map[string]tftypes.Value{
		"name":                                tftypes.NewValue(tftypes.String, "p-log"),
		"type":                                tftypes.NewValue(tftypes.String, "aws"),
		"credentials":                         woiL3aCreds(a, []string{"prod-eu", "accessKeyId"}),
		"system_credential":                   woiRealSysCred(a, "sys-cred-x", "clientId"),
		"credential_values_wo":                woiStrMap("prod-eu/accessKeyId", cs),
		"credential_values_wo_version":        tftypes.NewValue(tftypes.Number, 1),
		"system_credential_values_wo":         tftypes.NewValue(mapT, map[string]tftypes.Value{"clientId": tftypes.NewValue(tftypes.String, ss)}),
		"system_credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
	})
	_, _ = woiL3aApply(t, a, a.dv(tftypes.NewValue(a.typ(), nil)), nil, cfgVal, cs, ss)
	if lg := be.log(); len(lg) == 0 || !strings.Contains(lg[0], cs) {
		t.Fatalf("fixture: the POST did not carry the injected secret: %v", lg)
	}
	logged := out.String()
	if !strings.Contains(logged, "duplo-request-body") {
		t.Fatalf("body logging did not run; log:\n%s", logged)
	}
	for _, s := range []string{cs, ss} {
		if strings.Contains(logged, s) {
			t.Errorf("write-only secret %q reached the provider log in clear text (DUPLO_LOG_HTTP_BODIES=1); "+
				"redaction keys on the field name only, not on isSensitive or the write-only target", s)
		}
	}
}

// woiL3aMultiBackend keeps one provider per POSTed name (id = "id-<name>") so
// concurrent creates never see each other's object.
type woiL3aMultiBackend struct {
	mu    sync.Mutex
	objs  map[string]map[string]any
	posts []map[string]any
}

func (b *woiL3aMultiBackend) handle(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	var obj map[string]any
	switch r.Method {
	case http.MethodPost:
		if json.Unmarshal(raw, &obj) != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		b.posts = append(b.posts, obj)
		obj["id"] = fmt.Sprintf("id-%v", obj["name"])
		b.objs[obj["id"].(string)] = obj
	default:
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		obj = b.objs[id]
	}
	if obj == nil {
		http.NotFound(w, r)
		return
	}
	out, _ := json.Marshal(map[string]any{"data": obj})
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(out)
}

// ATTACK L3-A3: eight concurrent creates on ONE provider instance, each with
// its own credential name and secret. Each POST carries exactly its own
// secret at its own credential (no shared body or key cache between calls),
// and no state stores any secret. Run under -race.
func TestWOIL3Atk_ConcurrentCreatesDoNotCrossSecrets(t *testing.T) {
	t.Parallel()
	mb := &woiL3aMultiBackend{objs: map[string]map[string]any{}}
	a := newWOIRealAPWith(t, mb.handle)
	const n = 8
	var wg sync.WaitGroup
	errs := make(chan string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name, cred, secret := fmt.Sprintf("p-%d", i), fmt.Sprintf("cred-%d", i), fmt.Sprintf("L3A-CONC-%d-secret", i)
			mapT := tftypes.Map{ElementType: tftypes.String}
			cfgVal := a.obj(map[string]tftypes.Value{
				"name":                                tftypes.NewValue(tftypes.String, name),
				"type":                                tftypes.NewValue(tftypes.String, "aws"),
				"credentials":                         woiL3aCreds(a, []string{cred, "secret_key"}),
				"system_credential":                   woiRealSysCred(a, "sys-"+cred, "token"),
				"credential_values_wo":                woiStrMap(cred+"/secret_key", secret),
				"credential_values_wo_version":        tftypes.NewValue(tftypes.Number, 1),
				"system_credential_values_wo":         tftypes.NewValue(mapT, map[string]tftypes.Value{"token": tftypes.NewValue(tftypes.String, secret+"-sys")}),
				"system_credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
			})
			cfg := a.dv(cfgVal)
			null := a.dv(tftypes.NewValue(a.typ(), nil))
			pr, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{TypeName: woiAPType, PriorState: null, ProposedNewState: cfg, Config: cfg})
			if err != nil || qaAdvErr(pr.Diagnostics) != "" {
				errs <- fmt.Sprintf("%s plan: %v %s", name, err, qaAdvErr(pr.Diagnostics))
				return
			}
			ar, err := a.srv.ApplyResourceChange(a.ctx, &tfprotov6.ApplyResourceChangeRequest{TypeName: woiAPType, PriorState: null, PlannedState: pr.PlannedState, Config: cfg, PlannedPrivate: pr.PlannedPrivate})
			if err != nil || qaAdvErr(ar.Diagnostics) != "" {
				errs <- fmt.Sprintf("%s apply: %v %s", name, err, qaAdvErr(ar.Diagnostics))
				return
			}
			if v, uerr := ar.NewState.Unmarshal(a.typ()); uerr != nil || strings.Contains(v.String(), "L3A-CONC-") {
				errs <- fmt.Sprintf("%s: new state carries a secret (or does not decode: %v)", name, uerr)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	mb.mu.Lock()
	defer mb.mu.Unlock()
	if len(mb.posts) != n {
		t.Fatalf("want %d POSTs, got %d", n, len(mb.posts))
	}
	for _, body := range mb.posts {
		name, _ := body["name"].(string)
		i := strings.TrimPrefix(name, "p-")
		cred, secret := "cred-"+i, "L3A-CONC-"+i+"-secret"
		if f := woiL3aField(body, cred, "secret_key"); f == nil || f["value"] != secret {
			t.Errorf("POST %s: credentials[%s].dataEx[secret_key] = %v, want its own secret", name, cred, f)
		}
		if f := woiL3aField(body, "", "token"); f == nil || f["value"] != secret+"-sys" {
			t.Errorf("POST %s: systemCredential.dataEx[token] = %v, want its own secret", name, f)
		}
		raw, _ := json.Marshal(body)
		if c := strings.Count(string(raw), "L3A-CONC-"); c != 2 {
			t.Errorf("POST %s carries %d secrets, want exactly its own 2: %s", name, c, raw)
		}
	}
}
