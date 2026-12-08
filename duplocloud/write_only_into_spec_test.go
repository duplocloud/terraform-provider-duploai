package duplocloud

// Spec loading and validation of the writeOnlyInto option: which attribute
// types and target shapes load, and which are rejected with a clear error.

import (
	"encoding/json"
	"strings"
	"testing"
)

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

type woiCase struct {
	name   string
	target string // "credentials" (list target) or "system_credential" (object target)
	tweak  func(a woiAttr) woiAttr
}

// woiRunRejected checks each tweaked target is rejected with an error naming
// the write-only attribute, writeOnlyInto and every extra want.
func woiRunRejected(t *testing.T, cases []woiCase, wants ...string) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			spec := woiSpecAttrs(t, woiTweakTarget(c.target, c.tweak),
				woiMapAttr("secrets_wo", "secrets_wo_version", c.target), woiVersionAttr("secrets_wo_version"))
			woiWantErr(t, spec, append([]string{`"secrets_wo"`, "writeOnlyInto"}, wants...)...)
		})
	}
}

func TestWriteOnlyInto_Spec_CredentialsTargetLoads(t *testing.T) {
	spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "secrets_wo_version", "credentials"), woiVersionAttr("secrets_wo_version"))
	woiWantValid(t, spec, "secrets_wo", "credentials")
}

func TestWriteOnlyInto_Spec_SystemCredentialTargetLoads(t *testing.T) {
	t.Run("admin_provider shape", func(t *testing.T) {
		spec := woiSpec(t, nil, woiMapAttr("sys_secrets_wo", "sys_secrets_wo_version", "system_credential"), woiVersionAttr("sys_secrets_wo_version"))
		woiWantValid(t, spec, "sys_secrets_wo", "system_credential")
	})
	// The map key is the field key for an object target, so `name` is not needed.
	t.Run("object target without a name child", func(t *testing.T) {
		base := woiTweakTarget("system_credential", func(a woiAttr) woiAttr {
			out := woiWithAttr(a, "attributes", []any{woiDataEx()})
			return out
		})
		spec := woiSpecAttrs(t, base, woiMapAttr("sys_secrets_wo", "v", "system_credential"), woiVersionAttr("v"))
		woiWantValid(t, spec, "sys_secrets_wo", "system_credential")
	})
}

// The unmodified fixture,
// rebuilt through the tweak helpers with a no-op change, still loads for both
// targets, so each rejection above fails only for its own tweak.
func TestWriteOnlyInto_Spec_UntweakedFixtureLoads(t *testing.T) {
	for _, tgt := range []string{"credentials", "system_credential"} {
		t.Run(tgt, func(t *testing.T) {
			spec := woiSpecAttrs(t, woiTweakTarget(tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields", "type"}, "description", "unchanged")
			}), woiMapAttr("secrets_wo", "secrets_wo_version", tgt), woiVersionAttr("secrets_wo_version"))
			woiWantValid(t, spec, "secrets_wo", tgt)
		})
	}
}

// A map write-only attribute has no element to write into without
// writeOnlyInto; "" is the same as not set (omitempty string) and hits the
// same error.
func TestWriteOnlyInto_Spec_MapWithoutIntoRejected(t *testing.T) {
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

// Whitespace-only is not a name.
func TestWriteOnlyInto_Spec_WhitespaceIntoRejected(t *testing.T) {
	for _, v := range []string{"  ", "\t", " \n "} {
		t.Run(strings.ReplaceAll(strings.ReplaceAll(v, "\t", `\t`), "\n", `\n`), func(t *testing.T) {
			spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", v), woiVersionAttr("v"))
			woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto")
		})
	}
}

// Wrong JSON types for writeOnlyInto must not load: a non-string fails decode
// with an error naming writeOnlyInto, and JSON null counts as "not set" (the
// map(string) then hits the "requires writeOnlyInto" rule).
func TestWriteOnlyInto_Spec_NonStringIntoRejected(t *testing.T) {
	for name, into := range map[string]any{
		"number": 5, "bool": true, "array": []any{"credentials"}, "array empty": []any{},
	} {
		t.Run(name, func(t *testing.T) {
			raw := woiRawSpec(nil, woiMapAttr("secrets_wo", "v", into), woiVersionAttr("v"))
			var spec ResourceSpec
			err := json.Unmarshal(raw, &spec)
			if err == nil {
				err = spec.validate()
				if err == nil {
					t.Fatalf("writeOnlyInto %#v loaded without error", into)
				}
				return
			}
			if !strings.Contains(err.Error(), "writeOnlyInto") {
				t.Fatalf("decode error must name writeOnlyInto, got: %v", err)
			}
		})
	}
	t.Run("null equals not set", func(t *testing.T) {
		b := strings.Replace(string(woiRawSpec(nil, woiMapAttr("secrets_wo", "v", "PLACEHOLDER"), woiVersionAttr("v"))),
			`"writeOnlyInto":"PLACEHOLDER"`, `"writeOnlyInto":null`, 1)
		if !strings.Contains(b, `"writeOnlyInto":null`) {
			t.Fatalf("fixture rewrite failed: %s", b)
		}
		var spec ResourceSpec
		if err := json.Unmarshal([]byte(b), &spec); err != nil {
			t.Fatalf("fixture must decode: %v", err)
		}
		woiWantErr(t, spec, `"secrets_wo"`, "requires writeOnlyInto")
	})
}

// The old 6-name object form {"path": ...} must not load silently. It
// fails json.Unmarshal (the call loadResourceSpecs makes) or validate().
func TestWriteOnlyInto_Spec_ObjectFormIntoFailsLoad(t *testing.T) {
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

func TestWriteOnlyInto_Spec_StringAttributeWithIntoRejected(t *testing.T) {
	a := woiWithAttr(woiMapAttr("secret_wo", "v", "credentials"), "type", "string")
	a["createPath"] = "spec.secret"
	spec := woiSpec(t, nil, a, woiVersionAttr("v"))
	woiWantErr(t, spec, `"secret_wo"`, "writeOnlyInto", "map(string)")
}

// Only map(string) takes writeOnlyInto.
func TestWriteOnlyInto_Spec_NonMapStringTypesRejected(t *testing.T) {
	for _, typ := range []string{"map(number)", "map(bool)", "list(string)", "set(string)", "object", "int", "bool"} {
		t.Run(typ, func(t *testing.T) {
			a := woiWithAttr(woiMapAttr("secrets_wo", "v", "credentials"), "type", typ)
			if typ == "object" {
				a["attributes"] = []any{woiAttr{"name": "k", "type": "string", "optional": true, "apiPath": "k"}}
			}
			spec := woiSpec(t, nil, a, woiVersionAttr("v"))
			woiWantErr(t, spec, `"secrets_wo"`, "map(string)")
		})
	}
}

func TestWriteOnlyInto_Spec_IntoWithoutWriteOnlyRejected(t *testing.T) {
	t.Run("top-level map, writeOnly false", func(t *testing.T) {
		a := woiWithAttr(woiMapAttr("secrets", "", "credentials"), "writeOnly", nil)
		a = woiWithAttr(a, "versionAttribute", nil)
		spec := woiSpec(t, nil, a)
		woiWantErr(t, spec, `"secrets"`, "writeOnlyInto")
	})
	t.Run("top-level map with apiPath, writeOnly false", func(t *testing.T) {
		a := woiWithAttr(woiMapAttr("secrets", "", "credentials"), "writeOnly", nil)
		a = woiWithAttr(a, "versionAttribute", nil)
		a["apiPath"] = "secrets"
		spec := woiSpec(t, nil, a)
		woiWantErr(t, spec, `"secrets"`, "writeOnlyInto")
	})
	t.Run("nested attribute", func(t *testing.T) {
		obj := woiAttr{"name": "extra", "type": "object", "optional": true, "apiPath": "extra",
			"attributes": []any{woiAttr{"name": "m", "type": "map(string)", "optional": true, "apiPath": "m", "writeOnlyInto": "credentials"}}}
		spec := woiSpec(t, nil, obj)
		woiWantErr(t, spec, `"m"`, "writeOnlyInto")
	})
}

// writeOnlyInto replaces request paths; mixing them (or an apiPath read-back) is an error.
func TestWriteOnlyInto_Spec_IntoWithRequestPathsRejected(t *testing.T) {
	for _, p := range []string{"createPath", "updatePath", "requestPath"} {
		t.Run(p, func(t *testing.T) {
			a := woiWithAttr(woiMapAttr("secrets_wo", "v", "credentials"), p, "spec.secrets")
			spec := woiSpec(t, nil, a, woiVersionAttr("v"))
			woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto", p)
		})
	}
	t.Run("apiPath", func(t *testing.T) {
		a := woiWithAttr(woiMapAttr("secrets_wo", "v", "credentials"), "apiPath", "spec.secrets")
		spec := woiSpec(t, nil, a, woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "apiPath")
	})
}

func TestWriteOnlyInto_Spec_IntoWithUpdateModesRejected(t *testing.T) {
	t.Run("sendOnEveryUpdate", func(t *testing.T) {
		a := woiWithAttr(woiMapAttr("secrets_wo", "v", "credentials"), "sendOnEveryUpdate", true)
		spec := woiSpec(t, nil, a, woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto", "sendOnEveryUpdate")
	})
	t.Run("resendWhenOmitted", func(t *testing.T) {
		a := woiWithAttr(woiMapAttr("secrets_wo", "v", "credentials"), "resendWhenOmitted", true)
		spec := woiSpec(t, map[string]any{"mergeUpdateIntoCurrent": true}, a, woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto", "resendWhenOmitted")
	})
	t.Run("spec mergeUpdateIntoCurrent", func(t *testing.T) {
		spec := woiSpec(t, map[string]any{"mergeUpdateIntoCurrent": true}, woiMapAttr("secrets_wo", "v", "credentials"), woiVersionAttr("v"))
		woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto", "mergeUpdateIntoCurrent")
	})
}

// The target is found by its exact
// top-level Terraform name; no case folding, no trimming, no nested names,
// no apiPath lookup (systemCredential is system_credential's apiPath).
func TestWriteOnlyInto_Spec_UnknownTargetRejected(t *testing.T) {
	for _, p := range []string{"nope", "Credentials", "credentials ", " credentials", "credential_fields", "key", "systemCredential", "credentials.credential_fields"} {
		t.Run(p, func(t *testing.T) {
			spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", p), woiVersionAttr("v"))
			woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto", p)
		})
	}
}

// Unicode whitespace-only is blank; a near-miss (NBSP-padded, zero-width,
// very long) name is not a top-level attribute. None may load.
func TestWriteOnlyInto_Spec_UnicodeAndLongTargetNamesRejected(t *testing.T) {
	for name, into := range map[string]string{
		"nbsp only":       "\u00a0",
		"nbsp padded":     "\u00a0credentials",
		"zero width":      "credentials\u200b",
		"very long":       strings.Repeat("c", 4096),
		"dotted to child": "system_credential.credential_fields",
	} {
		t.Run(name, func(t *testing.T) {
			spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", into), woiVersionAttr("v"))
			woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto")
		})
	}
}

// The target must be a list(object) or object, not a scalar (or the
// write-only map / its version attribute).
func TestWriteOnlyInto_Spec_ScalarTargetRejected(t *testing.T) {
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

// set(object) and map(object) targets (and a set(object) credential_fields)
// are not the credential shape the injector walks and must be rejected.
func TestWriteOnlyInto_Spec_SetAndMapTargetsRejected(t *testing.T) {
	cases := []woiCase{
		{"set(object) target", "credentials", func(a woiAttr) woiAttr { return woiWithAttr(a, "type", "set(object)") }},
		{"map(object) target", "credentials", func(a woiAttr) woiAttr { return woiWithAttr(a, "type", "map(object)") }},
		{"list target set(object) fields", "credentials", func(a woiAttr) woiAttr {
			return woiTweakNested(woiTweakNested(a, []string{"credential_fields"}, "matchByKey", nil), []string{"credential_fields"}, "type", "set(object)")
		}},
		{"object target set(object) fields", "system_credential", func(a woiAttr) woiAttr {
			return woiTweakNested(woiTweakNested(a, []string{"credential_fields"}, "matchByKey", nil), []string{"credential_fields"}, "type", "set(object)")
		}},
		{"object target map(object) fields", "system_credential", func(a woiAttr) woiAttr {
			return woiTweakNested(woiTweakNested(a, []string{"credential_fields"}, "matchByKey", nil), []string{"credential_fields"}, "type", "map(object)")
		}},
	}
	woiRunRejected(t, cases)
}

// A list(object) target is matched by its string child `name`.
func TestWriteOnlyInto_Spec_CredentialsTargetNeedsStringName(t *testing.T) {
	cases := []woiCase{
		{"no name child", "credentials", func(a woiAttr) woiAttr { return woiWithAttr(a, "attributes", []any{woiDataEx()}) }},
		{"name child is int", "credentials", func(a woiAttr) woiAttr { return woiTweakNested(a, []string{"name"}, "type", "int") }},
		{"name child renamed (apiPath name kept)", "credentials", func(a woiAttr) woiAttr {
			return woiTweakNested(a, []string{"name"}, "name", "label")
		}},
	}
	woiRunRejected(t, cases, "name")
}

func TestWriteOnlyInto_Spec_CredentialFieldsMustBeObjectList(t *testing.T) {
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

func TestWriteOnlyInto_Spec_CredentialFieldsNeedStringKey(t *testing.T) {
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

// The leaf must exist, be a string and be
// preserveOnEmptyResponse (the read side relies on it to keep value null when
// the API redacts to "").
func TestWriteOnlyInto_Spec_ValueMustBePreservedString(t *testing.T) {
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

// A required value can never be left
// null in config, so no map entry could ever be used.
func TestWriteOnlyInto_Spec_RequiredValueRejected(t *testing.T) {
	var cases []woiCase
	for _, tgt := range []string{"credentials", "system_credential"} {
		cases = append(cases, woiCase{tgt + " value required", tgt, func(a woiAttr) woiAttr {
			a = woiTweakNested(a, []string{"credential_fields", "value"}, "optional", nil)
			return woiTweakNested(a, []string{"credential_fields", "value"}, "required", true)
		}})
	}
	woiRunRejected(t, cases, "value")
}

func TestWriteOnlyInto_Spec_IsSensitiveMustBeBool(t *testing.T) {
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

// A stringBool flag is
// sent as the string "true"/"false"; the injector writes a JSON bool.
func TestWriteOnlyInto_Spec_StringBoolIsSensitiveRejected(t *testing.T) {
	var cases []woiCase
	for _, tgt := range []string{"credentials", "system_credential"} {
		cases = append(cases, woiCase{tgt + " is_sensitive stringBool", tgt, func(a woiAttr) woiAttr {
			return woiTweakNested(a, []string{"credential_fields", "is_sensitive"}, "stringBool", true)
		}})
	}
	woiRunRejected(t, cases, "is_sensitive")
}

func TestWriteOnlyInto_Spec_SameTargetTwiceRejected(t *testing.T) {
	t.Run("same target twice", func(t *testing.T) {
		spec := woiSpec(t, nil,
			woiMapAttr("first_wo", "first_v", "credentials"), woiVersionAttr("first_v"),
			woiMapAttr("second_wo", "second_v", "credentials"), woiVersionAttr("second_v"))
		woiWantErr(t, spec, "writeOnlyInto", "credentials")
	})
	t.Run("different targets load", func(t *testing.T) {
		spec := woiSpec(t, nil,
			woiMapAttr("first_wo", "first_v", "credentials"), woiVersionAttr("first_v"),
			woiMapAttr("second_wo", "second_v", "system_credential"), woiVersionAttr("second_v"))
		woiWantValid(t, spec, "first_wo", "credentials")
		woiWantValid(t, spec, "second_wo", "system_credential")
	})
}

// The existing versionAttribute and optionality rules still fire for
// the map form. A string control proves each fixture triggers that rule today.
func TestWriteOnlyInto_Spec_VersionRulesApplyToMaps(t *testing.T) {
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
			woiWantErr(t, build(woiMapAttr("secrets_wo", "v", "credentials")), `"secrets_wo"`, tc.want)
		})
	}
}

// Nested write-only is still top-level only.
func TestWriteOnlyInto_Spec_NestedWriteOnlyMapRejected(t *testing.T) {
	t.Run("nested map without writeOnlyInto", func(t *testing.T) {
		obj := woiAttr{"name": "extra", "type": "object", "optional": true, "apiPath": "extra",
			"attributes": []any{woiMapAttr("m_wo", "", nil)}}
		woiWantErr(t, woiSpec(t, nil, obj), `"m_wo"`, "top-level attributes only")
	})
	t.Run("nested map with writeOnlyInto", func(t *testing.T) {
		obj := woiAttr{"name": "extra", "type": "object", "optional": true, "apiPath": "extra",
			"attributes": []any{woiMapAttr("m_wo", "", "credentials")}}
		woiWantErr(t, woiSpec(t, nil, obj), `"m_wo"`, "top-level attributes only")
	})
}

// The six shipped string write-only attributes
// still load as string write-only with a request path and no writeOnlyInto.
func TestWriteOnlyInto_Spec_ShippedStringWriteOnlyAttrsUnchanged(t *testing.T) {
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
