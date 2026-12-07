package duplocloud

// DUPLOAI-3043 layer L1: spec validation for the writeOnlyInto option
// (validateWriteOnly + WriteOnlyIntoSpec in spec.go).
//
// Every spec here is built as JSON and decoded with json.Unmarshal into the
// real ResourceSpec, then checked with the real (*ResourceSpec).validate(), so
// the tests compile before AttributeSpec.WriteOnlyInto exists and drive only
// production code. The fixture mirrors admin_provider: credentials is a
// list(object) keyed by name with a dataEx list(object) matched by key, and
// systemCredential is a single object with the same dataEx list.

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

type woiAttr = map[string]any

// woiListInto is the list form used by credential_values_wo.
func woiListInto() map[string]any {
	return map[string]any{
		"path": "credentials", "matchBy": "name", "fields": "dataEx",
		"fieldKey": "key", "leaf": "value", "sensitiveFlag": "isSensitive",
	}
}

// woiObjectInto is the object form used by system_credential_values_wo.
func woiObjectInto() map[string]any {
	return map[string]any{
		"path": "systemCredential", "fields": "dataEx",
		"fieldKey": "key", "leaf": "value", "sensitiveFlag": "isSensitive",
	}
}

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

// woiMapAttr is a valid map(string) write-only attribute (once the feature exists).
func woiMapAttr(name, version string, into map[string]any) woiAttr {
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

// woiSpec decodes {base attrs + extra attrs} (plus top-level spec fields) into
// a ResourceSpec exactly as loadResourceSpecs does.
func woiSpec(t *testing.T, specExtra map[string]any, extra ...woiAttr) ResourceSpec {
	t.Helper()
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
		t.Fatal(err)
	}
	var spec ResourceSpec
	if err := json.Unmarshal(b, &spec); err != nil {
		t.Fatalf("fixture must decode: %v", err)
	}
	return spec
}

// woiWantErr asserts validate() rejects the spec with an error containing every want.
func woiWantErr(t *testing.T, spec ResourceSpec, wants ...string) {
	t.Helper()
	err := spec.validate()
	if err == nil {
		t.Fatalf("expected spec to be rejected with an error containing %q, got nil", wants)
	}
	for _, w := range wants {
		if !strings.Contains(err.Error(), w) {
			t.Fatalf("expected error containing %q (all of %q), got: %v", w, wants, err)
		}
	}
}

// woiWantValid asserts validate() accepts the spec and that writeOnlyInto on
// attrName survives a JSON round trip of the decoded spec (so the option is a
// real AttributeSpec field, not silently dropped by the decoder).
func woiWantValid(t *testing.T, spec ResourceSpec, attrName string, into map[string]any) {
	t.Helper()
	if err := spec.validate(); err != nil {
		t.Fatalf("expected spec to load, got: %v", err)
	}
	b, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	var back struct {
		Attributes []map[string]any `json:"attributes"`
	}
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	for _, a := range back.Attributes {
		if a["name"] != attrName {
			continue
		}
		got, _ := a["writeOnlyInto"].(map[string]any)
		norm := map[string]any{}
		for k, v := range got {
			if s, ok := v.(string); ok && s == "" {
				continue
			}
			norm[k] = v
		}
		if !reflect.DeepEqual(norm, into) {
			t.Fatalf("writeOnlyInto on %q was not decoded into the spec: got %v, want %v", attrName, got, into)
		}
		return
	}
	t.Fatalf("attribute %q missing from decoded spec", attrName)
}

func woiWith(into map[string]any, k string, v any) map[string]any {
	out := map[string]any{}
	for kk, vv := range into {
		out[kk] = vv
	}
	if v == nil {
		delete(out, k)
	} else {
		out[k] = v
	}
	return out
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

// Row 0
func TestWriteOnlyInto_L1_ListFormLoads(t *testing.T) {
	into := woiListInto()
	spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "secrets_wo_version", into), woiVersionAttr("secrets_wo_version"))
	woiWantValid(t, spec, "secrets_wo", into)
}

// Row 1
func TestWriteOnlyInto_L1_ObjectFormLoads(t *testing.T) {
	into := woiObjectInto()
	spec := woiSpec(t, nil, woiMapAttr("sys_secrets_wo", "sys_secrets_wo_version", into), woiVersionAttr("sys_secrets_wo_version"))
	woiWantValid(t, spec, "sys_secrets_wo", into)
}

// Row 2: a path-based map write-only attribute has no element to write into;
// the error must tell the author map(string) needs writeOnlyInto.
func TestWriteOnlyInto_L1_MapWithoutIntoRejected(t *testing.T) {
	t.Run("no paths", func(t *testing.T) {
		spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", nil), woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto")
	})
	t.Run("createPath instead of writeOnlyInto", func(t *testing.T) {
		a := woiWithAttr(woiMapAttr("secrets_wo", "v", nil), "createPath", "spec.secrets")
		spec := woiSpec(t, nil, a, woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto")
	})
}

// Row 3
func TestWriteOnlyInto_L1_StringWithIntoRejected(t *testing.T) {
	a := woiWithAttr(woiMapAttr("secret_wo", "v", woiListInto()), "type", "string")
	spec := woiSpec(t, nil, a, woiVersionAttr("v"))
	woiWantErr(t, spec, `"secret_wo"`, "writeOnlyInto", "map(string)")
}

// Row 4: only map(string) is widened; other collection/object types keep a
// type error, now naming map(string) as the only non-string option.
func TestWriteOnlyInto_L1_OtherTypesRejected(t *testing.T) {
	for _, typ := range []string{"map(number)", "map(bool)", "list(string)", "set(string)", "object", "int", "bool"} {
		t.Run(typ, func(t *testing.T) {
			a := woiWithAttr(woiMapAttr("secrets_wo", "v", woiListInto()), "type", typ)
			if typ == "object" {
				a["attributes"] = []any{woiAttr{"name": "k", "type": "string", "optional": true, "apiPath": "k"}}
			}
			spec := woiSpec(t, nil, a, woiVersionAttr("v"))
			woiWantErr(t, spec, `"secrets_wo"`, "map(string)")
		})
	}
}

// Row 5: resendOmittedWriteOnly assumes a string current value.
func TestWriteOnlyInto_L1_ResendWhenOmittedOnMapRejected(t *testing.T) {
	a := woiWithAttr(woiMapAttr("secrets_wo", "v", woiListInto()), "resendWhenOmitted", true)
	spec := woiSpec(t, map[string]any{"mergeUpdateIntoCurrent": true}, a, woiVersionAttr("v"))
	woiWantErr(t, spec, `"secrets_wo"`, "resendWhenOmitted")
}

// Row 6
func TestWriteOnlyInto_L1_IntoOnNonWriteOnlyRejected(t *testing.T) {
	t.Run("top-level map, writeOnly false", func(t *testing.T) {
		a := woiWithAttr(woiMapAttr("secrets", "", woiListInto()), "writeOnly", nil)
		a = woiWithAttr(a, "versionAttribute", nil)
		spec := woiSpec(t, nil, a)
		woiWantErr(t, spec, `"secrets"`, "writeOnlyInto")
	})
	t.Run("top-level map with apiPath, writeOnly false", func(t *testing.T) {
		a := woiWithAttr(woiMapAttr("secrets", "", woiListInto()), "writeOnly", nil)
		a = woiWithAttr(a, "versionAttribute", nil)
		a["apiPath"] = "secrets"
		spec := woiSpec(t, nil, a)
		woiWantErr(t, spec, `"secrets"`, "writeOnlyInto")
	})
	t.Run("nested attribute", func(t *testing.T) {
		obj := woiAttr{"name": "extra", "type": "object", "optional": true, "apiPath": "extra",
			"attributes": []any{woiAttr{"name": "m", "type": "map(string)", "optional": true, "apiPath": "m", "writeOnlyInto": woiListInto()}}}
		spec := woiSpec(t, nil, obj)
		woiWantErr(t, spec, `"m"`, "writeOnlyInto")
	})
}

// Row 7: an incomplete writeOnlyInto names the missing field.
func TestWriteOnlyInto_L1_IncompleteIntoRejected(t *testing.T) {
	cases := []struct {
		name string
		into map[string]any
		want string
	}{
		{"empty object", map[string]any{}, "path"},
		{"missing path", woiWith(woiListInto(), "path", nil), "path"},
		{"blank path", woiWith(woiListInto(), "path", ""), "path"},
		{"whitespace path", woiWith(woiListInto(), "path", "   "), "path"},
		{"missing fields", woiWith(woiListInto(), "fields", nil), "fields"},
		{"missing fieldKey", woiWith(woiListInto(), "fieldKey", nil), "fieldKey"},
		{"missing leaf", woiWith(woiListInto(), "leaf", nil), "leaf"},
		{"missing sensitiveFlag", woiWith(woiListInto(), "sensitiveFlag", nil), "sensitiveFlag"},
		{"blank leaf", woiWith(woiListInto(), "leaf", ""), "leaf"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", tc.into), woiVersionAttr("v"))
			woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto", tc.want)
		})
	}
}

// Row 8: path must equal some top-level attribute's apiPath (exact, no case folding).
func TestWriteOnlyInto_L1_UnknownPathRejected(t *testing.T) {
	for _, p := range []string{"nope", "Credentials", "credentials ", "spec.credentials"} {
		t.Run(p, func(t *testing.T) {
			spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", woiWith(woiListInto(), "path", p)), woiVersionAttr("v"))
			woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto", p)
		})
	}
	t.Run("path is a scalar attribute", func(t *testing.T) {
		spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", woiWith(woiListInto(), "path", "name")), woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto")
	})
}

// Row 9
func TestWriteOnlyInto_L1_FieldsNotNestedListObjectRejected(t *testing.T) {
	for _, f := range []string{"nope", "name", "DataEx"} {
		t.Run(f, func(t *testing.T) {
			spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", woiWith(woiListInto(), "fields", f)), woiVersionAttr("v"))
			woiWantErr(t, spec, `"secrets_wo"`, "fields")
		})
	}
	t.Run("fields is a list(string)", func(t *testing.T) {
		creds := woiAttr{"name": "credentials", "type": "list(object)", "optional": true, "computed": true, "apiPath": "creds2",
			"attributes": []any{
				woiAttr{"name": "name", "type": "string", "required": true, "apiPath": "name"},
				woiAttr{"name": "tags", "type": "list(string)", "optional": true, "apiPath": "dataEx"},
			}}
		creds["name"] = "creds2"
		into := woiWith(woiListInto(), "path", "creds2")
		spec := woiSpec(t, nil, creds, woiMapAttr("secrets_wo", "v", into), woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "fields")
	})
}

// Row 10
func TestWriteOnlyInto_L1_FieldKeyMissingRejected(t *testing.T) {
	for _, k := range []string{"nope", "Key", "name"} {
		t.Run(k, func(t *testing.T) {
			spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", woiWith(woiListInto(), "fieldKey", k)), woiVersionAttr("v"))
			woiWantErr(t, spec, `"secrets_wo"`, "fieldKey")
		})
	}
}

// Row 11: the leaf must exist and be preserveOnEmptyResponse (the read side
// relies on it to keep value null when the API redacts to "").
func TestWriteOnlyInto_L1_LeafRejected(t *testing.T) {
	t.Run("leaf missing", func(t *testing.T) {
		spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", woiWith(woiListInto(), "leaf", "nope")), woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "leaf")
	})
	t.Run("leaf not preserveOnEmptyResponse", func(t *testing.T) {
		spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", woiWith(woiListInto(), "leaf", "type")), woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "preserveOnEmptyResponse")
	})
}

// Row 12
func TestWriteOnlyInto_L1_SensitiveFlagNotBoolRejected(t *testing.T) {
	for _, f := range []string{"type", "nope", "value"} {
		t.Run(f, func(t *testing.T) {
			spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", woiWith(woiListInto(), "sensitiveFlag", f)), woiVersionAttr("v"))
			woiWantErr(t, spec, `"secrets_wo"`, "sensitiveFlag")
		})
	}
}

// Row 13
func TestWriteOnlyInto_L1_MatchByFormRejected(t *testing.T) {
	t.Run("list form missing matchBy", func(t *testing.T) {
		spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", woiWith(woiListInto(), "matchBy", nil)), woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "matchBy")
	})
	t.Run("list form blank matchBy", func(t *testing.T) {
		spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", woiWith(woiListInto(), "matchBy", "")), woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "matchBy")
	})
	t.Run("list form matchBy is no nested apiPath", func(t *testing.T) {
		spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", woiWith(woiListInto(), "matchBy", "nope")), woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "matchBy")
	})
	t.Run("object form with matchBy", func(t *testing.T) {
		spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", woiWith(woiObjectInto(), "matchBy", "name")), woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "matchBy")
	})
}

// Row 14
func TestWriteOnlyInto_L1_DuplicateTargetRejected(t *testing.T) {
	spec := woiSpec(t, nil,
		woiMapAttr("first_wo", "first_v", woiListInto()), woiVersionAttr("first_v"),
		woiMapAttr("second_wo", "second_v", woiListInto()), woiVersionAttr("second_v"))
	woiWantErr(t, spec, "writeOnlyInto", "credentials")
}

// Row 15: writeOnlyInto replaces request paths; mixing them (or an apiPath read-back) is an error.
func TestWriteOnlyInto_L1_IntoWithRequestPathsRejected(t *testing.T) {
	for _, p := range []string{"createPath", "updatePath", "requestPath"} {
		t.Run(p, func(t *testing.T) {
			a := woiWithAttr(woiMapAttr("secrets_wo", "v", woiListInto()), p, "spec.secrets")
			spec := woiSpec(t, nil, a, woiVersionAttr("v"))
			woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto", p)
		})
	}
	t.Run("apiPath", func(t *testing.T) {
		a := woiWithAttr(woiMapAttr("secrets_wo", "v", woiListInto()), "apiPath", "spec.secrets")
		spec := woiSpec(t, nil, a, woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "apiPath")
	})
}

// Row 16
func TestWriteOnlyInto_L1_IntoWithUpdateModesRejected(t *testing.T) {
	t.Run("sendOnEveryUpdate", func(t *testing.T) {
		a := woiWithAttr(woiMapAttr("secrets_wo", "v", woiListInto()), "sendOnEveryUpdate", true)
		spec := woiSpec(t, nil, a, woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto", "sendOnEveryUpdate")
	})
	t.Run("resendWhenOmitted", func(t *testing.T) {
		a := woiWithAttr(woiMapAttr("secrets_wo", "v", woiListInto()), "resendWhenOmitted", true)
		spec := woiSpec(t, map[string]any{"mergeUpdateIntoCurrent": true}, a, woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto", "resendWhenOmitted")
	})
	t.Run("spec mergeUpdateIntoCurrent", func(t *testing.T) {
		spec := woiSpec(t, map[string]any{"mergeUpdateIntoCurrent": true}, woiMapAttr("secrets_wo", "v", woiListInto()), woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto", "mergeUpdateIntoCurrent")
	})
}

// Row 17: the existing versionAttribute and optionality rules still fire for
// the map form. A string control proves each fixture triggers that rule today,
// so the map case fails only because map(string) is not accepted yet.
func TestWriteOnlyInto_L1_VersionRulesStillFire(t *testing.T) {
	cases := []struct {
		name    string
		attr    func(woiAttr) woiAttr
		version woiAttr
		want    string
	}{
		{"no versionAttribute", func(a woiAttr) woiAttr { return woiWithAttr(a, "versionAttribute", nil) }, nil, "requires versionAttribute"},
		{"version not an attribute", func(a woiAttr) woiAttr { return woiWithAttr(a, "versionAttribute", "nope") }, nil, "is not an attribute"},
		{"version computed", nil, woiWithAttr(woiVersionAttr("v"), "computed", true), "optional int"},
		{"version defaulted", nil, woiWithAttr(woiWithAttr(woiVersionAttr("v"), "default", 1), "computed", true), "optional int"},
		{"version forceNew", nil, woiWithAttr(woiVersionAttr("v"), "forceNew", true), "optional int"},
		{"version string", nil, woiWithAttr(woiVersionAttr("v"), "type", "string"), "optional int"},
		{"version apiPath", nil, woiWithAttr(woiVersionAttr("v"), "apiPath", "spec.v"), "must have no paths"},
		{"version requestPath", nil, woiWithAttr(woiVersionAttr("v"), "requestPath", "spec.v"), "must have no paths"},
		{"map computed", func(a woiAttr) woiAttr { return woiWithAttr(a, "computed", true) }, nil, "must be optional"},
		{"map required", func(a woiAttr) woiAttr {
			return woiWithAttr(woiWithAttr(a, "optional", nil), "required", true)
		}, nil, "must be optional"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			build := func(base woiAttr) ResourceSpec {
				a := base
				if tc.attr != nil {
					a = tc.attr(a)
				}
				v := tc.version
				if v == nil {
					v = woiVersionAttr("v")
				}
				return woiSpec(t, nil, a, v)
			}
			// Control: the string form with a createPath hits this rule on the base engine.
			str := woiWithAttr(woiWithAttr(woiMapAttr("secrets_wo", "v", nil), "type", "string"), "createPath", "spec.p")
			ctl := build(str)
			if err := ctl.validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("fixture control: string form must fail with %q, got %v", tc.want, err)
			}
			woiWantErr(t, build(woiMapAttr("secrets_wo", "v", woiListInto())), `"secrets_wo"`, tc.want)
		})
	}
}

// Row 18 (regression guard; passes on the base engine by design).
func TestWriteOnlyInto_L1_NestedStillRejected(t *testing.T) {
	obj := woiAttr{"name": "extra", "type": "object", "optional": true, "apiPath": "extra",
		"attributes": []any{woiMapAttr("m_wo", "", woiListInto())}}
	spec := woiSpec(t, nil, obj)
	woiWantErr(t, spec, `"m_wo"`, "top-level attributes only")
}

// Row 19 (regression guard; passes on the base engine by design): the six
// shipped string write-only attributes still load as string write-only with a
// request path and no writeOnlyInto.
func TestWriteOnlyInto_L1_ShippedStringSpecsUnchanged(t *testing.T) {
	want := map[string]string{
		"rds_instance": "master_user_password_wo", "rds_cluster": "master_user_password_wo",
		"elasticache": "auth_token_wo", "aws_secret": "secret_string_wo",
		"azure_postgres_flexible_server": "administrator_password_wo", "azure_key_vault_secret": "value_wo",
	}
	specs, err := loadResourceSpecs()
	if err != nil {
		t.Fatalf("shipped specs must load: %v", err)
	}
	found := 0
	for _, s := range specs {
		name, ok := want[s.Name]
		if !ok {
			continue
		}
		a := findAttr(s.Attributes, name)
		if a == nil {
			t.Errorf("%s: %s missing", s.Name, name)
			continue
		}
		found++
		if a.Type != "string" || !a.WriteOnly || a.effectiveCreatePath() == "" || a.VersionAttribute == "" {
			t.Errorf("%s.%s: must stay a string write-only attribute with a create path and version", s.Name, name)
		}
		b, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "writeOnlyInto") {
			t.Errorf("%s.%s: unexpected writeOnlyInto: %s", s.Name, name, b)
		}
	}
	if found != len(want) {
		t.Errorf("found %d of %d shipped write-only attributes", found, len(want))
	}
}
