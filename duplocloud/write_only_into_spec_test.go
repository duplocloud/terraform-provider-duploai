package duplocloud

// DUPLOAI-3043 layer L1: spec validation for the writeOnlyInto option
// (validateWriteOnly / validateWriteOnlyInto in spec.go).
//
// REVISION 2026-12-07 (user decision): writeOnlyInto is a plain JSON string
// naming the TOP-LEVEL Terraform attribute the map's entries go into. The
// engine knows the one DuploAI credential shape: the target is a list(object)
// matched by its string child `name` (or an object, keyed by field key only),
// with a child list(object) `credential_fields` whose elements are matched by
// string child `key`; the value goes into string child `value`
// (preserveOnEmptyResponse, not required) and bool child `is_sensitive` (not
// stringBool) is set true. Body keys come from those attributes' apiPaths.
//
// Every spec here is built as JSON and decoded with json.Unmarshal into the
// real ResourceSpec (as loadResourceSpecs does), then checked with the real
// (*ResourceSpec).validate(), so the tests compile against both the old
// object-typed field and the new string field and drive only production code.

import (
	"encoding/json"
	"strings"
	"testing"
)

type woiAttr = map[string]any

// woiListInto is the target used by credential_values_wo.
func woiListInto() string { return "credentials" }

// woiObjectInto is the target used by system_credential_values_wo.
func woiObjectInto() string { return "system_credential" }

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
// attrName survives a JSON round trip of the decoded spec as the same plain
// string (a real AttributeSpec string field, not silently dropped).
func woiWantValid(t *testing.T, spec ResourceSpec, attrName, into string) {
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
		got, ok := a["writeOnlyInto"].(string)
		if !ok || got != into {
			t.Fatalf("writeOnlyInto on %q must round-trip as the string %q, got %#v", attrName, into, a["writeOnlyInto"])
		}
		return
	}
	t.Fatalf("attribute %q missing from decoded spec", attrName)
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
	spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "secrets_wo_version", woiListInto()), woiVersionAttr("secrets_wo_version"))
	woiWantValid(t, spec, "secrets_wo", "credentials")
}

// Row 1
func TestWriteOnlyInto_L1_ObjectFormLoads(t *testing.T) {
	t.Run("admin_provider shape", func(t *testing.T) {
		spec := woiSpec(t, nil, woiMapAttr("sys_secrets_wo", "sys_secrets_wo_version", woiObjectInto()), woiVersionAttr("sys_secrets_wo_version"))
		woiWantValid(t, spec, "sys_secrets_wo", "system_credential")
	})
	// The map key is the field key for an object target, so `name` is not needed.
	t.Run("object target without a name child", func(t *testing.T) {
		base := woiTweakTarget("system_credential", func(a woiAttr) woiAttr {
			out := woiWithAttr(a, "attributes", []any{woiDataEx()})
			return out
		})
		spec := woiSpecAttrs(t, base, woiMapAttr("sys_secrets_wo", "v", woiObjectInto()), woiVersionAttr("v"))
		woiWantValid(t, spec, "sys_secrets_wo", "system_credential")
	})
}

// Row 2: a map write-only attribute has no element to write into without
// writeOnlyInto; "" is the same as not set (omitempty string) and hits the
// same error.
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
	t.Run("blank string equals not set", func(t *testing.T) {
		unset := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", nil), woiVersionAttr("v"))
		blank := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", ""), woiVersionAttr("v"))
		woiWantErr(t, blank, `"secrets_wo"`, "writeOnlyInto")
		if e1, e2 := unset.validate(), blank.validate(); e1 == nil || e2 == nil || e1.Error() != e2.Error() {
			t.Fatalf("writeOnlyInto \"\" must hit the not-set error: unset=%v blank=%v", e1, e2)
		}
	})
}

// Row 3 (IncompleteIntoRejected rewritten): whitespace-only is not a name.
func TestWriteOnlyInto_L1_IncompleteIntoRejected(t *testing.T) {
	for _, v := range []string{"  ", "\t", " \n "} {
		t.Run(strings.ReplaceAll(strings.ReplaceAll(v, "\t", `\t`), "\n", `\n`), func(t *testing.T) {
			spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", v), woiVersionAttr("v"))
			woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto")
		})
	}
}

// Row 4
func TestWriteOnlyInto_L1_StringWithIntoRejected(t *testing.T) {
	a := woiWithAttr(woiMapAttr("secret_wo", "v", woiListInto()), "type", "string")
	a["createPath"] = "spec.secret"
	spec := woiSpec(t, nil, a, woiVersionAttr("v"))
	woiWantErr(t, spec, `"secret_wo"`, "writeOnlyInto", "map(string)")
}

// Row 5: only map(string) takes writeOnlyInto.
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

// Row 6: resendOmittedWriteOnly assumes a string current value.
func TestWriteOnlyInto_L1_ResendWhenOmittedOnMapRejected(t *testing.T) {
	a := woiWithAttr(woiMapAttr("secrets_wo", "v", woiListInto()), "resendWhenOmitted", true)
	spec := woiSpec(t, map[string]any{"mergeUpdateIntoCurrent": true}, a, woiVersionAttr("v"))
	woiWantErr(t, spec, `"secrets_wo"`, "resendWhenOmitted")
}

// Row 7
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

// Row 8: writeOnlyInto replaces request paths; mixing them (or an apiPath read-back) is an error.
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

// Row 9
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

// Row 10 (UnknownPathRejected rewritten): the target is found by its exact
// top-level Terraform name; no case folding, no trimming, no nested names,
// no apiPath lookup (systemCredential is system_credential's apiPath).
func TestWriteOnlyInto_L1_UnknownPathRejected(t *testing.T) {
	for _, p := range []string{"nope", "Credentials", "credentials ", " credentials", "credential_fields", "key", "systemCredential", "credentials.credential_fields"} {
		t.Run(p, func(t *testing.T) {
			spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", p), woiVersionAttr("v"))
			woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto", p)
		})
	}
}

// Row 11: the target must be a list(object) or object, not a scalar (or the
// write-only map / its version attribute).
func TestWriteOnlyInto_L1_ScalarTargetRejected(t *testing.T) {
	for _, p := range []string{"name", "secrets_wo", "v"} {
		t.Run(p, func(t *testing.T) {
			spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", p), woiVersionAttr("v"))
			woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto", p)
		})
	}
	t.Run("list(string) target", func(t *testing.T) {
		spec := woiSpec(t, nil, woiAttr{"name": "tags", "type": "list(string)", "optional": true, "apiPath": "tags"},
			woiMapAttr("secrets_wo", "v", "tags"), woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto", "tags")
	})
}

// Row 12: a list(object) target is matched by its string child `name`.
func TestWriteOnlyInto_L1_ListTargetNameChildRejected(t *testing.T) {
	cases := []woiCase{
		{"no name child", "credentials", func(a woiAttr) woiAttr { return woiWithAttr(a, "attributes", []any{woiDataEx()}) }},
		{"name child is int", "credentials", func(a woiAttr) woiAttr { return woiTweakNested(a, []string{"name"}, "type", "int") }},
		{"name child renamed (apiPath name kept)", "credentials", func(a woiAttr) woiAttr {
			return woiTweakNested(a, []string{"name"}, "name", "label")
		}},
	}
	woiRunRejected(t, cases, "name")
}

// Row 13 (FieldsNotNestedListObjectRejected rewritten)
func TestWriteOnlyInto_L1_FieldsNotNestedListObjectRejected(t *testing.T) {
	var cases []woiCase
	for _, tgt := range []string{"credentials", "system_credential"} {
		cases = append(cases,
			woiCase{tgt + " no credential_fields", tgt, func(a woiAttr) woiAttr {
				return woiWithAttr(a, "attributes", []any{woiAttr{"name": "name", "type": "string", "required": true, "apiPath": "name"}})
			}},
			woiCase{tgt + " credential_fields renamed", tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields"}, "name", "fields")
			}},
			woiCase{tgt + " credential_fields list(string)", tgt, func(a woiAttr) woiAttr {
				return woiWithAttr(a, "attributes", []any{
					woiAttr{"name": "name", "type": "string", "required": true, "apiPath": "name"},
					woiAttr{"name": "credential_fields", "type": "list(string)", "optional": true, "apiPath": "dataEx"},
				})
			}},
			woiCase{tgt + " credential_fields object", tgt, func(a woiAttr) woiAttr {
				a = woiTweakNested(a, []string{"credential_fields"}, "matchByKey", nil)
				return woiTweakNested(a, []string{"credential_fields"}, "type", "object")
			}},
		)
	}
	woiRunRejected(t, cases, "credential_fields")
}

// Row 14 (FieldKeyMissingRejected rewritten)
func TestWriteOnlyInto_L1_FieldKeyMissingRejected(t *testing.T) {
	var cases []woiCase
	for _, tgt := range []string{"credentials", "system_credential"} {
		cases = append(cases,
			woiCase{tgt + " key missing", tgt, func(a woiAttr) woiAttr {
				return woiDropNested(woiTweakNested(a, []string{"credential_fields"}, "matchByKey", nil), []string{"credential_fields"}, "key")
			}},
			woiCase{tgt + " key int", tgt, func(a woiAttr) woiAttr {
				a = woiTweakNested(a, []string{"credential_fields"}, "matchByKey", nil)
				return woiTweakNested(a, []string{"credential_fields", "key"}, "type", "int")
			}},
		)
	}
	woiRunRejected(t, cases, "key")
}

// Row 15 (LeafRejected rewritten): the leaf must exist, be a string and be
// preserveOnEmptyResponse (the read side relies on it to keep value null when
// the API redacts to "").
func TestWriteOnlyInto_L1_LeafRejected(t *testing.T) {
	var cases []woiCase
	for _, tgt := range []string{"credentials", "system_credential"} {
		cases = append(cases,
			woiCase{tgt + " value missing", tgt, func(a woiAttr) woiAttr {
				return woiDropNested(a, []string{"credential_fields"}, "value")
			}},
			woiCase{tgt + " value int", tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields", "value"}, "type", "int")
			}},
		)
	}
	woiRunRejected(t, cases, "value")
	for _, tgt := range []string{"credentials", "system_credential"} {
		t.Run(tgt+" value not preserveOnEmptyResponse", func(t *testing.T) {
			base := woiTweakTarget(tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields", "value"}, "preserveOnEmptyResponse", nil)
			})
			spec := woiSpecAttrs(t, base, woiMapAttr("secrets_wo", "secrets_wo_version", tgt), woiVersionAttr("secrets_wo_version"))
			woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto", "preserveOnEmptyResponse")
		})
	}
}

// Row 17 (SensitiveFlagNotBoolRejected rewritten)
func TestWriteOnlyInto_L1_SensitiveFlagNotBoolRejected(t *testing.T) {
	var cases []woiCase
	for _, tgt := range []string{"credentials", "system_credential"} {
		cases = append(cases,
			woiCase{tgt + " is_sensitive missing", tgt, func(a woiAttr) woiAttr {
				return woiDropNested(a, []string{"credential_fields"}, "is_sensitive")
			}},
			woiCase{tgt + " is_sensitive string", tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields", "is_sensitive"}, "type", "string")
			}},
		)
	}
	woiRunRejected(t, cases, "is_sensitive")
}

// Row 19
func TestWriteOnlyInto_L1_DuplicateTargetRejected(t *testing.T) {
	t.Run("same target twice", func(t *testing.T) {
		spec := woiSpec(t, nil,
			woiMapAttr("first_wo", "first_v", woiListInto()), woiVersionAttr("first_v"),
			woiMapAttr("second_wo", "second_v", woiListInto()), woiVersionAttr("second_v"))
		woiWantErr(t, spec, "writeOnlyInto", "credentials")
	})
	t.Run("different targets load", func(t *testing.T) {
		spec := woiSpec(t, nil,
			woiMapAttr("first_wo", "first_v", woiListInto()), woiVersionAttr("first_v"),
			woiMapAttr("second_wo", "second_v", woiObjectInto()), woiVersionAttr("second_v"))
		woiWantValid(t, spec, "first_wo", "credentials")
		woiWantValid(t, spec, "second_wo", "system_credential")
	})
}

// Row 20: the existing versionAttribute and optionality rules still fire for
// the map form. A string control proves each fixture triggers that rule today.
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
			str := woiWithAttr(woiWithAttr(woiMapAttr("secrets_wo", "v", nil), "type", "string"), "createPath", "spec.p")
			ctl := build(str)
			if err := ctl.validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("fixture control: string form must fail with %q, got %v", tc.want, err)
			}
			woiWantErr(t, build(woiMapAttr("secrets_wo", "v", woiListInto())), `"secrets_wo"`, tc.want)
		})
	}
}

// Row 21 (regression guard): nested write-only is still top-level only.
func TestWriteOnlyInto_L1_NestedStillRejected(t *testing.T) {
	t.Run("nested map without writeOnlyInto", func(t *testing.T) {
		obj := woiAttr{"name": "extra", "type": "object", "optional": true, "apiPath": "extra",
			"attributes": []any{woiMapAttr("m_wo", "", nil)}}
		woiWantErr(t, woiSpec(t, nil, obj), `"m_wo"`, "top-level attributes only")
	})
	t.Run("nested map with writeOnlyInto", func(t *testing.T) {
		obj := woiAttr{"name": "extra", "type": "object", "optional": true, "apiPath": "extra",
			"attributes": []any{woiMapAttr("m_wo", "", woiListInto())}}
		woiWantErr(t, woiSpec(t, nil, obj), `"m_wo"`, "top-level attributes only")
	})
}

// Row 22: the old 6-name object form {"path": ...} must not load silently. It
// fails json.Unmarshal (the call loadResourceSpecs makes) or validate().
func TestWriteOnlyInto_L1_OldObjectFormFailsLoad(t *testing.T) {
	old := map[string]any{
		"path": "credentials", "matchBy": "name", "fields": "dataEx",
		"fieldKey": "key", "leaf": "value", "sensitiveFlag": "isSensitive",
	}
	for name, into := range map[string]any{"full old form": old, "path only": map[string]any{"path": "credentials"}, "empty object": map[string]any{}} {
		t.Run(name, func(t *testing.T) {
			raw := woiRawSpec(nil, woiMapAttr("secrets_wo", "v", into), woiVersionAttr("v"))
			var spec ResourceSpec
			if err := json.Unmarshal(raw, &spec); err != nil {
				if !strings.Contains(err.Error(), "writeOnlyInto") {
					t.Fatalf("decode error must name writeOnlyInto, got: %v", err)
				}
				return
			}
			if err := spec.validate(); err == nil {
				t.Fatalf("old object-form writeOnlyInto %v loaded without error (silently accepted)", into)
			}
		})
	}
}

// Row 24 (regression guard): the six shipped string write-only attributes
// still load as string write-only with a request path and no writeOnlyInto.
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
