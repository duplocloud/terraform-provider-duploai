package duplocloud

// Create, update and read of write-only maps: how map entries are placed
// into the credential fields of the request body, when they are sent, the
// read guard that keeps targeted values null, and end-to-end admin_provider runs.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// woiCreateOne creates admin_provider with credentials [{cred, [{field}]}]
// and credential_values_wo {key: woiSecret}.
func woiCreateOne(t *testing.T, cred, field, key string) *woiEngine {
	t.Helper()
	h := newWOIEngineAdminProvider(t)
	cfg := h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woiCred{name: cred, fields: []woiField{{key: field}}}),
		"credential_values_wo":         woiStrMap(key, woiSecret),
		"credential_values_wo_version": woiNum(1),
	})
	woiNoErr(t, h.create(cfg))
	return h
}

// woiCreateErr creates admin_provider with the given credentials and map and
// expects the named-key error before any HTTP call.
func woiCreateErr(t *testing.T, h *woiEngine, set map[string]tftypes.Value, attr, key string) {
	t.Helper()
	woiWantKeyErr(t, h, h.create(h.obj(set)), attr, key)
}

// woiNoTerraformNameKeys fails when the body carries a Terraform attribute name
// instead of its apiPath.
func woiNoTerraformNameKeys(t *testing.T, body map[string]any) {
	t.Helper()
	keys := map[string]bool{}
	woiBodyKeys(body, keys)
	for _, bad := range []string{"credential_fields", "is_sensitive", "system_credential", "credential_values_wo", "system_credential_values_wo"} {
		if keys[bad] {
			t.Errorf("body carries Terraform name %q instead of its apiPath: %v", bad, body)
		}
	}
}

// The value lands in the POST body under the API names, and the applied state
// keeps the planned null value even though the echoing backend returns the
// secret.
func TestWriteOnlyInto_Create_SendsValueUnderApiPathKeys(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	st, diags := h.createState(h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}}}),
		"credential_values_wo":         woiStrMap("default/secret_key", woiSecret),
		"credential_values_wo_version": woiNum(1),
	}))
	woiNoErr(t, diags)
	body := h.lastWrite("POST")
	woiWantSent(t, body, woiCredNames, "default", "secret_key", woiSecret)
	woiNoTerraformNameKeys(t, body)
	if v := woiStateValue(t, st, "default", "secret_key"); !v.IsNull() {
		t.Errorf("planned null credential_fields value must stay null in the applied state, got %v", v)
	}
}

// Keys split at the last '/', so credential names may contain '/'. Case is
// kept exactly, and unicode and long names work.
func TestWriteOnlyInto_Create_KeyFormsResolve(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, cred, field string }{
		{"slash in credential name", "team/a", "accessKeyId"},
		{"mixed case", "Prod", "AccessKeyId"},
		{"unicode", "prød-ü/东京", "clé-秘密"},
		{"1000 chars", strings.Repeat("c", 500), strings.Repeat("f", 499)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := woiCreateOne(t, c.cred, c.field, c.cred+"/"+c.field)
			woiWantSent(t, h.lastWrite("POST"), woiCredNames, c.cred, c.field, woiSecret)
		})
	}
}

// A key with no '/', an empty side, or a whitespace-only side is rejected by
// name before any request. The whitespace cases declare matching whitespace
// names in config so only the split rule can reject them.
func TestWriteOnlyInto_Create_MalformedKeyRejected(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ key, cred, field string }{
		{"secret_key", "default", "secret_key"},
		{"/secret_key", "default", "secret_key"},
		{"default/", "default", "secret_key"},
		{"  /secret_key", "  ", "secret_key"},
		{"default/ \t", "default", " \t"},
		{"", "default", "secret_key"},
	} {
		t.Run(fmt.Sprintf("%q", c.key), func(t *testing.T) {
			t.Parallel()
			h := newWOIEngineAdminProvider(t)
			woiCreateErr(t, h, map[string]tftypes.Value{
				"credentials":                  h.creds(woiCred{name: c.cred, fields: []woiField{{key: c.field}}}),
				"credential_values_wo":         woiStrMap(c.key, woiSecret),
				"credential_values_wo_version": woiNum(1),
			}, woiCredAttr, c.key)
		})
	}
}

func TestWriteOnlyInto_SplitKey(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		key, name, field string
		ok               bool
	}{
		{"default/secret_key", "default", "secret_key", true},
		{"team/a/accessKeyId", "team/a", "accessKeyId", true},
		{"Prod/AccessKeyId", "Prod", "AccessKeyId", true},
		{"secret_key", "", "", false},
		{"/secret_key", "", "", false},
		{"default/", "", "", false},
		{"  /k", "", "", false},
		{"n/ \t", "", "", false},
		{"", "", "", false},
		{"/", "", "", false},
	} {
		n, f, err := splitWriteOnlyIntoKey(c.key)
		if (err == nil) != c.ok || n != c.name || f != c.field {
			t.Errorf("split(%q) = (%q, %q, %v), want (%q, %q, ok=%v)", c.key, n, f, err, c.name, c.field, c.ok)
		}
	}
}

func TestWriteOnlyInto_Create_SendsSystemCredentialValue(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	woiNoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"system_credential":                   h.sysCred("sys", woiField{key: "password"}),
		"system_credential_values_wo":         woiStrMap("password", woiSecret),
		"system_credential_values_wo_version": woiNum(1),
	})))
	body := h.lastWrite("POST")
	woiWantSent(t, body, woiSysCredNames, "", "password", woiSecret)
	woiNoTerraformNameKeys(t, body)
}

// Non-default apiPaths everywhere prove no API name is hard-coded.
func TestWriteOnlyInto_Create_UsesNonDefaultApiPaths(t *testing.T) {
	t.Parallel()
	retarget := func(a woiAttr) woiAttr {
		a = woiWithAttr(a, "apiPath", "creds")
		a = woiTweakNested(a, []string{"name"}, "apiPath", "credName")
		a = woiTweakNested(a, []string{"credential_fields"}, "apiPath", "fields")
		a = woiTweakNested(a, []string{"credential_fields", "key"}, "apiPath", "fieldKey")
		a = woiTweakNested(a, []string{"credential_fields", "value"}, "apiPath", "secret")
		return woiTweakNested(a, []string{"credential_fields", "is_sensitive"}, "apiPath", "sens")
	}
	h := newWOIEngineFixture(t, nil, woiTweakTarget("credentials", retarget))
	woiNoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}}}),
		"credential_values_wo":         woiStrMap("default/secret_key", woiSecret),
		"credential_values_wo_version": woiNum(1),
	})))
	body := h.lastWrite("POST")
	woiWantSent(t, body, woiBodyNames{"creds", "credName", "fields", "fieldKey", "secret", "sens"}, "default", "secret_key", woiSecret)
	for _, k := range []string{"credentials", "dataEx", "value", "isSensitive"} {
		keys := map[string]bool{}
		woiBodyKeys(body, keys)
		if keys[k] {
			t.Errorf("body carries the default name %q although the spec maps it elsewhere: %v", k, body)
		}
	}
}

// Target with distinct createPath/updatePath.
func TestWriteOnlyInto_Write_UsesCreateAndUpdatePaths(t *testing.T) {
	t.Parallel()
	split := func(a woiAttr) woiAttr {
		a = woiWithAttr(a, "createPath", "createCreds")
		return woiWithAttr(a, "updatePath", "updateCreds")
	}
	h := newWOIEngineFixture(t, nil, woiTweakTarget("credentials", split))
	creds := h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}}})
	woiNoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  creds,
		"credential_values_wo":         woiStrMap("default/secret_key", woiSecret),
		"credential_values_wo_version": woiNum(1),
	})))
	ck := woiCredNames
	ck.target = "createCreds"
	woiWantSent(t, h.lastWrite("POST"), ck, "default", "secret_key", woiSecret)

	prior := h.prior(map[string]tftypes.Value{"credentials": creds, "credential_values_wo_version": woiNum(1)})
	woiNoErr(t, h.update(prior, h.obj(map[string]tftypes.Value{
		"credentials":                  creds,
		"credential_values_wo":         woiStrMap("default/secret_key", woiSecret+"-2"),
		"credential_values_wo_version": woiNum(2),
	})))
	uk := woiCredNames
	uk.target = "updateCreds"
	woiWantSent(t, h.lastWrite("PUT"), uk, "default", "secret_key", woiSecret+"-2")
}

// ── inject ────────────────────────────────────────────────────────────────────

func TestWriteOnlyInto_Create_FillsOnlyTargetedFields(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	woiNoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"credentials": h.creds(
			woiCred{name: "default", fields: []woiField{{key: "accessKeyId"}, {key: "secretAccessKey"}, {key: "region", value: "us-east-1"}}},
			woiCred{name: "backup", fields: []woiField{{key: "accessKeyId"}, {key: "secretAccessKey"}}},
			woiCred{name: "other", fields: []woiField{{key: "x", value: "y", sens: false}}},
		),
		"credential_values_wo": woiStrMap(
			"default/accessKeyId", "d-ak", "default/secretAccessKey", "d-sk",
			"backup/accessKeyId", "b-ak", "backup/secretAccessKey", "b-sk"),
		"credential_values_wo_version": woiNum(1),
	})))
	body := h.lastWrite("POST")
	woiWantSent(t, body, woiCredNames, "default", "accessKeyId", "d-ak")
	woiWantSent(t, body, woiCredNames, "default", "secretAccessKey", "d-sk")
	woiWantSent(t, body, woiCredNames, "backup", "accessKeyId", "b-ak")
	woiWantSent(t, body, woiCredNames, "backup", "secretAccessKey", "b-sk")
	if r := woiBodyField(t, body, woiCredNames, "default", "region"); r["value"] != "us-east-1" || r["isSensitive"] != nil {
		t.Errorf("non-targeted field region changed: %v", r)
	}
	if o := woiBodyField(t, body, woiCredNames, "other", "x"); o["value"] != "y" || o["isSensitive"] != false {
		t.Errorf("non-targeted credential changed: %v", o)
	}
	if n := len(body["credentials"].([]any)); n != 3 {
		t.Errorf("credentials elements = %d, want 3 (nothing appended)", n)
	}
}

func TestWriteOnlyInto_Create_SystemCredentialKeepsOtherFields(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	woiNoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"system_credential":                   h.sysCred("sys", woiField{key: "token"}, woiField{key: "url", value: "https://x"}),
		"system_credential_values_wo":         woiStrMap("token", woiSecret),
		"system_credential_values_wo_version": woiNum(1),
	})))
	body := h.lastWrite("POST")
	woiWantSent(t, body, woiSysCredNames, "", "token", woiSecret)
	if u := woiBodyField(t, body, woiSysCredNames, "", "url"); u["value"] != "https://x" {
		t.Errorf("non-targeted system field changed: %v", u)
	}
}

func TestWriteOnlyInto_Create_ForcesIsSensitiveTrue(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	woiNoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key", sens: false}}}),
		"credential_values_wo":         woiStrMap("default/secret_key", woiSecret),
		"credential_values_wo_version": woiNum(1),
	})))
	woiWantSent(t, h.lastWrite("POST"), woiCredNames, "default", "secret_key", woiSecret)
}

func TestWriteOnlyInto_Create_SendsBothMapsWithCustomNames(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	woiNoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"credentials":                         h.creds(woiCred{name: "prod-eu", fields: []woiField{{key: "secretAccessKey"}}}),
		"credential_values_wo":                woiStrMap("prod-eu/secretAccessKey", woiSecret),
		"credential_values_wo_version":        woiNum(7),
		"system_credential":                   h.sysCred("sys-cred-eu-west", woiField{key: "apiToken"}),
		"system_credential_values_wo":         woiStrMap("apiToken", woiSecret+"-sys"),
		"system_credential_values_wo_version": woiNum(3),
	})))
	body := h.lastWrite("POST")
	woiWantSent(t, body, woiCredNames, "prod-eu", "secretAccessKey", woiSecret)
	woiWantSent(t, body, woiSysCredNames, "", "apiToken", woiSecret+"-sys")
}

func TestWriteOnlyInto_Create_Sends200Entries(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	var fs []woiField
	var kv []string
	for i := 0; i < 200; i++ {
		k := fmt.Sprintf("k%03d", i)
		fs = append(fs, woiField{key: k})
		kv = append(kv, "default/"+k, "v-"+k)
	}
	woiNoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woiCred{name: "default", fields: fs}),
		"credential_values_wo":         woiStrMap(kv...),
		"credential_values_wo_version": woiNum(1),
	})))
	body := h.lastWrite("POST")
	var missing []string
	for i := 0; i < 200; i++ {
		k := fmt.Sprintf("k%03d", i)
		if f := woiBodyField(t, body, woiCredNames, "default", k); f["value"] != "v-"+k || f["isSensitive"] != true {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		t.Errorf("%d of 200 entries not injected with value+isSensitive=true (first %s)", len(missing), missing[0])
	}
}

// An empty map changes nothing: the body stays exactly as the engine builds
// it without the map, and no diagnostics are added.
func TestWriteOnlyInto_Create_EmptyMapLeavesBodyUnchanged(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	diags := h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "region", value: "us-east-1"}}}),
		"credential_values_wo":         woiStrMap(),
		"credential_values_wo_version": woiNum(1),
	}))
	if len(diags) != 0 {
		t.Fatalf("empty send set must add no diagnostics, got %v", diags)
	}
	f := woiBodyField(t, h.lastWrite("POST"), woiCredNames, "default", "region")
	if len(f) != 2 || f["key"] != "region" || f["value"] != "us-east-1" {
		t.Errorf("body element changed by an empty send set: %v", f)
	}
}

func TestWriteOnlyInto_Create_UnknownCredentialRejected(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	woiCreateErr(t, h, map[string]tftypes.Value{
		"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}}}),
		"credential_values_wo":         woiStrMap("prod-eu/secret_key", woiSecret),
		"credential_values_wo_version": woiNum(1),
	}, woiCredAttr, "prod-eu/secret_key")
}

func TestWriteOnlyInto_Create_UnknownFieldRejected(t *testing.T) {
	t.Parallel()
	t.Run("list", func(t *testing.T) {
		t.Parallel()
		h := newWOIEngineAdminProvider(t)
		woiCreateErr(t, h, map[string]tftypes.Value{
			"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}}}),
			"credential_values_wo":         woiStrMap("default/secretAccessKey", woiSecret),
			"credential_values_wo_version": woiNum(1),
		}, woiCredAttr, "default/secretAccessKey")
	})
	t.Run("object", func(t *testing.T) {
		t.Parallel()
		h := newWOIEngineAdminProvider(t)
		woiCreateErr(t, h, map[string]tftypes.Value{
			"system_credential":                   h.sysCred("sys", woiField{key: "token"}),
			"system_credential_values_wo":         woiStrMap("password", woiSecret),
			"system_credential_values_wo_version": woiNum(1),
		}, woiSysCredAttr, "password")
	})
}

func TestWriteOnlyInto_Create_NullCredentialFieldsRejected(t *testing.T) {
	t.Parallel()
	t.Run("list", func(t *testing.T) {
		t.Parallel()
		h := newWOIEngineAdminProvider(t)
		woiCreateErr(t, h, map[string]tftypes.Value{
			"credentials":                  h.creds(woiCred{name: "default", nullFields: true}),
			"credential_values_wo":         woiStrMap("default/secret_key", woiSecret),
			"credential_values_wo_version": woiNum(1),
		}, woiCredAttr, "default/secret_key")
	})
	t.Run("object", func(t *testing.T) {
		t.Parallel()
		h := newWOIEngineAdminProvider(t)
		woiCreateErr(t, h, map[string]tftypes.Value{
			"system_credential":                   h.sysCred("sys"),
			"system_credential_values_wo":         woiStrMap("token", woiSecret),
			"system_credential_values_wo_version": woiNum(1),
		}, woiSysCredAttr, "token")
	})
}

// The fields slot replaced by a non-list constant.
func TestWriteOnlyInto_Create_CredentialFieldsNotListRejected(t *testing.T) {
	t.Parallel()
	for name, val := range map[string]any{"map": map[string]any{"token": "x"}, "string": "x"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newWOIEngineFixture(t, map[string]any{
				"createConstants": []any{map[string]any{"path": "systemCredential.dataEx", "value": val}},
			}, nil)
			woiCreateErr(t, h, map[string]tftypes.Value{
				"system_credential":                   h.sysCred("sys", woiField{key: "token"}),
				"system_credential_values_wo":         woiStrMap("token", woiSecret),
				"system_credential_values_wo_version": woiNum(1),
			}, woiSysCredAttr, "token")
		})
	}
}

func TestWriteOnlyInto_Create_TargetNotConfiguredRejected(t *testing.T) {
	t.Parallel()
	t.Run("list", func(t *testing.T) {
		t.Parallel()
		h := newWOIEngineAdminProvider(t)
		woiCreateErr(t, h, map[string]tftypes.Value{
			"credential_values_wo":         woiStrMap("default/secret_key", woiSecret),
			"credential_values_wo_version": woiNum(1),
		}, woiCredAttr, "default/secret_key")
	})
	t.Run("object", func(t *testing.T) {
		t.Parallel()
		h := newWOIEngineAdminProvider(t)
		woiCreateErr(t, h, map[string]tftypes.Value{
			"system_credential_values_wo":         woiStrMap("token", woiSecret),
			"system_credential_values_wo_version": woiNum(1),
		}, woiSysCredAttr, "token")
	})
}

// Target slot is JSON null in the built body.
func TestWriteOnlyInto_Create_TargetNullInBodyRejected(t *testing.T) {
	t.Parallel()
	h := newWOIEngineFixture(t, map[string]any{
		"requestConstants": []any{map[string]any{"path": "credentials", "value": nil}},
	}, nil)
	woiCreateErr(t, h, map[string]tftypes.Value{
		"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}}}),
		"credential_values_wo":         woiStrMap("default/secret_key", woiSecret),
		"credential_values_wo_version": woiNum(1),
	}, woiCredAttr, "default/secret_key")
}

// request/create/update constants replace the target slot.
func TestWriteOnlyInto_Write_TargetReplacedByConstantRejected(t *testing.T) {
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
			h := newWOIEngineFixture(t, map[string]any{
				c.opt: []any{map[string]any{"path": "credentials", "value": c.val}},
			}, nil)
			creds := h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}}})
			cfg := h.obj(map[string]tftypes.Value{
				"credentials":                  creds,
				"credential_values_wo":         woiStrMap("default/secret_key", woiSecret),
				"credential_values_wo_version": woiNum(2),
			})
			if !c.update {
				woiWantKeyErr(t, h, h.create(cfg), woiCredAttr, "default/secret_key")
				return
			}
			prior := h.prior(map[string]tftypes.Value{"credentials": creds, "credential_values_wo_version": woiNum(1)})
			woiWantKeyErr(t, h, h.update(prior, cfg), woiCredAttr, "default/secret_key")
		})
	}
}

// idRequestPath writes the object id over the target slot on update.
func TestWriteOnlyInto_Update_TargetReplacedByIDRequestPathRejected(t *testing.T) {
	t.Parallel()
	h := newWOIEngineFixture(t, map[string]any{"idRequestPath": "credentials"}, nil)
	creds := h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}}})
	prior := h.prior(map[string]tftypes.Value{"credentials": creds, "credential_values_wo_version": woiNum(1)})
	woiWantKeyErr(t, h, h.update(prior, h.obj(map[string]tftypes.Value{
		"credentials":                  creds,
		"credential_values_wo":         woiStrMap("default/secret_key", woiSecret),
		"credential_values_wo_version": woiNum(2),
	})), woiCredAttr, "default/secret_key")
}

// List target slot is an object; object target slot is a list.
func TestWriteOnlyInto_Create_TargetWrongShapeRejected(t *testing.T) {
	t.Parallel()
	t.Run("list target is object", func(t *testing.T) {
		t.Parallel()
		h := newWOIEngineFixture(t, map[string]any{
			"createConstants": []any{map[string]any{"path": "credentials", "value": map[string]any{"name": "default", "dataEx": []any{map[string]any{"key": "secret_key"}}}}},
		}, nil)
		woiCreateErr(t, h, map[string]tftypes.Value{
			"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}}}),
			"credential_values_wo":         woiStrMap("default/secret_key", woiSecret),
			"credential_values_wo_version": woiNum(1),
		}, woiCredAttr, "default/secret_key")
	})
	t.Run("object target is list", func(t *testing.T) {
		t.Parallel()
		h := newWOIEngineFixture(t, map[string]any{
			"createConstants": []any{map[string]any{"path": "systemCredential", "value": []any{map[string]any{"name": "sys", "dataEx": []any{map[string]any{"key": "token"}}}}}},
		}, nil)
		woiCreateErr(t, h, map[string]tftypes.Value{
			"system_credential":                   h.sysCred("sys", woiField{key: "token"}),
			"system_credential_values_wo":         woiStrMap("token", woiSecret),
			"system_credential_values_wo_version": woiNum(1),
		}, woiSysCredAttr, "token")
	})
}

// Ambiguity is an error, never a first-match guess.
func TestWriteOnlyInto_Create_AmbiguousMatchRejected(t *testing.T) {
	t.Parallel()
	t.Run("duplicate credential name", func(t *testing.T) {
		t.Parallel()
		h := newWOIEngineAdminProvider(t)
		woiCreateErr(t, h, map[string]tftypes.Value{
			"credentials": h.creds(
				woiCred{name: "default", fields: []woiField{{key: "secret_key"}}},
				woiCred{name: "default", fields: []woiField{{key: "secret_key"}}}),
			"credential_values_wo":         woiStrMap("default/secret_key", woiSecret),
			"credential_values_wo_version": woiNum(1),
		}, woiCredAttr, "default/secret_key")
	})
	t.Run("duplicate field key", func(t *testing.T) {
		t.Parallel()
		h := newWOIEngineAdminProvider(t)
		woiCreateErr(t, h, map[string]tftypes.Value{
			"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}, {key: "secret_key"}}}),
			"credential_values_wo":         woiStrMap("default/secret_key", woiSecret),
			"credential_values_wo_version": woiNum(1),
		}, woiCredAttr, "default/secret_key")
	})
	t.Run("duplicate system field key", func(t *testing.T) {
		t.Parallel()
		h := newWOIEngineAdminProvider(t)
		woiCreateErr(t, h, map[string]tftypes.Value{
			"system_credential":                   h.sysCred("sys", woiField{key: "token"}, woiField{key: "token"}),
			"system_credential_values_wo":         woiStrMap("token", woiSecret),
			"system_credential_values_wo_version": woiNum(1),
		}, woiSysCredAttr, "token")
	})
}

// Config value and map entry for the same pair conflict.
func TestWriteOnlyInto_Create_ValueAlsoInConfigRejected(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	woiCreateErr(t, h, map[string]tftypes.Value{
		"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key", value: "plain-in-config"}}}),
		"credential_values_wo":         woiStrMap("default/secret_key", woiSecret),
		"credential_values_wo_version": woiNum(1),
	}, woiCredAttr, "default/secret_key")
}

func TestWriteOnlyInto_Create_EmptyMapValueRejected(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	woiCreateErr(t, h, map[string]tftypes.Value{
		"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}}}),
		"credential_values_wo":         woiStrMap("default/secret_key", ""),
		"credential_values_wo_version": woiNum(1),
	}, woiCredAttr, "default/secret_key")
}

// Every bad key gets its own diagnostic; no HTTP call.
func TestWriteOnlyInto_Create_EveryBadKeyReportedOnce(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	bad := []string{"no-slash-key", "ghost/secret_key", "default/ghost_field"}
	diags := h.create(h.obj(map[string]tftypes.Value{
		"credentials": h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}}}),
		"credential_values_wo": woiStrMap("default/secret_key", woiSecret,
			bad[0], "v0", bad[1], "v1", bad[2], "v2"),
		"credential_values_wo_version": woiNum(1),
	}))
	for _, k := range bad {
		woiWantKeyErr(t, h, diags, woiCredAttr, k)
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

// updateAfterCreate + updateConstants replacing the target: the PUT body could
// never carry the secret, so Create must fail before the POST, not after it.
func TestWriteOnlyInto_UpdateAfterCreate_ConstantOverTargetFailsBeforePost(t *testing.T) {
	t.Parallel()
	h := newWOIEngineFixture(t, map[string]any{
		"updateAfterCreate": true,
		"updateConstants":   []any{map[string]any{"path": "credentials", "value": "x"}},
	}, nil)
	woiWantKeyErr(t, h, h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}}}),
		"credential_values_wo":         woiStrMap("default/secret_key", woiSecret),
		"credential_values_wo_version": woiNum(1),
	})), woiCredAttr, "default/secret_key")
}

// updateAfterCreate + idRequestPath on the target: the pre-check uses a
// placeholder id, so the collision is caught before the POST as well.
func TestWriteOnlyInto_UpdateAfterCreate_IDRequestPathOverTargetFailsBeforePost(t *testing.T) {
	t.Parallel()
	h := newWOIEngineFixture(t, map[string]any{"updateAfterCreate": true, "idRequestPath": "credentials"}, nil)
	woiWantKeyErr(t, h, h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}}}),
		"credential_values_wo":         woiStrMap("default/secret_key", woiSecret),
		"credential_values_wo_version": woiNum(1),
	})), woiCredAttr, "default/secret_key")
}

// Without a writeOnlyInto map the updateAfterCreate pre-check is skipped, so a
// spec with no write-only map keeps today's request sequence (POST then PUT).
func TestWriteOnlyInto_UpdateAfterCreate_WithoutMapStillPostsThenPuts(t *testing.T) {
	t.Parallel()
	h := newWOIEngineFixture(t, map[string]any{"updateAfterCreate": true}, nil)
	woiNoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"credentials": h.creds(woiCred{name: "default", fields: []woiField{{key: "region", value: "us-east-1"}}}),
	})))
	var methods []string
	for _, r := range h.writes() {
		methods = append(methods, r.method)
	}
	if len(methods) != 2 || methods[0] != "POST" || methods[1] != "PUT" {
		t.Fatalf("writes = %v, want [POST PUT]", methods)
	}
	if f := woiBodyField(t, h.lastWrite("PUT"), woiCredNames, "default", "region"); f["value"] != "us-east-1" {
		t.Errorf("PUT body changed: %v", f)
	}
}

func woiTwoKeyCreds(h *woiEngine, names ...string) tftypes.Value {
	var cs []woiCred
	for _, n := range names {
		cs = append(cs, woiCred{name: n, fields: []woiField{{key: "accessKeyId", sens: true}, {key: "secretAccessKey", sens: true}}})
	}
	return h.creds(cs...)
}

func woiTwoKeyMap(cred, suffix string) tftypes.Value {
	return woiStrMap(cred+"/accessKeyId", "ak"+suffix, cred+"/secretAccessKey", "sk"+suffix)
}

func TestWriteOnlyInto_Create_SendsEveryEntry(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	woiNoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  woiTwoKeyCreds(h, "default"),
		"credential_values_wo":         woiTwoKeyMap("default", "-1"),
		"credential_values_wo_version": woiNum(1),
	})))
	body := h.lastWrite("POST")
	woiWantSent(t, body, woiCredNames, "default", "accessKeyId", "ak-1")
	woiWantSent(t, body, woiCredNames, "default", "secretAccessKey", "sk-1")
}

// Update-after-create sends every entry in the PUT as well.
func TestWriteOnlyInto_UpdateAfterCreate_SendsEveryEntryInPostAndPut(t *testing.T) {
	t.Parallel()
	h := newWOIEngineFixture(t, map[string]any{"updateAfterCreate": true}, nil)
	woiNoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  woiTwoKeyCreds(h, "default"),
		"credential_values_wo":         woiTwoKeyMap("default", "-1"),
		"credential_values_wo_version": woiNum(1),
	})))
	for _, m := range []string{"POST", "PUT"} {
		body := h.lastWrite(m)
		woiWantSent(t, body, woiCredNames, "default", "accessKeyId", "ak-1")
		woiWantSent(t, body, woiCredNames, "default", "secretAccessKey", "sk-1")
	}
}

// A value unknown at plan (computed is_sensitive unknown in the plan)
// is sent from config at apply.
func TestWriteOnlyInto_Create_UnknownAtPlanSentFromConfig(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	cfg := h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}}}),
		"credential_values_wo":         woiStrMap("default/secret_key", woiSecret),
		"credential_values_wo_version": woiNum(1),
	})
	plan := h.planOf(cfg, nil)
	var pm map[string]tftypes.Value
	_ = plan.As(&pm)
	pm["credentials"] = h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key", sens: woiUnknown}}})
	woiNoErr(t, h.createWithPlan(cfg, tftypes.NewValue(h.typ, pm)))
	woiWantSent(t, h.lastWrite("POST"), woiCredNames, "default", "secret_key", woiSecret)
}

// woiUpdatePUT runs an update from prior (creds, version) to cfg (creds,
// map, version) on admin_provider and returns the PUT body.
func woiUpdatePUT(t *testing.T, h *woiEngine, prior, cfg map[string]tftypes.Value) map[string]any {
	t.Helper()
	woiNoErr(t, h.update(h.prior(prior), h.obj(cfg)))
	return h.lastWrite("PUT")
}

// Migration from value: prior plaintext value, version null -> 1.
func TestWriteOnlyInto_Update_FirstVersionSendsEveryEntry(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	body := woiUpdatePUT(t, h, map[string]tftypes.Value{
		"credentials": h.creds(woiCred{name: "default", fields: []woiField{
			{key: "accessKeyId", value: "old-ak", sens: true}, {key: "secretAccessKey", value: "old-sk", sens: true}}}),
	}, map[string]tftypes.Value{
		"credentials":                  woiTwoKeyCreds(h, "default"),
		"credential_values_wo":         woiTwoKeyMap("default", "-1"),
		"credential_values_wo_version": woiNum(1),
	})
	woiWantSent(t, body, woiCredNames, "default", "accessKeyId", "ak-1")
	woiWantSent(t, body, woiCredNames, "default", "secretAccessKey", "sk-1")
}

func woiVersionChange(t *testing.T, from, to int) {
	t.Helper()
	h := newWOIEngineAdminProvider(t)
	creds := woiTwoKeyCreds(h, "default")
	body := woiUpdatePUT(t, h, map[string]tftypes.Value{
		"credentials": creds, "credential_values_wo_version": woiNum(from),
	}, map[string]tftypes.Value{
		"credentials":                  creds,
		"credential_values_wo":         woiTwoKeyMap("default", "-new"),
		"credential_values_wo_version": woiNum(to),
	})
	woiWantSent(t, body, woiCredNames, "default", "accessKeyId", "ak-new")
	woiWantSent(t, body, woiCredNames, "default", "secretAccessKey", "sk-new")
}

// Any change of the version attribute resends every entry; a lower version
// is still a change.
func TestWriteOnlyInto_Update_VersionChangeSendsEveryEntry(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ from, to int }{{1, 2}, {2, 1}} {
		t.Run(fmt.Sprintf("%d to %d", c.from, c.to), func(t *testing.T) {
			t.Parallel()
			woiVersionChange(t, c.from, c.to)
		})
	}
}

// Unchanged version, every pair already in prior state.
// A description change forces a real PUT.
func TestWriteOnlyInto_Update_UnchangedVersionSendsNothing(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	creds := woiTwoKeyCreds(h, "default")
	body := woiUpdatePUT(t, h, map[string]tftypes.Value{
		"credentials": creds, "credential_values_wo_version": woiNum(1), "description": str("a"),
	}, map[string]tftypes.Value{
		"credentials": creds, "credential_values_wo": woiTwoKeyMap("default", "-1"),
		"credential_values_wo_version": woiNum(1), "description": str("b"),
	})
	woiWantNotSent(t, body, woiCredNames, "default", "accessKeyId")
	woiWantNotSent(t, body, woiCredNames, "default", "secretAccessKey")
}

// A new field key not in prior state is sent; the existing pair is not.
func TestWriteOnlyInto_Update_NewFieldSendsOnlyThatField(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	body := woiUpdatePUT(t, h, map[string]tftypes.Value{
		"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "accessKeyId", sens: true}}}),
		"credential_values_wo_version": woiNum(1),
	}, map[string]tftypes.Value{
		"credentials":                  woiTwoKeyCreds(h, "default"),
		"credential_values_wo":         woiTwoKeyMap("default", "-1"),
		"credential_values_wo_version": woiNum(1),
	})
	woiWantNotSent(t, body, woiCredNames, "default", "accessKeyId")
	woiWantSent(t, body, woiCredNames, "default", "secretAccessKey", "sk-1")
}

// A renamed credential's pairs are sent; an unchanged one's are not.
func TestWriteOnlyInto_Update_RenamedCredentialSendsOnlyItsFields(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	m := map[string]tftypes.Value{}
	_ = woiTwoKeyMap("prod-eu", "-new").As(&m)
	var keep map[string]tftypes.Value
	_ = woiTwoKeyMap("keep", "-keep").As(&keep)
	for k, v := range keep {
		m[k] = v
	}
	body := woiUpdatePUT(t, h, map[string]tftypes.Value{
		"credentials": woiTwoKeyCreds(h, "prod-old", "keep"), "credential_values_wo_version": woiNum(1),
	}, map[string]tftypes.Value{
		"credentials":                  woiTwoKeyCreds(h, "prod-eu", "keep"),
		"credential_values_wo":         tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, m),
		"credential_values_wo_version": woiNum(1),
	})
	woiWantSent(t, body, woiCredNames, "prod-eu", "accessKeyId", "ak-new")
	woiWantSent(t, body, woiCredNames, "prod-eu", "secretAccessKey", "sk-new")
	woiWantNotSent(t, body, woiCredNames, "keep", "accessKeyId")
	woiWantNotSent(t, body, woiCredNames, "keep", "secretAccessKey")
}

// Map and version removed -> nothing injected.
func TestWriteOnlyInto_Update_RemovedMapSendsNothing(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	creds := woiTwoKeyCreds(h, "default")
	body := woiUpdatePUT(t, h, map[string]tftypes.Value{
		"credentials": creds, "credential_values_wo_version": woiNum(1), "description": str("a"),
	}, map[string]tftypes.Value{"credentials": creds, "description": str("b")})
	woiWantNotSent(t, body, woiCredNames, "default", "accessKeyId")
	woiWantNotSent(t, body, woiCredNames, "default", "secretAccessKey")
}

// v0.7.0 state with plaintext value, user still on value.
func TestWriteOnlyInto_Update_LegacyValueBodyUnchanged(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	creds := h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key", value: "legacy-plain", sens: true}}})
	body := woiUpdatePUT(t, h, map[string]tftypes.Value{
		"credentials": creds, "description": str("a"),
	}, map[string]tftypes.Value{"credentials": creds, "description": str("b")})
	f := woiBodyField(t, body, woiCredNames, "default", "secret_key")
	want := map[string]any{"key": "secret_key", "value": "legacy-plain", "isSensitive": true}
	if fmt.Sprint(f) != fmt.Sprint(want) {
		t.Errorf("legacy body element = %v, want exactly %v", f, want)
	}
}

// After import the pair exists in state with value null
// (and is_sensitive as read); it counts as present -> not sent.
func TestWriteOnlyInto_Update_ImportedNullValueCountsAsSent(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	body := woiUpdatePUT(t, h, map[string]tftypes.Value{
		"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}}}),
		"credential_values_wo_version": woiNum(1), "description": str("a"),
	}, map[string]tftypes.Value{
		"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}}}),
		"credential_values_wo":         woiStrMap("default/secret_key", woiSecret),
		"credential_values_wo_version": woiNum(1), "description": str("b"),
	})
	woiWantNotSent(t, body, woiCredNames, "default", "secret_key")
}

// The system map's version is independent of the credential map's.
func TestWriteOnlyInto_Update_MapVersionsAreIndependent(t *testing.T) {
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
			h := newWOIEngineAdminProvider(t)
			creds := h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key", sens: true}}})
			sys := h.sysCred("sys", woiField{key: "token", sens: true})
			body := woiUpdatePUT(t, h, map[string]tftypes.Value{
				"credentials": creds, "credential_values_wo_version": woiNum(1),
				"system_credential": sys, "system_credential_values_wo_version": woiNum(1),
			}, map[string]tftypes.Value{
				"credentials": creds, "credential_values_wo": woiStrMap("default/secret_key", "cred-v"),
				"credential_values_wo_version": woiNum(c.credTo),
				"system_credential":            sys, "system_credential_values_wo": woiStrMap("token", "sys-v"),
				"system_credential_values_wo_version": woiNum(c.sysTo),
			})
			if c.credSent {
				woiWantSent(t, body, woiCredNames, "default", "secret_key", "cred-v")
			} else {
				woiWantNotSent(t, body, woiCredNames, "default", "secret_key")
			}
			if c.sysS {
				woiWantSent(t, body, woiSysCredNames, "", "token", "sys-v")
			} else {
				woiWantNotSent(t, body, woiSysCredNames, "", "token")
			}
		})
	}
}

// Description-only update with the map in use: no value
// at targeted elements, isSensitive true carried from plan/state.
func TestWriteOnlyInto_Update_DescriptionOnlyKeepsIsSensitive(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	creds := h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key", sens: true}}})
	body := woiUpdatePUT(t, h, map[string]tftypes.Value{
		"credentials": creds, "credential_values_wo_version": woiNum(1), "description": str("a"),
	}, map[string]tftypes.Value{
		"credentials": creds, "credential_values_wo": woiStrMap("default/secret_key", woiSecret),
		"credential_values_wo_version": woiNum(1), "description": str("b"),
	})
	woiWantNotSent(t, body, woiCredNames, "default", "secret_key")
	if f := woiBodyField(t, body, woiCredNames, "default", "secret_key"); f["isSensitive"] != true {
		t.Errorf("isSensitive must stay true from plan/state, got %v", f["isSensitive"])
	}
	if body["description"] != "b" {
		t.Errorf("description not sent: %v", body)
	}
}

// A non-selected key whose element was removed from
// config is not resolved at run time (ValidateConfig reports it instead).
func TestWriteOnlyInto_Update_UnsentStaleKeyNoError(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	woiUpdatePUT(t, h, map[string]tftypes.Value{
		"credentials": h.creds(
			woiCred{name: "default", fields: []woiField{{key: "secret_key", sens: true}}},
			woiCred{name: "gone", fields: []woiField{{key: "k", sens: true}}}),
		"credential_values_wo_version": woiNum(1), "description": str("a"),
	}, map[string]tftypes.Value{
		"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key", sens: true}}}),
		"credential_values_wo":         woiStrMap("default/secret_key", woiSecret, "gone/k", "stale"),
		"credential_values_wo_version": woiNum(1), "description": str("b"),
	})
}

// ── read guard (keepShadowedNullInto) ─────────────────────────────────────────

// woiReadPrior is admin_provider state with credentials default/secret_key
// (prior value pv) and system field token (prior sv), with the given versions.
func woiReadPrior(h *woiEngine, pv, sv any, credVer, sysVer any) tftypes.Value {
	set := map[string]tftypes.Value{
		"credentials":       h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key", value: pv, sens: true}}}),
		"system_credential": h.sysCred("sys", woiField{key: "token", value: sv, sens: true}),
	}
	if credVer != nil {
		set["credential_values_wo_version"] = woiNum(credVer.(int))
	}
	if sysVer != nil {
		set["system_credential_values_wo_version"] = woiNum(sysVer.(int))
	}
	return h.prior(set)
}

func woiGetBody(credVal, sysVal any) map[string]any {
	return map[string]any{
		"id": "prov-1", "name": "p-wo",
		"credentials": []any{map[string]any{"name": "default",
			"dataEx": []any{map[string]any{"key": "secret_key", "value": credVal, "isSensitive": true}}}},
		"systemCredential": map[string]any{"name": "sys",
			"dataEx": []any{map[string]any{"key": "token", "value": sysVal, "isSensitive": true}}},
	}
}

func woiReadTargetedNull(t *testing.T, resp string) {
	t.Helper()
	h := newWOIEngineAdminProvider(t)
	st, diags := h.read(woiReadPrior(h, nil, nil, 1, 1), woiGetBody(resp, resp))
	woiNoErr(t, diags)
	if v := woiStateValue(t, st, "default", "secret_key"); !v.IsNull() {
		t.Errorf("targeted credentials pair must stay null on read of %q, got %v", resp, v)
	}
	if v := woiStateValue(t, st, "", "token"); !v.IsNull() {
		t.Errorf("targeted system pair must stay null on read of %q, got %v", resp, v)
	}
}

// Whatever the backend returns for a targeted pair (empty, masked or
// plaintext), the value in state stays null.
func TestWriteOnlyInto_Read_TargetedValueStaysNull(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, resp string }{
		{"empty", ""},
		{"masked", redactedPrefix + "abc"},
		{"plaintext", "AKIAIOSFODNN7EXAMPLE"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			woiReadTargetedNull(t, c.resp)
		})
	}
}

// A pair not targeted (its map's version is null) keeps
// the response, even while the other map is in use.
func TestWriteOnlyInto_Read_UntargetedMapKeepsResponse(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	st, diags := h.read(woiReadPrior(h, nil, nil, 1, nil), woiGetBody("cred-plain", "sys-plain"))
	woiNoErr(t, diags)
	if v := woiStateValue(t, st, "", "token"); !v.Equal(str("sys-plain")) {
		t.Errorf("non-targeted system pair must keep the response value, got %v", v)
	}
}

// No map in use -> response kept everywhere.
func TestWriteOnlyInto_Read_NoMapInUseKeepsResponse(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	st, diags := h.read(woiReadPrior(h, nil, nil, nil, nil), woiGetBody("cred-plain", "sys-plain"))
	woiNoErr(t, diags)
	if v := woiStateValue(t, st, "default", "secret_key"); !v.Equal(str("cred-plain")) {
		t.Errorf("credentials pair with no map in use must keep the response, got %v", v)
	}
	if v := woiStateValue(t, st, "", "token"); !v.Equal(str("sys-plain")) {
		t.Errorf("system pair with no map in use must keep the response, got %v", v)
	}
}

// Response reorders dataEx and adds a server field; pairing is by key.
func TestWriteOnlyInto_Read_ReorderedResponseMatchedByKey(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	prior := h.prior(map[string]tftypes.Value{
		"credentials": h.creds(woiCred{name: "default", fields: []woiField{
			{key: "accessKeyId", sens: true}, {key: "secretAccessKey", sens: true}, {key: "region", value: "us-east-1"}}}),
		"credential_values_wo_version": woiNum(1),
	})
	get := map[string]any{
		"id": "prov-1", "name": "p-wo",
		"credentials": []any{map[string]any{"name": "default", "dataEx": []any{
			map[string]any{"key": "serverAdded", "value": "srv"},
			map[string]any{"key": "region", "value": "us-east-1"},
			map[string]any{"key": "secretAccessKey", "value": "plain-sk", "isSensitive": true},
			map[string]any{"key": "accessKeyId", "value": "plain-ak", "isSensitive": true},
		}}},
	}
	st, diags := h.read(prior, get)
	woiNoErr(t, diags)
	for _, k := range []string{"accessKeyId", "secretAccessKey"} {
		if v := woiStateValue(t, st, "default", k); !v.IsNull() {
			t.Errorf("targeted %s must stay null after a reordered read, got %v", k, v)
		}
	}
	if v := woiStateValue(t, st, "default", "region"); !v.Equal(str("us-east-1")) {
		t.Errorf("non-secret region must keep its value, got %v", v)
	}
}

// Legacy prior value 'secret' -> released behaviour.
func TestWriteOnlyInto_Read_LegacyValueUnchanged(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ resp, want string }{{"", "secret"}, {"secret-rotated", "secret-rotated"}} {
		t.Run(fmt.Sprintf("%q", c.resp), func(t *testing.T) {
			t.Parallel()
			h := newWOIEngineAdminProvider(t)
			st, diags := h.read(woiReadPrior(h, "secret", nil, 1, nil), woiGetBody(c.resp, ""))
			woiNoErr(t, diags)
			if v := woiStateValue(t, st, "default", "secret_key"); !v.Equal(str(c.want)) {
				t.Errorf("legacy value with response %q: got %v, want %q", c.resp, v, c.want)
			}
		})
	}
}

// keepShadowedNullInto on a null/unknown prior (import, create plan without
// the target) leaves next untouched and never panics.
func TestWriteOnlyInto_Read_NullOrUnknownPriorLeavesStateAlone(t *testing.T) {
	t.Parallel()
	h := newWOIEngineAdminProvider(t)
	next := woiReadPrior(h, "x", "y", 1, 1)
	for _, prior := range []tftypes.Value{
		tftypes.NewValue(h.typ, nil),
		tftypes.NewValue(h.typ, tftypes.UnknownValue),
		h.prior(map[string]tftypes.Value{"credential_values_wo_version": woiNum(1)}),
	} {
		if got := h.r.keepShadowedNullInto(prior, next); !got.Equal(next) {
			t.Errorf("prior %v changed next: %v", prior, got)
		}
	}
}

// A writeOnlyInto map attribute has no create path, so
// keepShadowedNull must not treat every path-less attribute (here a URL
// parameter) as shadowed by it and null its refreshed value. The attribute is
// decoded from JSON (writeOnlyInto: "credentials") so the test compiles
// whatever Go type the field has.
func TestWriteOnlyInto_Read_PathlessAttrKeepsRefreshedValue(t *testing.T) {
	var attrs []AttributeSpec
	raw := `[
		{"name": "workspace_id", "type": "string", "optional": true},
		{"name": "secrets_wo", "type": "map(string)", "optional": true, "writeOnly": true,
		 "versionAttribute": "secrets_wo_version", "writeOnlyInto": "credentials"},
		{"name": "secrets_wo_version", "type": "int", "optional": true}
	]`
	if err := json.Unmarshal([]byte(raw), &attrs); err != nil {
		if strings.Contains(err.Error(), "writeOnlyInto") {
			t.Fatalf("string writeOnlyInto is not decodable into AttributeSpec (string form missing): %v", err)
		}
		t.Fatalf("fixture must decode: %v", err)
	}
	r := &dynamicResource{spec: ResourceSpec{Attributes: attrs}}
	typ := tftypes.Object{AttributeTypes: map[string]tftypes.Type{
		"workspace_id": tftypes.String, "secrets_wo": tftypes.Map{ElementType: tftypes.String}, "secrets_wo_version": tftypes.Number,
	}}
	obj := func(ws any) tftypes.Value {
		return tftypes.NewValue(typ, map[string]tftypes.Value{
			"workspace_id":       tftypes.NewValue(tftypes.String, ws),
			"secrets_wo":         tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, nil),
			"secrets_wo_version": tftypes.NewValue(tftypes.Number, 1),
		})
	}
	got := r.keepShadowedNull(obj(nil), obj("ws1"))
	if !attrOf(got, "workspace_id").Equal(tftypes.NewValue(tftypes.String, "ws1")) {
		t.Fatalf("path-less attribute must keep its refreshed value, got %v", attrOf(got, "workspace_id"))
	}
}

// Create through Plan+Apply with credential_values_wo and
// system_credential_values_wo set. New state (and private state) holds both
// maps null and the versions as configured; no request is ever sent with a
// body key or URL segment named after the map or carrying its value outside
// the injection target; read-back keeps the maps null and the next plan with
// the same config converges.
func TestWriteOnlyInto_Apply_NeverStoresOrLeaksMap(t *testing.T) {
	t.Parallel()
	be := &woiEchoBackend{}
	a := newWOIServerWith(t, nil, be.handle)
	mapT := tftypes.Map{ElementType: tftypes.String}
	cfgVal := a.obj(map[string]tftypes.Value{
		"name":                                tftypes.NewValue(tftypes.String, "p1"),
		"credentials":                         a.woiCreds("prod-eu", "secret_key"),
		"credential_values_wo":                woiStrMap("prod-eu/secret_key", woiApplySecret),
		"credential_values_wo_version":        tftypes.NewValue(tftypes.Number, 3),
		"system_credential":                   a.woiSysCred("sys", "token"),
		"system_credential_values_wo":         tftypes.NewValue(mapT, map[string]tftypes.Value{"token": tftypes.NewValue(tftypes.String, woiApplySecret)}),
		"system_credential_values_wo_version": tftypes.NewValue(tftypes.Number, 7),
	})
	cfg := a.dv(cfgVal)
	prior := a.dv(tftypes.NewValue(a.typ(), nil))
	pr, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName: woiFixtureType, PriorState: prior, ProposedNewState: cfg, Config: cfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(pr.Diagnostics); e != "" {
		t.Fatalf("plan: %s", e)
	}
	woiNoSecret(t, "planned state", woiStateJSON(t, a, pr.PlannedState), pr.PlannedPrivate)
	ar, err := a.srv.ApplyResourceChange(a.ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName: woiFixtureType, PriorState: prior, PlannedState: pr.PlannedState, Config: cfg, PlannedPrivate: pr.PlannedPrivate,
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
	// isSensitive forced true (system_credential is declared).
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
			if f == nil || f["value"] != woiApplySecret || f["isSensitive"] != true {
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
		if strings.Contains(uri, woiApplySecret) || strings.Contains(uri, "prod-eu") {
			t.Errorf("write-only map leaked into the URL: %s", uri)
		}
	}

	rr, err := a.srv.ReadResource(a.ctx, &tfprotov6.ReadResourceRequest{TypeName: woiFixtureType, CurrentState: ar.NewState, Private: ar.Private})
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
		TypeName: woiFixtureType, PriorState: rr.NewState, PriorPrivate: rr.Private,
		ProposedNewState: woiProposedNewState(t, a, refreshed, cfgVal), Config: cfg,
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

// Import (ID only) + read leaves both maps and both versions
// null; the follow-up plan with the maps and versions configured is an
// in-place update (no RequiresReplace on any of the four), planned maps null.
func TestWriteOnlyInto_Import_ThenPlanWithMapIsInPlace(t *testing.T) {
	t.Parallel()
	be := &woiEchoBackend{obj: map[string]any{"id": "prov-1", "name": "p1", "credentials": []any{
		map[string]any{"name": "prod-eu", "dataEx": []any{map[string]any{"key": "secret_key", "value": "", "isSensitive": true}}},
	}}}
	a := newWOIServerWith(t, nil, be.handle)
	imp, err := a.srv.ImportResourceState(a.ctx, &tfprotov6.ImportResourceStateRequest{TypeName: woiFixtureType, ID: "prov-1"})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(imp.Diagnostics); e != "" || len(imp.ImportedResources) != 1 {
		t.Fatalf("import: %s (%d resources)", e, len(imp.ImportedResources))
	}
	rr, err := a.srv.ReadResource(a.ctx, &tfprotov6.ReadResourceRequest{
		TypeName: woiFixtureType, CurrentState: imp.ImportedResources[0].State, Private: imp.ImportedResources[0].Private,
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
		"credential_values_wo":         woiStrMap("prod-eu/secret_key", woiApplySecret),
		"credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
	})
	pr, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName: woiFixtureType, PriorState: rr.NewState, PriorPrivate: rr.Private,
		ProposedNewState: woiProposedNewState(t, a, refreshed, cfgVal), Config: a.dv(cfgVal),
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

// Create on the real admin_provider with both maps, both
// versions, non-default credential/system names: no request carries a key
// derived from the four new attributes, no URL segment, the secret only at the
// injection target; state keeps maps null and versions 3/7; refresh keeps the
// versions; same-config plan converges.
func TestWriteOnlyInto_AdminProvider_CreateAndRefreshSendNoNewAttrs(t *testing.T) {
	t.Parallel()
	be := &woiEchoBackend{}
	a := newWOIAdminProviderServer(t, be)
	cfgVal := woiAdminProviderConfig(a, 3, 7)
	null := a.dv(tftypes.NewValue(a.typ(), nil))
	_, ar := woiPlanApply(t, a, null, nil, cfgVal)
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

	rr, err := a.srv.ReadResource(a.ctx, &tfprotov6.ReadResourceRequest{TypeName: woiAdminProviderType, CurrentState: ar.NewState, Private: ar.Private})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(rr.Diagnostics); e != "" {
		t.Fatalf("read: %s", e)
	}
	woiNoSecret(t, "refreshed state", woiStateJSON(t, a, rr.NewState), rr.Private)
	rs := woiPlanned(t, a, rr.NewState)
	for _, n := range woiNewAttrs {
		if !rs[n].Equal(ns[n]) {
			t.Errorf("refresh changed %s: %v -> %v", n, ns[n], rs[n])
		}
	}
	refreshed, _ := rr.NewState.Unmarshal(a.typ())
	pr2, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName: woiAdminProviderType, PriorState: rr.NewState, PriorPrivate: rr.Private,
		ProposedNewState: woiProposedNewState(t, a, refreshed, cfgVal), Config: a.dv(cfgVal),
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

// A version-only change (credential 3->4, then system 7->2,
// lower) on the real resource is an in-place update: no RequiresReplace, a PUT
// reaches the backend (writeOnlyVersionChanged must report it, or the Update
// no-op skip silently drops the rotation), the new version is recorded and the
// other version is untouched. No request carries a new-attribute key.
func TestWriteOnlyInto_AdminProvider_VersionOnlyChangeIsOnePut(t *testing.T) {
	t.Parallel()
	be := &woiEchoBackend{}
	a := newWOIAdminProviderServer(t, be)
	null := a.dv(tftypes.NewValue(a.typ(), nil))
	_, ar := woiPlanApply(t, a, null, nil, woiAdminProviderConfig(a, 3, 7))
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
		pr, ar2 := woiPlanApply(t, a, state, priv, woiAdminProviderConfig(a, step.credV, step.sysV))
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

// The send rule per map through real Plan/Apply on the real
// spec. Create sends both maps. Then:
//
//	(a) description change, map values changed WITHOUT a version bump: the PUT
//	    carries neither new value (the backend keeps the stored secret);
//	(b) credential version bump only: the PUT carries the new credential
//	    secret with isSensitive=true and NO system value (its version is
//	    unchanged);
//	(c) a new credential field (mixed-case key) with its map entry, no bump:
//	    the PUT carries only that new pair's value.
func TestWriteOnlyInto_AdminProvider_SendRulePerMapAcrossLifecycle(t *testing.T) {
	t.Parallel()
	be := &woiEchoBackend{}
	a := newWOIAdminProviderServer(t, be)
	mapT := tftypes.Map{ElementType: tftypes.String}
	cfg := func(desc string, credVer, sysVer int, creds tftypes.Value, credMap map[string]string, sysSecret string) tftypes.Value {
		cm := map[string]tftypes.Value{}
		for k, v := range credMap {
			cm[k] = tftypes.NewValue(tftypes.String, v)
		}
		return a.obj(map[string]tftypes.Value{
			"name":                                tftypes.NewValue(tftypes.String, "p-lifecycle"),
			"type":                                tftypes.NewValue(tftypes.String, "aws"),
			"description":                         tftypes.NewValue(tftypes.String, desc),
			"credentials":                         creds,
			"system_credential":                   a.woiSysCred("sys-cred-x", "token"),
			"credential_values_wo":                tftypes.NewValue(mapT, cm),
			"credential_values_wo_version":        tftypes.NewValue(tftypes.Number, credVer),
			"system_credential_values_wo":         tftypes.NewValue(mapT, map[string]tftypes.Value{"token": tftypes.NewValue(tftypes.String, sysSecret)}),
			"system_credential_values_wo_version": tftypes.NewValue(tftypes.Number, sysVer),
		})
	}
	const (
		c1, s1 = "WO-cred-one", "WO-sys-one"
		c2, s2 = "WO-cred-two", "WO-sys-two"
		c3     = "WO-cred-three"
		c4     = "WO-cred-new-field"
	)
	all := []string{c1, s1, c2, s2, c3, c4}
	creds1 := woiCredsWithKeys(a, []string{"prod-eu", "secret_key"})
	null := a.dv(tftypes.NewValue(a.typ(), nil))

	st, priv := woiPlanApplyNoLeak(t, a, null, nil, cfg("d1", 3, 7, creds1, map[string]string{"prod-eu/secret_key": c1}, s1), all...)
	lg := be.log()
	if len(lg) == 0 || !strings.HasPrefix(lg[0], "POST ") {
		t.Fatalf("create did not POST: %v", lg)
	}
	body := woiRequestBody(t, lg[0])
	if f := woiBodyCredField(body, "prod-eu", "secret_key"); f == nil || f["value"] != c1 || f["isSensitive"] != true {
		t.Errorf("create: credentials[prod-eu].dataEx[secret_key] = %v, want value=%s isSensitive=true", f, c1)
	}
	if f := woiBodyCredField(body, "", "token"); f == nil || f["value"] != s1 || f["isSensitive"] != true {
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
	st, priv = woiPlanApplyNoLeak(t, a, st, priv, cfg("d2", 3, 7, creds1, map[string]string{"prod-eu/secret_key": c2}, s2), all...)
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
	body = woiRequestBody(t, p[0])
	if f := woiBodyCredField(body, "prod-eu", "secret_key"); f == nil {
		t.Errorf("(a) PUT dropped credentials[prod-eu].dataEx[secret_key] (backend would delete the field): %s", p[0])
	} else if v, ok := f["value"]; ok && v != nil && v != "" {
		t.Errorf("(a) PUT carries a value for the targeted field: %v", f)
	}

	// (b) credential version bump only.
	n = len(be.log())
	st, priv = woiPlanApplyNoLeak(t, a, st, priv, cfg("d2", 4, 7, creds1, map[string]string{"prod-eu/secret_key": c3}, s2), all...)
	p = puts(n)
	if len(p) != 1 {
		t.Fatalf("(b) want one PUT, got %d", len(p))
	}
	body = woiRequestBody(t, p[0])
	if f := woiBodyCredField(body, "prod-eu", "secret_key"); f == nil || f["value"] != c3 || f["isSensitive"] != true {
		t.Errorf("(b) bumped credential map: dataEx[secret_key] = %v, want value=%s isSensitive=true", f, c3)
	}
	if strings.Contains(p[0], s2) || strings.Contains(p[0], s1) {
		t.Errorf("(b) system map sent although only the credential version changed: %s", p[0])
	}

	// (c) new mixed-case field with its entry, no bump.
	creds2 := woiCredsWithKeys(a, []string{"prod-eu", "secret_key", "AccessKeyId"})
	n = len(be.log())
	_, _ = woiPlanApplyNoLeak(t, a, st, priv, cfg("d2", 4, 7, creds2, map[string]string{"prod-eu/secret_key": c3, "prod-eu/AccessKeyId": c4}, s2), all...)
	p = puts(n)
	if len(p) != 1 {
		t.Fatalf("(c) want one PUT, got %d", len(p))
	}
	body = woiRequestBody(t, p[0])
	if f := woiBodyCredField(body, "prod-eu", "AccessKeyId"); f == nil || f["value"] != c4 || f["isSensitive"] != true {
		t.Errorf("(c) new field without bump: dataEx[AccessKeyId] = %v, want value=%s isSensitive=true", f, c4)
	}
	if strings.Contains(p[0], c3) {
		t.Errorf("(c) existing pair re-sent although its version is unchanged: %s", p[0])
	}
	woiCheckRequests(t, be.log())
}

// woiPerNameBackend keeps one provider per POSTed name (id = "id-<name>") so
// concurrent creates never see each other's object.
type woiPerNameBackend struct {
	mu    sync.Mutex
	objs  map[string]map[string]any
	posts []map[string]any
}

func (b *woiPerNameBackend) handle(w http.ResponseWriter, r *http.Request) {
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

// Eight concurrent creates on ONE provider instance, each with
// its own credential name and secret. Each POST carries exactly its own
// secret at its own credential (no shared body or key cache between calls),
// and no state stores any secret. Run under -race.
func TestWriteOnlyInto_AdminProvider_ConcurrentCreatesKeepSecretsApart(t *testing.T) {
	t.Parallel()
	mb := &woiPerNameBackend{objs: map[string]map[string]any{}}
	a := newWOIAdminProviderServerWith(t, mb.handle)
	const n = 8
	var wg sync.WaitGroup
	errs := make(chan string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name, cred, secret := fmt.Sprintf("p-%d", i), fmt.Sprintf("cred-%d", i), fmt.Sprintf("WO-CONC-%d-secret", i)
			mapT := tftypes.Map{ElementType: tftypes.String}
			cfgVal := a.obj(map[string]tftypes.Value{
				"name":                                tftypes.NewValue(tftypes.String, name),
				"type":                                tftypes.NewValue(tftypes.String, "aws"),
				"credentials":                         woiCredsWithKeys(a, []string{cred, "secret_key"}),
				"system_credential":                   a.woiSysCred("sys-"+cred, "token"),
				"credential_values_wo":                woiStrMap(cred+"/secret_key", secret),
				"credential_values_wo_version":        tftypes.NewValue(tftypes.Number, 1),
				"system_credential_values_wo":         tftypes.NewValue(mapT, map[string]tftypes.Value{"token": tftypes.NewValue(tftypes.String, secret+"-sys")}),
				"system_credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
			})
			cfg := a.dv(cfgVal)
			null := a.dv(tftypes.NewValue(a.typ(), nil))
			pr, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{TypeName: woiAdminProviderType, PriorState: null, ProposedNewState: cfg, Config: cfg})
			if err != nil || qaAdvErr(pr.Diagnostics) != "" {
				errs <- fmt.Sprintf("%s plan: %v %s", name, err, qaAdvErr(pr.Diagnostics))
				return
			}
			ar, err := a.srv.ApplyResourceChange(a.ctx, &tfprotov6.ApplyResourceChangeRequest{TypeName: woiAdminProviderType, PriorState: null, PlannedState: pr.PlannedState, Config: cfg, PlannedPrivate: pr.PlannedPrivate})
			if err != nil || qaAdvErr(ar.Diagnostics) != "" {
				errs <- fmt.Sprintf("%s apply: %v %s", name, err, qaAdvErr(ar.Diagnostics))
				return
			}
			if v, uerr := ar.NewState.Unmarshal(a.typ()); uerr != nil || strings.Contains(v.String(), "WO-CONC-") {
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
		cred, secret := "cred-"+i, "WO-CONC-"+i+"-secret"
		if f := woiBodyCredField(body, cred, "secret_key"); f == nil || f["value"] != secret {
			t.Errorf("POST %s: credentials[%s].dataEx[secret_key] = %v, want its own secret", name, cred, f)
		}
		if f := woiBodyCredField(body, "", "token"); f == nil || f["value"] != secret+"-sys" {
			t.Errorf("POST %s: systemCredential.dataEx[token] = %v, want its own secret", name, f)
		}
		raw, _ := json.Marshal(body)
		if c := strings.Count(string(raw), "WO-CONC-"); c != 2 {
			t.Errorf("POST %s carries %d secrets, want exactly its own 2: %s", name, c, raw)
		}
	}
}
