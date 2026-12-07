package duplocloud

// DUPLOAI-3043 layer L3: write_only.go helpers (split, resolve from apiPaths,
// inject-or-error, send selection, read guard). One test per tests.tf.unit
// row "[L3 ...]" (row number in the name). Every test drives the real engine
// (Create / Update / Read on dynamicResource) with only the HTTP backend
// stubbed; see write_only_into_l3_harness_test.go.

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const woi3Attr = "credential_values_wo"
const woi3SysAttr = "system_credential_values_wo"

// woi3CreateOne creates admin_provider with credentials [{cred, [{field}]}]
// and credential_values_wo {key: woi3Secret}.
func woi3CreateOne(t *testing.T, cred, field, key string) *woi3 {
	t.Helper()
	h := newWOI3Real(t)
	cfg := h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: cred, fields: []woi3F{{key: field}}}),
		"credential_values_wo":         woi3Map(key, woi3Secret),
		"credential_values_wo_version": woi3Num(1),
	})
	woi3NoErr(t, h.create(cfg))
	return h
}

// woi3CreateErr creates admin_provider with the given credentials and map and
// expects the named-key error before any HTTP call.
func woi3CreateErr(t *testing.T, h *woi3, set map[string]tftypes.Value, attr, key string) {
	t.Helper()
	woi3WantKeyErr(t, h, h.create(h.obj(set)), attr, key)
}

// ── split ─────────────────────────────────────────────────────────────────────

// Row 1
func TestWOI3_L3_01_SplitDefaultSecretKey(t *testing.T) {
	t.Parallel()
	h := woi3CreateOne(t, "default", "secret_key", "default/secret_key")
	woi3WantSent(t, h.lastWrite("POST"), woi3APKeys, "default", "secret_key", woi3Secret)
}

// Row 2: split at the LAST '/'; credential names may contain '/'.
func TestWOI3_L3_02_SplitAtLastSlash(t *testing.T) {
	t.Parallel()
	h := woi3CreateOne(t, "team/a", "accessKeyId", "team/a/accessKeyId")
	woi3WantSent(t, h.lastWrite("POST"), woi3APKeys, "team/a", "accessKeyId", woi3Secret)
}

// Row 3
func TestWOI3_L3_03_SplitNoSlashErrors(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	woi3CreateErr(t, h, map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
		"credential_values_wo":         woi3Map("secret_key", woi3Secret),
		"credential_values_wo_version": woi3Num(1),
	}, woi3Attr, "secret_key")
}

// Row 4
func TestWOI3_L3_04_SplitEmptySideErrors(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"/secret_key", "default/"} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			h := newWOI3Real(t)
			woi3CreateErr(t, h, map[string]tftypes.Value{
				"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
				"credential_values_wo":         woi3Map(key, woi3Secret),
				"credential_values_wo_version": woi3Num(1),
			}, woi3Attr, key)
		})
	}
}

// Row 5: whitespace-only credential name or field key. The config declares
// matching whitespace names so only the split rule can reject them.
func TestWOI3_L3_05_SplitWhitespaceSideErrors(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ key, cred, field string }{
		{"  /secret_key", "  ", "secret_key"},
		{"default/ \t", "default", " \t"},
	} {
		t.Run(fmt.Sprintf("%q", c.key), func(t *testing.T) {
			t.Parallel()
			h := newWOI3Real(t)
			woi3CreateErr(t, h, map[string]tftypes.Value{
				"credentials":                  h.creds(woi3C{name: c.cred, fields: []woi3F{{key: c.field}}}),
				"credential_values_wo":         woi3Map(c.key, woi3Secret),
				"credential_values_wo_version": woi3Num(1),
			}, woi3Attr, c.key)
		})
	}
}

// Row 6
func TestWOI3_L3_06_SplitEmptyKeyErrors(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	woi3CreateErr(t, h, map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
		"credential_values_wo":         woi3Map("", woi3Secret),
		"credential_values_wo_version": woi3Num(1),
	}, woi3Attr, "")
}

// Row 7: exact case, never folded.
func TestWOI3_L3_07_SplitMixedCasePreserved(t *testing.T) {
	t.Parallel()
	h := woi3CreateOne(t, "Prod", "AccessKeyId", "Prod/AccessKeyId")
	woi3WantSent(t, h.lastWrite("POST"), woi3APKeys, "Prod", "AccessKeyId", woi3Secret)
}

// Row 8
func TestWOI3_L3_08_SplitUnicodeAndLongKey(t *testing.T) {
	t.Parallel()
	t.Run("unicode", func(t *testing.T) {
		t.Parallel()
		h := woi3CreateOne(t, "prød-ü/东京", "clé-秘密", "prød-ü/东京/clé-秘密")
		woi3WantSent(t, h.lastWrite("POST"), woi3APKeys, "prød-ü/东京", "clé-秘密", woi3Secret)
	})
	t.Run("1000 chars", func(t *testing.T) {
		t.Parallel()
		cred, field := strings.Repeat("c", 500), strings.Repeat("f", 499)
		h := woi3CreateOne(t, cred, field, cred+"/"+field)
		woi3WantSent(t, h.lastWrite("POST"), woi3APKeys, cred, field, woi3Secret)
	})
}

// ── resolve ───────────────────────────────────────────────────────────────────

// woi3NoSnakeKeys fails when the body carries a Terraform attribute name
// instead of its apiPath.
func woi3NoSnakeKeys(t *testing.T, body map[string]any) {
	t.Helper()
	keys := map[string]bool{}
	woiBodyKeys(body, keys)
	for _, bad := range []string{"credential_fields", "is_sensitive", "system_credential", "credential_values_wo", "system_credential_values_wo"} {
		if keys[bad] {
			t.Errorf("body carries Terraform name %q instead of its apiPath: %v", bad, body)
		}
	}
}

// Row 9
func TestWOI3_L3_09_ResolveAdminProviderCredentials(t *testing.T) {
	t.Parallel()
	h := woi3CreateOne(t, "default", "secret_key", "default/secret_key")
	body := h.lastWrite("POST")
	woi3WantSent(t, body, woi3APKeys, "default", "secret_key", woi3Secret)
	woi3NoSnakeKeys(t, body)
}

// Row 10
func TestWOI3_L3_10_ResolveAdminProviderSystemCredential(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	woi3NoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"system_credential":                   h.sysCred("sys", woi3F{key: "password"}),
		"system_credential_values_wo":         woi3Map("password", woi3Secret),
		"system_credential_values_wo_version": woi3Num(1),
	})))
	body := h.lastWrite("POST")
	woi3WantSent(t, body, woi3APSysKeys, "", "password", woi3Secret)
	woi3NoSnakeKeys(t, body)
}

// Row 11: non-default apiPaths everywhere prove no API name is hard-coded.
func TestWOI3_L3_11_ResolveNonDefaultApiPaths(t *testing.T) {
	t.Parallel()
	retarget := func(a woiAttr) woiAttr {
		a = woiWithAttr(a, "apiPath", "creds")
		a = woiTweakNested(a, []string{"name"}, "apiPath", "credName")
		a = woiTweakNested(a, []string{"credential_fields"}, "apiPath", "fields")
		a = woiTweakNested(a, []string{"credential_fields", "key"}, "apiPath", "fieldKey")
		a = woiTweakNested(a, []string{"credential_fields", "value"}, "apiPath", "secret")
		return woiTweakNested(a, []string{"credential_fields", "is_sensitive"}, "apiPath", "sens")
	}
	h := newWOI3Fixture(t, nil, woiTweakTarget("credentials", retarget))
	woi3NoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
		"credential_values_wo":         woi3Map("default/secret_key", woi3Secret),
		"credential_values_wo_version": woi3Num(1),
	})))
	body := h.lastWrite("POST")
	woi3WantSent(t, body, woi3Keys{"creds", "credName", "fields", "fieldKey", "secret", "sens"}, "default", "secret_key", woi3Secret)
	for _, k := range []string{"credentials", "dataEx", "value", "isSensitive"} {
		keys := map[string]bool{}
		woiBodyKeys(body, keys)
		if keys[k] {
			t.Errorf("body carries the default name %q although the spec maps it elsewhere: %v", k, body)
		}
	}
}

// Row 12: target with distinct createPath/updatePath.
func TestWOI3_L3_12_ResolveCreateVsUpdatePath(t *testing.T) {
	t.Parallel()
	split := func(a woiAttr) woiAttr {
		a = woiWithAttr(a, "createPath", "createCreds")
		return woiWithAttr(a, "updatePath", "updateCreds")
	}
	h := newWOI3Fixture(t, nil, woiTweakTarget("credentials", split))
	creds := h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}})
	woi3NoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  creds,
		"credential_values_wo":         woi3Map("default/secret_key", woi3Secret),
		"credential_values_wo_version": woi3Num(1),
	})))
	ck := woi3APKeys
	ck.target = "createCreds"
	woi3WantSent(t, h.lastWrite("POST"), ck, "default", "secret_key", woi3Secret)

	prior := h.prior(map[string]tftypes.Value{"credentials": creds, "credential_values_wo_version": woi3Num(1)})
	woi3NoErr(t, h.update(prior, h.obj(map[string]tftypes.Value{
		"credentials":                  creds,
		"credential_values_wo":         woi3Map("default/secret_key", woi3Secret+"-2"),
		"credential_values_wo_version": woi3Num(2),
	})))
	uk := woi3APKeys
	uk.target = "updateCreds"
	woi3WantSent(t, h.lastWrite("PUT"), uk, "default", "secret_key", woi3Secret+"-2")
}

// ── inject ────────────────────────────────────────────────────────────────────

// Row 13: list form; also the applied state keeps the planned null value (the
// echoing backend returns the secret, which must not land in state).
func TestWOI3_L3_13_InjectListForm(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	st, diags := h.createState(h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
		"credential_values_wo":         woi3Map("default/secret_key", woi3Secret),
		"credential_values_wo_version": woi3Num(1),
	}))
	woi3NoErr(t, diags)
	woi3WantSent(t, h.lastWrite("POST"), woi3APKeys, "default", "secret_key", woi3Secret)
	if v := woi3StateValue(t, st, "default", "secret_key"); !v.IsNull() {
		t.Errorf("planned null credential_fields value must stay null in the applied state, got %v", v)
	}
}

// Row 14
func TestWOI3_L3_14_InjectTwoByTwoOnlyOwnElements(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	woi3NoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"credentials": h.creds(
			woi3C{name: "default", fields: []woi3F{{key: "accessKeyId"}, {key: "secretAccessKey"}, {key: "region", value: "us-east-1"}}},
			woi3C{name: "backup", fields: []woi3F{{key: "accessKeyId"}, {key: "secretAccessKey"}}},
			woi3C{name: "other", fields: []woi3F{{key: "x", value: "y", sens: false}}},
		),
		"credential_values_wo": woi3Map(
			"default/accessKeyId", "d-ak", "default/secretAccessKey", "d-sk",
			"backup/accessKeyId", "b-ak", "backup/secretAccessKey", "b-sk"),
		"credential_values_wo_version": woi3Num(1),
	})))
	body := h.lastWrite("POST")
	woi3WantSent(t, body, woi3APKeys, "default", "accessKeyId", "d-ak")
	woi3WantSent(t, body, woi3APKeys, "default", "secretAccessKey", "d-sk")
	woi3WantSent(t, body, woi3APKeys, "backup", "accessKeyId", "b-ak")
	woi3WantSent(t, body, woi3APKeys, "backup", "secretAccessKey", "b-sk")
	if r := woi3BodyField(t, body, woi3APKeys, "default", "region"); r["value"] != "us-east-1" || r["isSensitive"] != nil {
		t.Errorf("non-targeted field region changed: %v", r)
	}
	if o := woi3BodyField(t, body, woi3APKeys, "other", "x"); o["value"] != "y" || o["isSensitive"] != false {
		t.Errorf("non-targeted credential changed: %v", o)
	}
	if n := len(body["credentials"].([]any)); n != 3 {
		t.Errorf("credentials elements = %d, want 3 (nothing appended)", n)
	}
}

// Row 15
func TestWOI3_L3_15_InjectObjectForm(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	woi3NoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"system_credential":                   h.sysCred("sys", woi3F{key: "token"}, woi3F{key: "url", value: "https://x"}),
		"system_credential_values_wo":         woi3Map("token", woi3Secret),
		"system_credential_values_wo_version": woi3Num(1),
	})))
	body := h.lastWrite("POST")
	woi3WantSent(t, body, woi3APSysKeys, "", "token", woi3Secret)
	if u := woi3BodyField(t, body, woi3APSysKeys, "", "url"); u["value"] != "https://x" {
		t.Errorf("non-targeted system field changed: %v", u)
	}
}

// Row 16
func TestWOI3_L3_16_InjectOverridesIsSensitiveFalse(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	woi3NoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key", sens: false}}}),
		"credential_values_wo":         woi3Map("default/secret_key", woi3Secret),
		"credential_values_wo_version": woi3Num(1),
	})))
	woi3WantSent(t, h.lastWrite("POST"), woi3APKeys, "default", "secret_key", woi3Secret)
}

// Row 17
func TestWOI3_L3_17_InjectNonDefaultNames(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	woi3NoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"credentials":                         h.creds(woi3C{name: "prod-eu", fields: []woi3F{{key: "secretAccessKey"}}}),
		"credential_values_wo":                woi3Map("prod-eu/secretAccessKey", woi3Secret),
		"credential_values_wo_version":        woi3Num(7),
		"system_credential":                   h.sysCred("sys-cred-eu-west", woi3F{key: "apiToken"}),
		"system_credential_values_wo":         woi3Map("apiToken", woi3Secret+"-sys"),
		"system_credential_values_wo_version": woi3Num(3),
	})))
	body := h.lastWrite("POST")
	woi3WantSent(t, body, woi3APKeys, "prod-eu", "secretAccessKey", woi3Secret)
	woi3WantSent(t, body, woi3APSysKeys, "", "apiToken", woi3Secret+"-sys")
}

// Row 18
func TestWOI3_L3_18_Inject200Entries(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	var fs []woi3F
	var kv []string
	for i := 0; i < 200; i++ {
		k := fmt.Sprintf("k%03d", i)
		fs = append(fs, woi3F{key: k})
		kv = append(kv, "default/"+k, "v-"+k)
	}
	woi3NoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: fs}),
		"credential_values_wo":         woi3Map(kv...),
		"credential_values_wo_version": woi3Num(1),
	})))
	body := h.lastWrite("POST")
	var missing []string
	for i := 0; i < 200; i++ {
		k := fmt.Sprintf("k%03d", i)
		if f := woi3BodyField(t, body, woi3APKeys, "default", k); f["value"] != "v-"+k || f["isSensitive"] != true {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		t.Errorf("%d of 200 entries not injected with value+isSensitive=true (first %s)", len(missing), missing[0])
	}
}

// Row 19 (regression: an empty map changes nothing): empty send set leaves
// the body exactly as the engine builds it today and adds no diagnostics.
func TestWOI3_L3_19_InjectEmptySendSetNoop(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	diags := h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "region", value: "us-east-1"}}}),
		"credential_values_wo":         woi3Map(),
		"credential_values_wo_version": woi3Num(1),
	}))
	if len(diags) != 0 {
		t.Fatalf("empty send set must add no diagnostics, got %v", diags)
	}
	f := woi3BodyField(t, h.lastWrite("POST"), woi3APKeys, "default", "region")
	if len(f) != 2 || f["key"] != "region" || f["value"] != "us-east-1" {
		t.Errorf("body element changed by an empty send set: %v", f)
	}
}

// Row 20
func TestWOI3_L3_20_InjectErrNoCredentialElement(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	woi3CreateErr(t, h, map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
		"credential_values_wo":         woi3Map("prod-eu/secret_key", woi3Secret),
		"credential_values_wo_version": woi3Num(1),
	}, woi3Attr, "prod-eu/secret_key")
}

// Row 21
func TestWOI3_L3_21_InjectErrNoField(t *testing.T) {
	t.Parallel()
	t.Run("list", func(t *testing.T) {
		t.Parallel()
		h := newWOI3Real(t)
		woi3CreateErr(t, h, map[string]tftypes.Value{
			"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
			"credential_values_wo":         woi3Map("default/secretAccessKey", woi3Secret),
			"credential_values_wo_version": woi3Num(1),
		}, woi3Attr, "default/secretAccessKey")
	})
	t.Run("object", func(t *testing.T) {
		t.Parallel()
		h := newWOI3Real(t)
		woi3CreateErr(t, h, map[string]tftypes.Value{
			"system_credential":                   h.sysCred("sys", woi3F{key: "token"}),
			"system_credential_values_wo":         woi3Map("password", woi3Secret),
			"system_credential_values_wo_version": woi3Num(1),
		}, woi3SysAttr, "password")
	})
}

// Row 22
func TestWOI3_L3_22_InjectErrNoFieldsSlot(t *testing.T) {
	t.Parallel()
	t.Run("list", func(t *testing.T) {
		t.Parallel()
		h := newWOI3Real(t)
		woi3CreateErr(t, h, map[string]tftypes.Value{
			"credentials":                  h.creds(woi3C{name: "default", nullFields: true}),
			"credential_values_wo":         woi3Map("default/secret_key", woi3Secret),
			"credential_values_wo_version": woi3Num(1),
		}, woi3Attr, "default/secret_key")
	})
	t.Run("object", func(t *testing.T) {
		t.Parallel()
		h := newWOI3Real(t)
		woi3CreateErr(t, h, map[string]tftypes.Value{
			"system_credential":                   h.sysCred("sys"),
			"system_credential_values_wo":         woi3Map("token", woi3Secret),
			"system_credential_values_wo_version": woi3Num(1),
		}, woi3SysAttr, "token")
	})
}

// Row 23: the fields slot replaced by a non-list constant.
func TestWOI3_L3_23_InjectErrFieldsSlotNotList(t *testing.T) {
	t.Parallel()
	for name, val := range map[string]any{"map": map[string]any{"token": "x"}, "string": "x"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newWOI3Fixture(t, map[string]any{
				"createConstants": []any{map[string]any{"path": "systemCredential.dataEx", "value": val}},
			}, nil)
			woi3CreateErr(t, h, map[string]tftypes.Value{
				"system_credential":                   h.sysCred("sys", woi3F{key: "token"}),
				"system_credential_values_wo":         woi3Map("token", woi3Secret),
				"system_credential_values_wo_version": woi3Num(1),
			}, woi3SysAttr, "token")
		})
	}
}

// Row 24
func TestWOI3_L3_24_InjectErrTargetAbsent(t *testing.T) {
	t.Parallel()
	t.Run("list", func(t *testing.T) {
		t.Parallel()
		h := newWOI3Real(t)
		woi3CreateErr(t, h, map[string]tftypes.Value{
			"credential_values_wo":         woi3Map("default/secret_key", woi3Secret),
			"credential_values_wo_version": woi3Num(1),
		}, woi3Attr, "default/secret_key")
	})
	t.Run("object", func(t *testing.T) {
		t.Parallel()
		h := newWOI3Real(t)
		woi3CreateErr(t, h, map[string]tftypes.Value{
			"system_credential_values_wo":         woi3Map("token", woi3Secret),
			"system_credential_values_wo_version": woi3Num(1),
		}, woi3SysAttr, "token")
	})
}

// Row 25: target slot is JSON null in the built body.
func TestWOI3_L3_25_InjectErrTargetNull(t *testing.T) {
	t.Parallel()
	h := newWOI3Fixture(t, map[string]any{
		"requestConstants": []any{map[string]any{"path": "credentials", "value": nil}},
	}, nil)
	woi3CreateErr(t, h, map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
		"credential_values_wo":         woi3Map("default/secret_key", woi3Secret),
		"credential_values_wo_version": woi3Num(1),
	}, woi3Attr, "default/secret_key")
}

// Row 26: request/create/update constants replace the target slot.
func TestWOI3_L3_26_InjectErrSlotReplacedByConstant(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, opt string
		val       any
		update    bool
	}{
		{"requestConstants string", "requestConstants", "x", false},
		{"createConstants object", "createConstants", map[string]any{}, false},
		{"updateConstants string", "updateConstants", "x", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newWOI3Fixture(t, map[string]any{
				c.opt: []any{map[string]any{"path": "credentials", "value": c.val}},
			}, nil)
			creds := h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}})
			cfg := h.obj(map[string]tftypes.Value{
				"credentials":                  creds,
				"credential_values_wo":         woi3Map("default/secret_key", woi3Secret),
				"credential_values_wo_version": woi3Num(2),
			})
			if !c.update {
				woi3WantKeyErr(t, h, h.create(cfg), woi3Attr, "default/secret_key")
				return
			}
			prior := h.prior(map[string]tftypes.Value{"credentials": creds, "credential_values_wo_version": woi3Num(1)})
			woi3WantKeyErr(t, h, h.update(prior, cfg), woi3Attr, "default/secret_key")
		})
	}
}

// Row 27: idRequestPath writes the object id over the target slot on update.
func TestWOI3_L3_27_InjectErrSlotReplacedByIDRequestPath(t *testing.T) {
	t.Parallel()
	h := newWOI3Fixture(t, map[string]any{"idRequestPath": "credentials"}, nil)
	creds := h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}})
	prior := h.prior(map[string]tftypes.Value{"credentials": creds, "credential_values_wo_version": woi3Num(1)})
	woi3WantKeyErr(t, h, h.update(prior, h.obj(map[string]tftypes.Value{
		"credentials":                  creds,
		"credential_values_wo":         woi3Map("default/secret_key", woi3Secret),
		"credential_values_wo_version": woi3Num(2),
	})), woi3Attr, "default/secret_key")
}

// Row 28: list target slot is an object; object target slot is a list.
func TestWOI3_L3_28_InjectErrSlotWrongShape(t *testing.T) {
	t.Parallel()
	t.Run("list target is object", func(t *testing.T) {
		t.Parallel()
		h := newWOI3Fixture(t, map[string]any{
			"createConstants": []any{map[string]any{"path": "credentials", "value": map[string]any{"name": "default", "dataEx": []any{map[string]any{"key": "secret_key"}}}}},
		}, nil)
		woi3CreateErr(t, h, map[string]tftypes.Value{
			"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
			"credential_values_wo":         woi3Map("default/secret_key", woi3Secret),
			"credential_values_wo_version": woi3Num(1),
		}, woi3Attr, "default/secret_key")
	})
	t.Run("object target is list", func(t *testing.T) {
		t.Parallel()
		h := newWOI3Fixture(t, map[string]any{
			"createConstants": []any{map[string]any{"path": "systemCredential", "value": []any{map[string]any{"name": "sys", "dataEx": []any{map[string]any{"key": "token"}}}}}},
		}, nil)
		woi3CreateErr(t, h, map[string]tftypes.Value{
			"system_credential":                   h.sysCred("sys", woi3F{key: "token"}),
			"system_credential_values_wo":         woi3Map("token", woi3Secret),
			"system_credential_values_wo_version": woi3Num(1),
		}, woi3SysAttr, "token")
	})
}

// Row 29: ambiguity is an error, never a first-match guess.
func TestWOI3_L3_29_InjectErrAmbiguous(t *testing.T) {
	t.Parallel()
	t.Run("duplicate credential name", func(t *testing.T) {
		t.Parallel()
		h := newWOI3Real(t)
		woi3CreateErr(t, h, map[string]tftypes.Value{
			"credentials": h.creds(
				woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}},
				woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
			"credential_values_wo":         woi3Map("default/secret_key", woi3Secret),
			"credential_values_wo_version": woi3Num(1),
		}, woi3Attr, "default/secret_key")
	})
	t.Run("duplicate field key", func(t *testing.T) {
		t.Parallel()
		h := newWOI3Real(t)
		woi3CreateErr(t, h, map[string]tftypes.Value{
			"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}, {key: "secret_key"}}}),
			"credential_values_wo":         woi3Map("default/secret_key", woi3Secret),
			"credential_values_wo_version": woi3Num(1),
		}, woi3Attr, "default/secret_key")
	})
	t.Run("duplicate system field key", func(t *testing.T) {
		t.Parallel()
		h := newWOI3Real(t)
		woi3CreateErr(t, h, map[string]tftypes.Value{
			"system_credential":                   h.sysCred("sys", woi3F{key: "token"}, woi3F{key: "token"}),
			"system_credential_values_wo":         woi3Map("token", woi3Secret),
			"system_credential_values_wo_version": woi3Num(1),
		}, woi3SysAttr, "token")
	})
}

// Row 30: config value and map entry for the same pair conflict.
func TestWOI3_L3_30_InjectErrLeafAlreadySet(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	woi3CreateErr(t, h, map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key", value: "plain-in-config"}}}),
		"credential_values_wo":         woi3Map("default/secret_key", woi3Secret),
		"credential_values_wo_version": woi3Num(1),
	}, woi3Attr, "default/secret_key")
}

// Row 31
func TestWOI3_L3_31_InjectErrEmptyMapValue(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	woi3CreateErr(t, h, map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
		"credential_values_wo":         woi3Map("default/secret_key", ""),
		"credential_values_wo_version": woi3Num(1),
	}, woi3Attr, "default/secret_key")
}

// Row 32: every bad key gets its own diagnostic; no HTTP call.
func TestWOI3_L3_32_InjectSeveralBadKeysAllReported(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	bad := []string{"no-slash-key", "ghost/secret_key", "default/ghost_field"}
	diags := h.create(h.obj(map[string]tftypes.Value{
		"credentials": h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
		"credential_values_wo": woi3Map("default/secret_key", woi3Secret,
			bad[0], "v0", bad[1], "v1", bad[2], "v2"),
		"credential_values_wo_version": woi3Num(1),
	}))
	for _, k := range bad {
		woi3WantKeyErr(t, h, diags, woi3Attr, k)
		n := 0
		for _, d := range diags.Errors() {
			if strings.Contains(d.Summary()+" "+d.Detail(), `"`+k+`"`) {
				n++
			}
		}
		if n != 1 {
			t.Errorf("key %q reported in %d diagnostics, want exactly 1: %v", k, n, diags)
		}
	}
}

// ── send selection ────────────────────────────────────────────────────────────

func woi3TwoKeyCreds(h *woi3, names ...string) tftypes.Value {
	var cs []woi3C
	for _, n := range names {
		cs = append(cs, woi3C{name: n, fields: []woi3F{{key: "accessKeyId", sens: true}, {key: "secretAccessKey", sens: true}}})
	}
	return h.creds(cs...)
}

func woi3TwoKeyMap(cred, suffix string) tftypes.Value {
	return woi3Map(cred+"/accessKeyId", "ak"+suffix, cred+"/secretAccessKey", "sk"+suffix)
}

// Row 33
func TestWOI3_L3_33_SendM1CreateAll(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	woi3NoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  woi3TwoKeyCreds(h, "default"),
		"credential_values_wo":         woi3TwoKeyMap("default", "-1"),
		"credential_values_wo_version": woi3Num(1),
	})))
	body := h.lastWrite("POST")
	woi3WantSent(t, body, woi3APKeys, "default", "accessKeyId", "ak-1")
	woi3WantSent(t, body, woi3APKeys, "default", "secretAccessKey", "sk-1")
}

// Row 34: update-after-create sends every entry in the PUT as well.
func TestWOI3_L3_34_SendM2UpdateAfterCreateAll(t *testing.T) {
	t.Parallel()
	h := newWOI3Fixture(t, map[string]any{"updateAfterCreate": true}, nil)
	woi3NoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  woi3TwoKeyCreds(h, "default"),
		"credential_values_wo":         woi3TwoKeyMap("default", "-1"),
		"credential_values_wo_version": woi3Num(1),
	})))
	for _, m := range []string{"POST", "PUT"} {
		body := h.lastWrite(m)
		woi3WantSent(t, body, woi3APKeys, "default", "accessKeyId", "ak-1")
		woi3WantSent(t, body, woi3APKeys, "default", "secretAccessKey", "sk-1")
	}
}

// woi3UpdateCase runs an update from prior (creds, version) to cfg (creds,
// map, version) on admin_provider and returns the PUT body.
func woi3UpdateCase(t *testing.T, h *woi3, prior, cfg map[string]tftypes.Value) map[string]any {
	t.Helper()
	woi3NoErr(t, h.update(h.prior(prior), h.obj(cfg)))
	return h.lastWrite("PUT")
}

// Row 35: migration from value: prior plaintext value, version null -> 1.
func TestWOI3_L3_35_SendM3VersionNullTo1All(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	body := woi3UpdateCase(t, h, map[string]tftypes.Value{
		"credentials": h.creds(woi3C{name: "default", fields: []woi3F{
			{key: "accessKeyId", value: "old-ak", sens: true}, {key: "secretAccessKey", value: "old-sk", sens: true}}}),
	}, map[string]tftypes.Value{
		"credentials":                  woi3TwoKeyCreds(h, "default"),
		"credential_values_wo":         woi3TwoKeyMap("default", "-1"),
		"credential_values_wo_version": woi3Num(1),
	})
	woi3WantSent(t, body, woi3APKeys, "default", "accessKeyId", "ak-1")
	woi3WantSent(t, body, woi3APKeys, "default", "secretAccessKey", "sk-1")
}

func woi3VersionChange(t *testing.T, from, to int) {
	h := newWOI3Real(t)
	creds := woi3TwoKeyCreds(h, "default")
	body := woi3UpdateCase(t, h, map[string]tftypes.Value{
		"credentials": creds, "credential_values_wo_version": woi3Num(from),
	}, map[string]tftypes.Value{
		"credentials":                  creds,
		"credential_values_wo":         woi3TwoKeyMap("default", "-new"),
		"credential_values_wo_version": woi3Num(to),
	})
	woi3WantSent(t, body, woi3APKeys, "default", "accessKeyId", "ak-new")
	woi3WantSent(t, body, woi3APKeys, "default", "secretAccessKey", "sk-new")
}

// Row 36
func TestWOI3_L3_36_SendM4Version1To2All(t *testing.T) {
	t.Parallel()
	woi3VersionChange(t, 1, 2)
}

// Row 37 (absence row): unchanged version, every pair already in prior state.
// A description change forces a real PUT.
func TestWOI3_L3_37_SendM5UnchangedNone(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	creds := woi3TwoKeyCreds(h, "default")
	body := woi3UpdateCase(t, h, map[string]tftypes.Value{
		"credentials": creds, "credential_values_wo_version": woi3Num(1), "description": str("a"),
	}, map[string]tftypes.Value{
		"credentials": creds, "credential_values_wo": woi3TwoKeyMap("default", "-1"),
		"credential_values_wo_version": woi3Num(1), "description": str("b"),
	})
	woi3WantNotSent(t, body, woi3APKeys, "default", "accessKeyId")
	woi3WantNotSent(t, body, woi3APKeys, "default", "secretAccessKey")
}

// Row 38: a new field key not in prior state is sent; the existing pair is not.
func TestWOI3_L3_38_SendM6NewFieldOnly(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	body := woi3UpdateCase(t, h, map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "accessKeyId", sens: true}}}),
		"credential_values_wo_version": woi3Num(1),
	}, map[string]tftypes.Value{
		"credentials":                  woi3TwoKeyCreds(h, "default"),
		"credential_values_wo":         woi3TwoKeyMap("default", "-1"),
		"credential_values_wo_version": woi3Num(1),
	})
	woi3WantNotSent(t, body, woi3APKeys, "default", "accessKeyId")
	woi3WantSent(t, body, woi3APKeys, "default", "secretAccessKey", "sk-1")
}

// Row 39: a renamed credential's pairs are sent; an unchanged one's are not.
func TestWOI3_L3_39_SendM7RenamedCredential(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	m := map[string]tftypes.Value{}
	_ = woi3TwoKeyMap("prod-eu", "-new").As(&m)
	var keep map[string]tftypes.Value
	_ = woi3TwoKeyMap("keep", "-keep").As(&keep)
	for k, v := range keep {
		m[k] = v
	}
	body := woi3UpdateCase(t, h, map[string]tftypes.Value{
		"credentials": woi3TwoKeyCreds(h, "prod-old", "keep"), "credential_values_wo_version": woi3Num(1),
	}, map[string]tftypes.Value{
		"credentials":                  woi3TwoKeyCreds(h, "prod-eu", "keep"),
		"credential_values_wo":         tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, m),
		"credential_values_wo_version": woi3Num(1),
	})
	woi3WantSent(t, body, woi3APKeys, "prod-eu", "accessKeyId", "ak-new")
	woi3WantSent(t, body, woi3APKeys, "prod-eu", "secretAccessKey", "sk-new")
	woi3WantNotSent(t, body, woi3APKeys, "keep", "accessKeyId")
	woi3WantNotSent(t, body, woi3APKeys, "keep", "secretAccessKey")
}

// Row 40: a lower version is still a change.
func TestWOI3_L3_40_SendM8Version2To1All(t *testing.T) {
	t.Parallel()
	woi3VersionChange(t, 2, 1)
}

// Row 41 (absence row): map and version removed -> nothing injected.
func TestWOI3_L3_41_SendM9MapRemovedNone(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	creds := woi3TwoKeyCreds(h, "default")
	body := woi3UpdateCase(t, h, map[string]tftypes.Value{
		"credentials": creds, "credential_values_wo_version": woi3Num(1), "description": str("a"),
	}, map[string]tftypes.Value{"credentials": creds, "description": str("b")})
	woi3WantNotSent(t, body, woi3APKeys, "default", "accessKeyId")
	woi3WantNotSent(t, body, woi3APKeys, "default", "secretAccessKey")
}

// Row 42 (regression): v0.7.0 state with plaintext value, user still on value.
func TestWOI3_L3_42_SendM10LegacyValueBodyUnchanged(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	creds := h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key", value: "legacy-plain", sens: true}}})
	body := woi3UpdateCase(t, h, map[string]tftypes.Value{
		"credentials": creds, "description": str("a"),
	}, map[string]tftypes.Value{"credentials": creds, "description": str("b")})
	f := woi3BodyField(t, body, woi3APKeys, "default", "secret_key")
	want := map[string]any{"key": "secret_key", "value": "legacy-plain", "isSensitive": true}
	if fmt.Sprint(f) != fmt.Sprint(want) {
		t.Errorf("legacy body element = %v, want exactly %v", f, want)
	}
}

// Row 43 (absence row): after import the pair exists in state with value null
// (and is_sensitive as read); it counts as present -> not sent.
func TestWOI3_L3_43_SendM11ImportedNullCountsPresent(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	body := woi3UpdateCase(t, h, map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
		"credential_values_wo_version": woi3Num(1), "description": str("a"),
	}, map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
		"credential_values_wo":         woi3Map("default/secret_key", woi3Secret),
		"credential_values_wo_version": woi3Num(1), "description": str("b"),
	})
	woi3WantNotSent(t, body, woi3APKeys, "default", "secret_key")
}

// Row 44: a value unknown at plan (computed is_sensitive unknown in the plan)
// is sent from config at apply.
func TestWOI3_L3_44_SendM12UnknownAtPlanSentFromConfig(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	cfg := h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
		"credential_values_wo":         woi3Map("default/secret_key", woi3Secret),
		"credential_values_wo_version": woi3Num(1),
	})
	plan := h.planOf(cfg, nil)
	var pm map[string]tftypes.Value
	_ = plan.As(&pm)
	pm["credentials"] = h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key", sens: woi3Unknown}}})
	woi3NoErr(t, h.createWithPlan(cfg, tftypes.NewValue(h.typ, pm)))
	woi3WantSent(t, h.lastWrite("POST"), woi3APKeys, "default", "secret_key", woi3Secret)
}

// Row 45: the system map's version is independent of the credential map's.
func TestWOI3_L3_45_SendM13SystemVersionIndependent(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name           string
		credTo, sysTo  int
		credSent, sysS bool
	}{
		{"system bumped", 1, 2, false, true},
		{"credentials bumped", 2, 1, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newWOI3Real(t)
			creds := h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key", sens: true}}})
			sys := h.sysCred("sys", woi3F{key: "token", sens: true})
			body := woi3UpdateCase(t, h, map[string]tftypes.Value{
				"credentials": creds, "credential_values_wo_version": woi3Num(1),
				"system_credential": sys, "system_credential_values_wo_version": woi3Num(1),
			}, map[string]tftypes.Value{
				"credentials": creds, "credential_values_wo": woi3Map("default/secret_key", "cred-v"),
				"credential_values_wo_version": woi3Num(c.credTo),
				"system_credential":            sys, "system_credential_values_wo": woi3Map("token", "sys-v"),
				"system_credential_values_wo_version": woi3Num(c.sysTo),
			})
			if c.credSent {
				woi3WantSent(t, body, woi3APKeys, "default", "secret_key", "cred-v")
			} else {
				woi3WantNotSent(t, body, woi3APKeys, "default", "secret_key")
			}
			if c.sysS {
				woi3WantSent(t, body, woi3APSysKeys, "", "token", "sys-v")
			} else {
				woi3WantNotSent(t, body, woi3APSysKeys, "", "token")
			}
		})
	}
}

// Row 46 (absence row): description-only update with the map in use: no value
// at targeted elements, isSensitive true carried from plan/state.
func TestWOI3_L3_46_SendM14DescriptionOnly(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	creds := h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key", sens: true}}})
	body := woi3UpdateCase(t, h, map[string]tftypes.Value{
		"credentials": creds, "credential_values_wo_version": woi3Num(1), "description": str("a"),
	}, map[string]tftypes.Value{
		"credentials": creds, "credential_values_wo": woi3Map("default/secret_key", woi3Secret),
		"credential_values_wo_version": woi3Num(1), "description": str("b"),
	})
	woi3WantNotSent(t, body, woi3APKeys, "default", "secret_key")
	if f := woi3BodyField(t, body, woi3APKeys, "default", "secret_key"); f["isSensitive"] != true {
		t.Errorf("isSensitive must stay true from plan/state, got %v", f["isSensitive"])
	}
	if body["description"] != "b" {
		t.Errorf("description not sent: %v", body)
	}
}

// Row 47 (absence row): a non-selected key whose element was removed from
// config is not resolved at run time (ValidateConfig reports it instead).
func TestWOI3_L3_47_SendM15UnselectedStaleKeyNoError(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	woi3UpdateCase(t, h, map[string]tftypes.Value{
		"credentials": h.creds(
			woi3C{name: "default", fields: []woi3F{{key: "secret_key", sens: true}}},
			woi3C{name: "gone", fields: []woi3F{{key: "k", sens: true}}}),
		"credential_values_wo_version": woi3Num(1), "description": str("a"),
	}, map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key", sens: true}}}),
		"credential_values_wo":         woi3Map("default/secret_key", woi3Secret, "gone/k", "stale"),
		"credential_values_wo_version": woi3Num(1), "description": str("b"),
	})
}

// ── read guard (keepShadowedNullInto) ─────────────────────────────────────────

// woi3ReadPrior is admin_provider state with credentials default/secret_key
// (prior value pv) and system field token (prior sv), with the given versions.
func woi3ReadPrior(h *woi3, pv, sv any, credVer, sysVer any) tftypes.Value {
	set := map[string]tftypes.Value{
		"credentials":       h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key", value: pv, sens: true}}}),
		"system_credential": h.sysCred("sys", woi3F{key: "token", value: sv, sens: true}),
	}
	if credVer != nil {
		set["credential_values_wo_version"] = woi3Num(credVer.(int))
	}
	if sysVer != nil {
		set["system_credential_values_wo_version"] = woi3Num(sysVer.(int))
	}
	return h.prior(set)
}

func woi3GetBody(credVal, sysVal any) map[string]any {
	return map[string]any{
		"id": "prov-1", "name": "p-l3",
		"credentials": []any{map[string]any{"name": "default",
			"dataEx": []any{map[string]any{"key": "secret_key", "value": credVal, "isSensitive": true}}}},
		"systemCredential": map[string]any{"name": "sys",
			"dataEx": []any{map[string]any{"key": "token", "value": sysVal, "isSensitive": true}}},
	}
}

func woi3ReadTargetedNull(t *testing.T, resp string) {
	t.Helper()
	h := newWOI3Real(t)
	st, diags := h.read(woi3ReadPrior(h, nil, nil, 1, 1), woi3GetBody(resp, resp))
	woi3NoErr(t, diags)
	if v := woi3StateValue(t, st, "default", "secret_key"); !v.IsNull() {
		t.Errorf("targeted credentials pair must stay null on read of %q, got %v", resp, v)
	}
	if v := woi3StateValue(t, st, "", "token"); !v.IsNull() {
		t.Errorf("targeted system pair must stay null on read of %q, got %v", resp, v)
	}
}

// Row 48 (expected regression via preserveOnEmptyResponse; plan says confirm).
func TestWOI3_L3_48_ReadGuardEmptyStaysNull(t *testing.T) {
	t.Parallel()
	woi3ReadTargetedNull(t, "")
}

// Row 49
func TestWOI3_L3_49_ReadGuardMaskedStaysNull(t *testing.T) {
	t.Parallel()
	woi3ReadTargetedNull(t, redactedPrefix+"abc")
}

// Row 50
func TestWOI3_L3_50_ReadGuardPlaintextStaysNull(t *testing.T) {
	t.Parallel()
	woi3ReadTargetedNull(t, "AKIAIOSFODNN7EXAMPLE")
}

// Row 51 (regression): a pair not targeted (its map's version is null) keeps
// the response, even while the other map is in use.
func TestWOI3_L3_51_ReadGuardNotTargetedKept(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	st, diags := h.read(woi3ReadPrior(h, nil, nil, 1, nil), woi3GetBody("cred-plain", "sys-plain"))
	woi3NoErr(t, diags)
	if v := woi3StateValue(t, st, "", "token"); !v.Equal(str("sys-plain")) {
		t.Errorf("non-targeted system pair must keep the response value, got %v", v)
	}
}

// Row 52 (regression): no map in use -> response kept everywhere.
func TestWOI3_L3_52_ReadGuardVersionNullKept(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	st, diags := h.read(woi3ReadPrior(h, nil, nil, nil, nil), woi3GetBody("cred-plain", "sys-plain"))
	woi3NoErr(t, diags)
	if v := woi3StateValue(t, st, "default", "secret_key"); !v.Equal(str("cred-plain")) {
		t.Errorf("credentials pair with no map in use must keep the response, got %v", v)
	}
	if v := woi3StateValue(t, st, "", "token"); !v.Equal(str("sys-plain")) {
		t.Errorf("system pair with no map in use must keep the response, got %v", v)
	}
}

// Row 53: response reorders dataEx and adds a server field; pairing is by key.
func TestWOI3_L3_53_ReadGuardReorderedServerAdded(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	prior := h.prior(map[string]tftypes.Value{
		"credentials": h.creds(woi3C{name: "default", fields: []woi3F{
			{key: "accessKeyId", sens: true}, {key: "secretAccessKey", sens: true}, {key: "region", value: "us-east-1"}}}),
		"credential_values_wo_version": woi3Num(1),
	})
	get := map[string]any{
		"id": "prov-1", "name": "p-l3",
		"credentials": []any{map[string]any{"name": "default", "dataEx": []any{
			map[string]any{"key": "serverAdded", "value": "srv"},
			map[string]any{"key": "region", "value": "us-east-1"},
			map[string]any{"key": "secretAccessKey", "value": "plain-sk", "isSensitive": true},
			map[string]any{"key": "accessKeyId", "value": "plain-ak", "isSensitive": true},
		}}},
	}
	st, diags := h.read(prior, get)
	woi3NoErr(t, diags)
	for _, k := range []string{"accessKeyId", "secretAccessKey"} {
		if v := woi3StateValue(t, st, "default", k); !v.IsNull() {
			t.Errorf("targeted %s must stay null after a reordered read, got %v", k, v)
		}
	}
	if v := woi3StateValue(t, st, "default", "region"); !v.Equal(str("us-east-1")) {
		t.Errorf("non-secret region must keep its value, got %v", v)
	}
}

// Row 54 (regression): legacy prior value 'secret' -> released behaviour.
func TestWOI3_L3_54_ReadGuardLegacyValueUnchanged(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ resp, want string }{{"", "secret"}, {"secret-rotated", "secret-rotated"}} {
		t.Run(fmt.Sprintf("%q", c.resp), func(t *testing.T) {
			t.Parallel()
			h := newWOI3Real(t)
			st, diags := h.read(woi3ReadPrior(h, "secret", nil, 1, nil), woi3GetBody(c.resp, ""))
			woi3NoErr(t, diags)
			if v := woi3StateValue(t, st, "default", "secret_key"); !v.Equal(str(c.want)) {
				t.Errorf("legacy value with response %q: got %v, want %q", c.resp, v, c.want)
			}
		})
	}
}
