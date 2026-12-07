package duplocloud

// DUPLOAI-3043 layer L1, attack round 1 (string writeOnlyInto): input boundary
// matrix for the writeOnlyInto spec field itself and for target types the
// reduced rules must still reject. Drives the real json.Unmarshal into
// ResourceSpec (as loadResourceSpecs does) and the real validate().

import (
	"encoding/json"
	"strings"
	"testing"
)

// Wrong JSON types for writeOnlyInto must not load: a non-string fails decode
// with an error naming writeOnlyInto, and JSON null counts as "not set" (the
// map(string) then hits the "requires writeOnlyInto" rule).
func TestWriteOnlyInto_L1_WrongJSONTypeRejected(t *testing.T) {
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

// Unicode whitespace-only is blank; a near-miss (NBSP-padded, zero-width,
// very long) name is not a top-level attribute. None may load.
func TestWriteOnlyInto_L1_UnicodeAndLongNamesRejected(t *testing.T) {
	for name, into := range map[string]string{
		"nbsp only":       " ",
		"nbsp padded":     " credentials",
		"zero width":      "credentials​",
		"very long":       strings.Repeat("c", 4096),
		"dotted to child": "system_credential.credential_fields",
	} {
		t.Run(name, func(t *testing.T) {
			spec := woiSpec(t, nil, woiMapAttr("secrets_wo", "v", into), woiVersionAttr("v"))
			woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto")
		})
	}
}

// set(object) and map(object) targets (and a set(object) credential_fields)
// are not the credential shape the injector walks and must be rejected.
func TestWriteOnlyInto_L1_CollectionKindTargetsRejected(t *testing.T) {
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
