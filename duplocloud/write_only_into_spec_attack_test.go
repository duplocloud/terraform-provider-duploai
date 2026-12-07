package duplocloud

// DUPLOAI-3043 layer L1: helpers that rebuild the admin_provider-shaped
// fixture with one tweak to the target structure, plus the rows that reject a
// target the string writeOnlyInto cannot use (required leaf, stringBool flag)
// and the fixture control.
//
// REVISION 2026-12-07: the attack tests for the 6-name object form
// (TargetNotSentUnderPath, NestedNotSentUnderApiPath, DottedApiPath,
// ComputedOnlyMatchNames, IndexedApiPath, TargetKeyOverwritten, MatchByForm)
// are deleted: with the standard credential shape the body keys come from the
// attributes' own apiPaths, and a target slot the built body does not carry
// is a run-time error before any HTTP call (L3/L4), never a silent drop.

import "testing"

// woiTweakTarget returns the base attrs with the named top-level target tweaked.
func woiTweakTarget(target string, tweak func(a woiAttr) woiAttr) []any {
	out := []any{}
	for _, raw := range woiBaseAttrs() {
		a := raw.(woiAttr)
		if a["name"] == target {
			a = tweak(a)
		}
		out = append(out, a)
	}
	return out
}

// woiTweakNested sets k=v on the nested attribute reached by the names path.
func woiTweakNested(a woiAttr, names []string, k string, v any) woiAttr {
	out := woiWithAttr(a, "name", a["name"])
	children := a["attributes"].([]any)
	newChildren := make([]any, 0, len(children))
	for _, c := range children {
		ca := c.(woiAttr)
		if ca["name"] == names[0] {
			if len(names) == 1 {
				ca = woiWithAttr(ca, k, v)
			} else {
				ca = woiTweakNested(ca, names[1:], k, v)
			}
		}
		newChildren = append(newChildren, ca)
	}
	out["attributes"] = newChildren
	return out
}

// woiDropNested removes the child named drop from the nested attribute at names.
func woiDropNested(a woiAttr, names []string, drop string) woiAttr {
	out := woiWithAttr(a, "name", a["name"])
	children := a["attributes"].([]any)
	newChildren := make([]any, 0, len(children))
	for _, c := range children {
		ca := c.(woiAttr)
		if len(names) == 0 {
			if ca["name"] == drop {
				continue
			}
		} else if ca["name"] == names[0] {
			ca = woiDropNested(ca, names[1:], drop)
		}
		newChildren = append(newChildren, ca)
	}
	out["attributes"] = newChildren
	return out
}

// woiSpecAttrs is woiSpec with a caller-built base attribute list.
func woiSpecAttrs(t *testing.T, base []any, extra ...woiAttr) ResourceSpec {
	t.Helper()
	attrs := append([]any{}, base...)
	for _, a := range extra {
		attrs = append(attrs, a)
	}
	return woiSpec(t, map[string]any{"attributes": attrs})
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

// Row 16 (RequiredLeafRejected rewritten): a required value can never be left
// null in config, so no map entry could ever be used.
func TestWriteOnlyInto_L1_RequiredLeafRejected(t *testing.T) {
	var cases []woiCase
	for _, tgt := range []string{"credentials", "system_credential"} {
		cases = append(cases, woiCase{tgt + " value required", tgt, func(a woiAttr) woiAttr {
			a = woiTweakNested(a, []string{"credential_fields", "value"}, "optional", nil)
			return woiTweakNested(a, []string{"credential_fields", "value"}, "required", true)
		}})
	}
	woiRunRejected(t, cases, "value")
}

// Row 18 (StringBoolSensitiveFlagRejected rewritten): a stringBool flag is
// sent as the string "true"/"false"; the injector writes a JSON bool.
func TestWriteOnlyInto_L1_StringBoolSensitiveFlagRejected(t *testing.T) {
	var cases []woiCase
	for _, tgt := range []string{"credentials", "system_credential"} {
		cases = append(cases, woiCase{tgt + " is_sensitive stringBool", tgt, func(a woiAttr) woiAttr {
			return woiTweakNested(a, []string{"credential_fields", "is_sensitive"}, "stringBool", true)
		}})
	}
	woiRunRejected(t, cases, "is_sensitive")
}

// Row 23 (AttackFixtureControlLoads rewritten): the unmodified fixture,
// rebuilt through the tweak helpers with a no-op change, still loads for both
// targets, so each rejection above fails only for its own tweak.
func TestWriteOnlyInto_L1_AttackFixtureControlLoads(t *testing.T) {
	for _, tgt := range []string{"credentials", "system_credential"} {
		t.Run(tgt, func(t *testing.T) {
			spec := woiSpecAttrs(t, woiTweakTarget(tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields", "type"}, "description", "unchanged")
			}), woiMapAttr("secrets_wo", "secrets_wo_version", tgt), woiVersionAttr("secrets_wo_version"))
			woiWantValid(t, spec, "secrets_wo", tgt)
		})
	}
}
