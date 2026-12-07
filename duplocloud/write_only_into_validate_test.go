package duplocloud

// Plan-time behaviour of write-only maps: the Terraform < 1.11 guard,
// credential key checks, and plans that never store the map.

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// credentials = [{ name = cred, credential_fields = [{ key = key, value = val }] }]
func (a *woiFullProvider) credentialsWithValue(t *testing.T, cred, key, val string) tftypes.Value {
	t.Helper()
	typ := a.res(t).ValueType().(tftypes.Object)
	lt, ok := typ.AttributeTypes["credentials"].(tftypes.List)
	if !ok {
		t.Fatalf("credentials is not a list: %T", typ.AttributeTypes["credentials"])
	}
	ct := lt.ElementType.(tftypes.Object)
	ft := ct.AttributeTypes["credential_fields"].(tftypes.List)
	fe := ft.ElementType.(tftypes.Object)
	field := woiObjWith(fe, map[string]tftypes.Value{
		"key":   tftypes.NewValue(tftypes.String, key),
		"value": tftypes.NewValue(tftypes.String, val),
	})
	cr := woiObjWith(ct, map[string]tftypes.Value{
		"name":              tftypes.NewValue(tftypes.String, cred),
		"credential_fields": tftypes.NewValue(ft, []tftypes.Value{field}),
	})
	return tftypes.NewValue(lt, []tftypes.Value{cr})
}

// credentialsWithSlot declares credentials = [{ name = cred, credential_fields
// = [{ key = key }] }] with value left null, the slot a write-only key fills.
func (a *woiFullProvider) credentialsWithSlot(t *testing.T, cred, key string) tftypes.Value {
	t.Helper()
	lt := a.res(t).ValueType().(tftypes.Object).AttributeTypes["credentials"].(tftypes.List)
	ct := lt.ElementType.(tftypes.Object)
	ft := ct.AttributeTypes["credential_fields"].(tftypes.List)
	field := woiObjWith(ft.ElementType.(tftypes.Object), map[string]tftypes.Value{
		"key": tftypes.NewValue(tftypes.String, key),
	})
	cr := woiObjWith(ct, map[string]tftypes.Value{
		"name":              tftypes.NewValue(tftypes.String, cred),
		"credential_fields": tftypes.NewValue(ft, []tftypes.Value{field}),
	})
	return tftypes.NewValue(lt, []tftypes.Value{cr})
}

// systemCredentialWithSlot declares system_credential = { name = name,
// credential_fields = [{ key = key }] } with value left null.
func (a *woiFullProvider) systemCredentialWithSlot(t *testing.T, name, key string) tftypes.Value {
	t.Helper()
	ot := a.res(t).ValueType().(tftypes.Object).AttributeTypes["system_credential"].(tftypes.Object)
	ft := ot.AttributeTypes["credential_fields"].(tftypes.List)
	field := woiObjWith(ft.ElementType.(tftypes.Object), map[string]tftypes.Value{
		"key": tftypes.NewValue(tftypes.String, key),
	})
	return woiObjWith(ot, map[string]tftypes.Value{
		"name":              tftypes.NewValue(tftypes.String, name),
		"credential_fields": tftypes.NewValue(ft, []tftypes.Value{field}),
	})
}

// credentialsWithSensitive declares credentials = [{ name = cred,
// credential_fields = [{ key = key, is_sensitive = sens }] }], value unset.
func (a *woiFullProvider) credentialsWithSensitive(t *testing.T, cred, key string, sens tftypes.Value) tftypes.Value {
	t.Helper()
	lt := a.res(t).ValueType().(tftypes.Object).AttributeTypes["credentials"].(tftypes.List)
	ct := lt.ElementType.(tftypes.Object)
	ft := ct.AttributeTypes["credential_fields"].(tftypes.List)
	field := woiObjWith(ft.ElementType.(tftypes.Object), map[string]tftypes.Value{
		"key":          tftypes.NewValue(tftypes.String, key),
		"is_sensitive": sens,
	})
	cr := woiObjWith(ct, map[string]tftypes.Value{
		"name":              tftypes.NewValue(tftypes.String, cred),
		"credential_fields": tftypes.NewValue(ft, []tftypes.Value{field}),
	})
	return tftypes.NewValue(lt, []tftypes.Value{cr})
}

// systemCredentialWithSensitive declares system_credential = { name = name,
// credential_fields = [{ key = key, is_sensitive = sens }] }, value unset.
func (a *woiFullProvider) systemCredentialWithSensitive(t *testing.T, name, key string, sens tftypes.Value) tftypes.Value {
	t.Helper()
	ot := a.res(t).ValueType().(tftypes.Object).AttributeTypes["system_credential"].(tftypes.Object)
	ft := ot.AttributeTypes["credential_fields"].(tftypes.List)
	field := woiObjWith(ft.ElementType.(tftypes.Object), map[string]tftypes.Value{
		"key":          tftypes.NewValue(tftypes.String, key),
		"is_sensitive": sens,
	})
	return woiObjWith(ot, map[string]tftypes.Value{
		"name":              tftypes.NewValue(tftypes.String, name),
		"credential_fields": tftypes.NewValue(ft, []tftypes.Value{field}),
	})
}

func woiWantSensitiveFalseErr(t *testing.T, e string, wantErr bool, keyRef string) {
	t.Helper()
	if !wantErr {
		if e != "" {
			t.Fatalf("want no error, got: %s", e)
		}
		return
	}
	if e == "" {
		t.Fatalf("want an is_sensitive = false error, got none")
	}
	for _, want := range []string{keyRef, "is_sensitive = false", "Nothing was sent"} {
		if !strings.Contains(e, want) {
			t.Errorf("error missing %q: %s", want, e)
		}
	}
}

// Terraform < 1.11 (no WriteOnlyAttributesAllowed capability)
// with the map set must fail ValidateResourceConfig (the framework guard the
// docs rely on); with the map null it must not.
func TestWriteOnlyInto_Validate_OldTerraformRejectsSetMap(t *testing.T) {
	t.Parallel()
	a := newWOIServer(t, nil)
	set := a.obj(map[string]tftypes.Value{
		"name":                         tftypes.NewValue(tftypes.String, "p1"),
		"credentials":                  a.woiCreds("prod-eu", "secret_key"),
		"credential_values_wo":         woiStrMap("prod-eu/secret_key", "s3cr3t-AKIA"),
		"credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
	})
	resp, err := a.srv.ValidateResourceConfig(a.ctx, &tfprotov6.ValidateResourceConfigRequest{TypeName: woiFixtureType, Config: a.dv(set)})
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
	resp, err = a.srv.ValidateResourceConfig(a.ctx, &tfprotov6.ValidateResourceConfigRequest{TypeName: woiFixtureType, Config: a.dv(null)})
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

// Terraform >= 1.11 (WriteOnlyAttributesAllowed) with both maps and
// both versions set validates cleanly.
func TestWriteOnlyInto_Validate_AdminProviderWithWriteOnlyCapability(t *testing.T) {
	t.Parallel()
	a := newWOIFullProvider(t)
	cfg := a.config(t, map[string]tftypes.Value{
		"name":                                tftypes.NewValue(tftypes.String, "prov-3043"),
		"credentials":                         a.credentialsWithSlot(t, "aws-main", "secretAccessKey"),
		"credential_values_wo":                woiStrMap("aws-main/secretAccessKey", "PLACEHOLDER-sk"),
		"credential_values_wo_version":        tftypes.NewValue(tftypes.Number, 7),
		"system_credential":                   a.systemCredentialWithSlot(t, "sys", "apiKey"),
		"system_credential_values_wo":         woiStrMap("apiKey", "PLACEHOLDER-api"),
		"system_credential_values_wo_version": tftypes.NewValue(tftypes.Number, 3),
	})
	if e := qaAdvErr(a.validate(t, cfg, true)); e != "" {
		t.Fatalf("ValidateResourceConfig (WriteOnlyAttributesAllowed) errored: %s", e)
	}
}

// A map key that matches no declared field fails at plan time, before any
// request, with an error naming the attribute and the key.
func TestWriteOnlyInto_Validate_BadKeyRejected(t *testing.T) {
	t.Parallel()
	a := newWOIFullProvider(t)
	slot := func() tftypes.Value { return a.credentialsWithSlot(t, "aws-main", "secretAccessKey") }
	sysSlot := func() tftypes.Value { return a.systemCredentialWithSlot(t, "sys", "apiKey") }
	cases := []struct {
		name, attr, key string
		set             map[string]tftypes.Value
	}{
		{"unknown field", "credential_values_wo", "aws-main/wrongKey", map[string]tftypes.Value{"credentials": slot()}},
		{"unknown credential", "credential_values_wo", "other/secretAccessKey", map[string]tftypes.Value{"credentials": slot()}},
		{"no slash", "credential_values_wo", "secretAccessKey", map[string]tftypes.Value{"credentials": slot()}},
		{"field also sets value", "credential_values_wo", "aws-main/secretAccessKey",
			map[string]tftypes.Value{"credentials": a.credentialsWithValue(t, "aws-main", "secretAccessKey", "PLACEHOLDER-sk")}},
		{"credentials not set", "credential_values_wo", "aws-main/secretAccessKey", map[string]tftypes.Value{}},
		{"unknown system field", "system_credential_values_wo", "wrongKey", map[string]tftypes.Value{"system_credential": sysSlot()}},
		{"system_credential not set", "system_credential_values_wo", "apiKey", map[string]tftypes.Value{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			set := map[string]tftypes.Value{
				"name":              tftypes.NewValue(tftypes.String, "prov-3043"),
				c.attr:              woiStrMap(c.key, "PLACEHOLDER-sk"),
				c.attr + "_version": tftypes.NewValue(tftypes.Number, 1),
			}
			for k, v := range c.set {
				set[k] = v
			}
			e := qaAdvErr(a.validate(t, a.config(t, set), true))
			want := fmt.Sprintf("%s[%q]", c.attr, c.key)
			if !strings.Contains(e, want) || !strings.Contains(e, "Nothing was sent") {
				t.Fatalf("want a plan-time error naming %s, got: %q", want, e)
			}
		})
	}
}

// Terraform < 1.11 (no WriteOnlyAttributesAllowed, e.g. 1.8.0) must
// reject a non-null write-only map with the framework's write-only error,
// while a config that leaves the maps null and uses credential_fields.value
// stays valid (released TF < 1.11 configs keep working).
func TestWriteOnlyInto_Validate_AdminProviderWithoutWriteOnlyCapability(t *testing.T) {
	t.Parallel()
	a := newWOIFullProvider(t)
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
			n:      woiStrMap(key, "PLACEHOLDER-sk"),
		})
		e := qaAdvErr(a.validate(t, cfg, false))
		if e == "" {
			t.Errorf("%s set without WriteOnlyAttributesAllowed: want an error, got none", n)
		} else if !strings.Contains(strings.ToLower(e), "write-only") && !strings.Contains(strings.ToLower(e), "writeonly") {
			t.Errorf("%s set without WriteOnlyAttributesAllowed: error is not the write-only guard: %s", n, e)
		}
	}
}

func TestWriteOnlyInto_Validate_TargetedIsSensitiveFalseRejected(t *testing.T) {
	t.Parallel()
	a := newWOIFullProvider(t)
	cases := []struct {
		name    string
		sens    tftypes.Value
		wantErr bool
	}{
		{"false", tftypes.NewValue(tftypes.Bool, false), true},
		{"null", tftypes.NewValue(tftypes.Bool, nil), false},
		{"true", tftypes.NewValue(tftypes.Bool, true), false},
		// Unknown at validate time: skipped (apply forces true).
		{"unknown", tftypes.NewValue(tftypes.Bool, tftypes.UnknownValue), false},
	}
	for _, tc := range cases {
		t.Run("credentials/"+tc.name, func(t *testing.T) {
			cfg := a.config(t, map[string]tftypes.Value{
				"name":                         tftypes.NewValue(tftypes.String, "prov-3043"),
				"credentials":                  a.credentialsWithSensitive(t, "default", "clientId", tc.sens),
				"credential_values_wo":         woiStrMap("default/clientId", "PLACEHOLDER-id"),
				"credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
			})
			woiWantSensitiveFalseErr(t, qaAdvErr(a.validate(t, cfg, true)), tc.wantErr, `credential_values_wo["default/clientId"]`)
		})
		t.Run("system_credential/"+tc.name, func(t *testing.T) {
			cfg := a.config(t, map[string]tftypes.Value{
				"name":                                tftypes.NewValue(tftypes.String, "prov-3043"),
				"system_credential":                   a.systemCredentialWithSensitive(t, "sys", "apiKey", tc.sens),
				"system_credential_values_wo":         woiStrMap("apiKey", "PLACEHOLDER-api"),
				"system_credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
			})
			woiWantSensitiveFalseErr(t, qaAdvErr(a.validate(t, cfg, true)), tc.wantErr, `system_credential_values_wo["apiKey"]`)
		})
	}
}

// A field not targeted by the write-only map may still set is_sensitive =
// false (released behaviour for plaintext fields).
func TestWriteOnlyInto_Validate_UntargetedIsSensitiveFalseAllowed(t *testing.T) {
	t.Parallel()
	a := newWOIFullProvider(t)
	lt := a.res(t).ValueType().(tftypes.Object).AttributeTypes["credentials"].(tftypes.List)
	ct := lt.ElementType.(tftypes.Object)
	ft := ct.AttributeTypes["credential_fields"].(tftypes.List)
	fe := ft.ElementType.(tftypes.Object)
	plain := woiObjWith(fe, map[string]tftypes.Value{
		"key":          tftypes.NewValue(tftypes.String, "region"),
		"value":        tftypes.NewValue(tftypes.String, "us-west-2"),
		"is_sensitive": tftypes.NewValue(tftypes.Bool, false),
	})
	slot := woiObjWith(fe, map[string]tftypes.Value{
		"key": tftypes.NewValue(tftypes.String, "secretAccessKey"),
	})
	cr := woiObjWith(ct, map[string]tftypes.Value{
		"name":              tftypes.NewValue(tftypes.String, "aws-main"),
		"credential_fields": tftypes.NewValue(ft, []tftypes.Value{plain, slot}),
	})
	cfg := a.config(t, map[string]tftypes.Value{
		"name":                         tftypes.NewValue(tftypes.String, "prov-3043"),
		"credentials":                  tftypes.NewValue(lt, []tftypes.Value{cr}),
		"credential_values_wo":         woiStrMap("aws-main/secretAccessKey", "PLACEHOLDER-sk"),
		"credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
	})
	if e := qaAdvErr(a.validate(t, cfg, true)); e != "" {
		t.Fatalf("untargeted is_sensitive = false rejected: %s", e)
	}
}

// Create plan with the map set (and an unknown entry value):
// planned state carries the map as null (never stored), no RequiresReplace,
// no HTTP. Update plan from a prior state built by that create, same config,
// same version: the plan equals the prior state (the write-only map alone
// never causes a perpetual diff).
func TestWriteOnlyInto_Plan_NullsMapAndConverges(t *testing.T) {
	t.Parallel()
	a := newWOIServer(t, nil)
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
		TypeName: woiFixtureType, PriorState: a.dv(prior), ProposedNewState: a.dv(cfg), Config: a.dv(cfg),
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
		TypeName: woiFixtureType, PriorState: a.dv(priorState), ProposedNewState: woiProposedNewState(t, a, priorState, cfg2), Config: a.dv(cfg2),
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

// Boundary states of the map at plan time. Empty map {},
// a null element value, an empty-string value, a whitespace key, a 1000-char
// key and a unicode key: each plans with the map null (never stored) and no
// secret in planned state; none panics or reaches the backend.
func TestWriteOnlyInto_Plan_BoundaryMapValues(t *testing.T) {
	t.Parallel()
	a := newWOIServer(t, nil)
	mapT := tftypes.Map{ElementType: tftypes.String}
	cases := map[string]tftypes.Value{
		"empty":      tftypes.NewValue(mapT, map[string]tftypes.Value{}),
		"null elem":  tftypes.NewValue(mapT, map[string]tftypes.Value{"prod-eu/secret_key": tftypes.NewValue(tftypes.String, nil)}),
		"blank":      woiStrMap("prod-eu/secret_key", ""),
		"ws key":     woiStrMap("   ", woiApplySecret),
		"long key":   woiStrMap(strings.Repeat("k", 1000)+"/secret_key", woiApplySecret),
		"unicode":    woiStrMap("prod-é/sécret_ключ", woiApplySecret),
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
			TypeName: woiFixtureType, PriorState: a.dv(prior), ProposedNewState: a.dv(cfg), Config: a.dv(cfg),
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
