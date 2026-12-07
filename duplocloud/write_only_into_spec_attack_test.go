package duplocloud

// DUPLOAI-3043 layer L1, attack round 1: writeOnlyInto must only accept a
// target structure whose names are what the engine actually puts in the
// request body. validateWriteOnlyInto resolves path/matchBy/fields/fieldKey by
// apiPath, but bodyFromRaw keys the top-level target by its effective
// create/update path (createPath > requestPath > apiPath; "" when createOnly
// on update) and skips noSend or non-settable attributes, and objectToRequest
// keys nested attributes by requestPath (> apiPath) and drops noSend ones. A
// spec that passes validation but whose body never carries the resolved keys
// would make every injection miss: the secret silently never reaches the API.
// These specs must be rejected at load.
//
// Also: a leaf that is required can never be left null in config, so the
// write-only map that targets it is unusable; reject it at load.

import "testing"

// woiWithNested returns base attrs where the named top-level target's nested
// attribute (path of names, e.g. ["credential_fields","key"]) gets k=v.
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

// woiSpecAttrs is woiSpec with a caller-built base attribute list.
func woiSpecAttrs(t *testing.T, base []any, extra ...woiAttr) ResourceSpec {
	t.Helper()
	attrs := append([]any{}, base...)
	for _, a := range extra {
		attrs = append(attrs, a)
	}
	// Reuse woiSpec's decoder by passing the full list through specExtra.
	return woiSpec(t, map[string]any{"attributes": attrs})
}

type woiCase struct {
	name   string
	target string // "credentials" (list form) or "system_credential" (object form)
	tweak  func(a woiAttr) woiAttr
}

func woiRunRejected(t *testing.T, cases []woiCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			into := woiListInto()
			if c.target == "system_credential" {
				into = woiObjectInto()
			}
			spec := woiSpecAttrs(t, woiTweakTarget(c.target, c.tweak),
				woiMapAttr("secrets_wo", "secrets_wo_version", into), woiVersionAttr("secrets_wo_version"))
			woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto")
		})
	}
}

// The top-level target is written into the body under a key other than path,
// or not at all on create or update.
func TestWriteOnlyInto_L1_TargetNotSentUnderPathRejected(t *testing.T) {
	cases := []woiCase{}
	for _, tgt := range []string{"credentials", "system_credential"} {
		tgt := tgt
		cases = append(cases,
			woiCase{tgt + " requestPath differs", tgt, func(a woiAttr) woiAttr { return woiWithAttr(a, "requestPath", "creds") }},
			woiCase{tgt + " createPath differs", tgt, func(a woiAttr) woiAttr { return woiWithAttr(a, "createPath", "spec.creds") }},
			woiCase{tgt + " updatePath differs", tgt, func(a woiAttr) woiAttr { return woiWithAttr(a, "updatePath", "update.creds") }},
			woiCase{tgt + " createOnly (absent from update body)", tgt, func(a woiAttr) woiAttr { return woiWithAttr(a, "createOnly", true) }},
			woiCase{tgt + " noSend", tgt, func(a woiAttr) woiAttr { return woiWithAttr(a, "noSend", true) }},
			woiCase{tgt + " computed-only (not settable, never sent)", tgt, func(a woiAttr) woiAttr {
				return woiWithAttr(a, "optional", nil)
			}},
		)
	}
	woiRunRejected(t, cases)
}

// A nested name the injection matches on (matchBy, fields, fieldKey) or writes
// (leaf) is serialized under its requestPath or dropped by noSend, so the body
// element never carries the apiPath key validation resolved.
func TestWriteOnlyInto_L1_NestedNotSentUnderApiPathRejected(t *testing.T) {
	cases := []woiCase{
		{"matchBy requestPath differs", "credentials", func(a woiAttr) woiAttr { return woiTweakNested(a, []string{"name"}, "requestPath", "credName") }},
		{"matchBy noSend", "credentials", func(a woiAttr) woiAttr { return woiTweakNested(a, []string{"name"}, "noSend", true) }},
	}
	for _, tgt := range []string{"credentials", "system_credential"} {
		tgt := tgt
		cases = append(cases,
			woiCase{tgt + " fields requestPath differs", tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields"}, "requestPath", "fieldsEx")
			}},
			woiCase{tgt + " fields noSend", tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields"}, "noSend", true)
			}},
			woiCase{tgt + " fieldKey requestPath differs", tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields", "key"}, "requestPath", "k")
			}},
			woiCase{tgt + " fieldKey noSend", tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields", "key"}, "noSend", true)
			}},
			woiCase{tgt + " leaf requestPath differs", tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields", "value"}, "requestPath", "secretValue")
			}},
			woiCase{tgt + " sensitiveFlag requestPath differs", tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields", "is_sensitive"}, "requestPath", "sensitive")
			}},
		)
	}
	woiRunRejected(t, cases)
}

// A required leaf can never be left null in config, so no map entry could
// ever be used (the plan's ValidateConfig rule demands value null).
func TestWriteOnlyInto_L1_RequiredLeafRejected(t *testing.T) {
	var cases []woiCase
	for _, tgt := range []string{"credentials", "system_credential"} {
		tgt := tgt
		cases = append(cases, woiCase{tgt + " leaf required", tgt, func(a woiAttr) woiAttr {
			a = woiTweakNested(a, []string{"credential_fields", "value"}, "optional", nil)
			return woiTweakNested(a, []string{"credential_fields", "value"}, "required", true)
		}})
	}
	woiRunRejected(t, cases)
}

// Control: the admin_provider-shaped fixture with every name sent under its
// apiPath still loads after the tweak helpers rebuild it (guards the helpers).
func TestWriteOnlyInto_L1_AttackFixtureControlLoads(t *testing.T) {
	for _, tgt := range []string{"credentials", "system_credential"} {
		into := woiListInto()
		if tgt == "system_credential" {
			into = woiObjectInto()
		}
		spec := woiSpecAttrs(t, woiTweakTarget(tgt, func(a woiAttr) woiAttr {
			return woiTweakNested(a, []string{"credential_fields", "type"}, "description", "unchanged")
		}), woiMapAttr("secrets_wo", "secrets_wo_version", into), woiVersionAttr("secrets_wo_version"))
		woiWantValid(t, spec, "secrets_wo", into)
	}
}

// A dotted apiPath is serialized by setPath as nested objects
// ({"spec":{"credentials":[...]}}), but validateWriteOnlyInto resolves the
// option's names by exact apiPath string ("Matching is exact"), so an
// injection that looks up body["spec.credentials"] / elem["meta.name"] never
// finds the element and the secret silently misses the body. Until the
// injector resolves dotted paths, such names must be rejected at load.
func TestWriteOnlyInto_L1_DottedApiPathRejected(t *testing.T) {
	type dotCase struct {
		name   string
		target string
		tweak  func(a woiAttr) woiAttr
		into   func(in map[string]any) map[string]any
	}
	set := func(k, v string) func(map[string]any) map[string]any {
		return func(in map[string]any) map[string]any { in[k] = v; return in }
	}
	cases := []dotCase{
		{"credentials path dotted", "credentials", func(a woiAttr) woiAttr { return woiWithAttr(a, "apiPath", "spec.credentials") }, set("path", "spec.credentials")},
		{"systemCredential path dotted", "system_credential", func(a woiAttr) woiAttr { return woiWithAttr(a, "apiPath", "spec.systemCredential") }, set("path", "spec.systemCredential")},
		{"matchBy dotted", "credentials", func(a woiAttr) woiAttr { return woiTweakNested(a, []string{"name"}, "apiPath", "meta.name") }, set("matchBy", "meta.name")},
	}
	for _, tgt := range []string{"credentials", "system_credential"} {
		cases = append(cases,
			dotCase{tgt + " fields dotted", tgt, func(a woiAttr) woiAttr { return woiTweakNested(a, []string{"credential_fields"}, "apiPath", "data.ex") }, set("fields", "data.ex")},
			dotCase{tgt + " fieldKey dotted", tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields", "key"}, "apiPath", "k.key")
			}, set("fieldKey", "k.key")},
			dotCase{tgt + " leaf dotted", tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields", "value"}, "apiPath", "secret.value")
			}, set("leaf", "secret.value")},
			dotCase{tgt + " sensitiveFlag dotted", tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields", "is_sensitive"}, "apiPath", "flags.isSensitive")
			}, set("sensitiveFlag", "flags.isSensitive")},
		)
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			into := woiListInto()
			if c.target == "system_credential" {
				into = woiObjectInto()
			}
			into = c.into(into)
			spec := woiSpecAttrs(t, woiTweakTarget(c.target, c.tweak),
				woiMapAttr("secrets_wo", "secrets_wo_version", into), woiVersionAttr("secrets_wo_version"))
			woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto")
		})
	}
}

// Attack round 2: a sensitiveFlag marked stringBool is sent by objectToRequest
// as the STRING "true"/"false" (attrToRequest, typesystem.go), because the API
// holds it in a string-valued container. validateWriteOnlyInto accepts it, so
// the injector would write a JSON bool true beside elements whose flag the
// backend can only deserialize as a string: either the request fails or the
// injected element's flag shape differs from every other element. The flag the
// injection sets must have the wire shape the engine itself sends; reject a
// stringBool sensitiveFlag at load. (Alternative: if the L3 injector writes
// "true" for a stringBool flag, dispute with that code and this test will be
// changed to assert the injected body.)
func TestWriteOnlyInto_L1_StringBoolSensitiveFlagRejected(t *testing.T) {
	for _, tgt := range []string{"credentials", "system_credential"} {
		t.Run(tgt, func(t *testing.T) {
			into := woiListInto()
			if tgt == "system_credential" {
				into = woiObjectInto()
			}
			base := woiTweakTarget(tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields", "is_sensitive"}, "stringBool", true)
			})
			spec := woiSpecAttrs(t, base,
				woiMapAttr("secrets_wo", "secrets_wo_version", into), woiVersionAttr("secrets_wo_version"))
			woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto", "sensitiveFlag")
		})
	}
}

// Attack round 3: the names the injection MATCHES on (matchBy, fields,
// fieldKey) must be configurable. A computed-only nested attribute
// (computed, neither required nor optional) cannot be set in config, so on
// create its plan value is unknown and objectToRequest drops it: the body
// element carries no name / dataEx / key and no injection can ever find its
// target. The L4 ValidateConfig rule resolves every map key against the
// configured credentials[name].credential_fields[key], which a computed-only
// name/key is always null in, so every entry would be rejected: the
// write-only map is unusable (same reasoning as the required leaf, F-23).
// Reject at load, naming the attribute and writeOnlyInto. (A computed-only
// fieldKey is already rejected by the existing matchByKey rule, so it is not
// repeated here.)
func TestWriteOnlyInto_L1_ComputedOnlyMatchNamesRejected(t *testing.T) {
	computedOnly := func(names ...string) func(a woiAttr) woiAttr {
		return func(a woiAttr) woiAttr {
			a = woiTweakNested(a, names, "required", nil)
			a = woiTweakNested(a, names, "optional", nil)
			return woiTweakNested(a, names, "computed", true)
		}
	}
	cases := []woiCase{
		{"credentials matchBy computed-only", "credentials", computedOnly("name")},
	}
	for _, tgt := range []string{"credentials", "system_credential"} {
		cases = append(cases,
			woiCase{tgt + " fields computed-only", tgt, computedOnly("credential_fields")},
		)
	}
	woiRunRejected(t, cases)
}

// Attack round 4: setPath (dynamic_resource.go) treats a segment of the form
// "name[3]" as an array index (parseIndexedSegment), so an attribute whose
// apiPath is "credentials[0]" is written to body["credentials"][0], and a
// nested "dataEx[0]" to elem["dataEx"][0]. The dot check added for F-26 lets
// such a name through, but the injector resolves the flat string, so it looks
// up body["credentials[0]"] / elem["dataEx[0]"] and silently misses. Each name
// must be one plain body key: reject an indexed segment at load, naming the
// attribute and writeOnlyInto. (Alternative: if the L3/L4 injector resolves
// names through parseIndexedSegment, dispute with that code and this test will
// be changed to assert the injected body.)
func TestWriteOnlyInto_L1_IndexedApiPathRejected(t *testing.T) {
	type idxCase struct {
		name   string
		target string
		tweak  func(a woiAttr) woiAttr
		key    string
		val    string
	}
	cases := []idxCase{
		{"credentials path indexed", "credentials", func(a woiAttr) woiAttr { return woiWithAttr(a, "apiPath", "credentials[0]") }, "path", "credentials[0]"},
		{"systemCredential path indexed", "system_credential", func(a woiAttr) woiAttr { return woiWithAttr(a, "apiPath", "systemCredential[0]") }, "path", "systemCredential[0]"},
		{"matchBy indexed", "credentials", func(a woiAttr) woiAttr { return woiTweakNested(a, []string{"name"}, "apiPath", "name[0]") }, "matchBy", "name[0]"},
	}
	for _, tgt := range []string{"credentials", "system_credential"} {
		cases = append(cases,
			idxCase{tgt + " fields indexed", tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields"}, "apiPath", "dataEx[0]")
			}, "fields", "dataEx[0]"},
			idxCase{tgt + " fieldKey indexed", tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields", "key"}, "apiPath", "key[0]")
			}, "fieldKey", "key[0]"},
			idxCase{tgt + " leaf indexed", tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields", "value"}, "apiPath", "value[0]")
			}, "leaf", "value[0]"},
			idxCase{tgt + " sensitiveFlag indexed", tgt, func(a woiAttr) woiAttr {
				return woiTweakNested(a, []string{"credential_fields", "is_sensitive"}, "apiPath", "isSensitive[0]")
			}, "sensitiveFlag", "isSensitive[0]"},
		)
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			into := woiListInto()
			if c.target == "system_credential" {
				into = woiObjectInto()
			}
			into[c.key] = c.val
			spec := woiSpecAttrs(t, woiTweakTarget(c.target, c.tweak),
				woiMapAttr("secrets_wo", "secrets_wo_version", into), woiVersionAttr("secrets_wo_version"))
			woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto")
		})
	}
}

// Attack round 4: validateWriteOnlyInto proves the target is sent under path,
// but not that nothing else in bodyFromRaw writes that key afterwards. Another
// settable top-level attribute whose request/create/update path is path (or
// sits under it, e.g. "credentials.extra", which setPath turns into a map that
// replaces the list) is set after the target in spec order and overwrites it;
// requestConstants/createConstants/updateConstants are applied after every
// attribute and do the same. The body then carries no credentials list (or a
// foreign one) for the injection to write into, so the secret silently never
// reaches the API. Reject at load, naming the attribute and writeOnlyInto.
func TestWriteOnlyInto_L1_TargetKeyOverwrittenRejected(t *testing.T) {
	type owCase struct {
		name   string
		target string
		extra  woiAttr
		spec   map[string]any
	}
	cases := []owCase{}
	for _, tgt := range []string{"credentials", "system_credential"} {
		p := "credentials"
		if tgt == "system_credential" {
			p = "systemCredential"
		}
		other := func(k, v string) woiAttr {
			return woiAttr{"name": "other_" + k, "type": "string", "optional": true, k: v}
		}
		cases = append(cases,
			owCase{tgt + " other attr apiPath under path", tgt, other("apiPath", p+".extra"), nil},
			owCase{tgt + " other attr requestPath = path", tgt, woiAttr{"name": "other_rp", "type": "string", "optional": true, "apiPath": "other", "requestPath": p}, nil},
			owCase{tgt + " other attr createPath = path", tgt, woiAttr{"name": "other_cp", "type": "string", "optional": true, "apiPath": "other", "createPath": p}, nil},
			owCase{tgt + " other attr updatePath = path", tgt, woiAttr{"name": "other_up", "type": "string", "optional": true, "apiPath": "other", "updatePath": p}, nil},
			owCase{tgt + " other attr createPath under path", tgt, woiAttr{"name": "other_cpu", "type": "string", "optional": true, "apiPath": "other", "createPath": p + ".extra"}, nil},
			owCase{tgt + " requestConstant at path", tgt, nil, map[string]any{"requestConstants": []any{map[string]any{"path": p, "value": nil}}}},
			owCase{tgt + " createConstant under path", tgt, nil, map[string]any{"createConstants": []any{map[string]any{"path": p + ".kind", "value": "x"}}}},
			owCase{tgt + " updateConstant at path", tgt, nil, map[string]any{"updateConstants": []any{map[string]any{"path": p, "value": []any{}}}}},
		)
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			into := woiListInto()
			if c.target == "system_credential" {
				into = woiObjectInto()
			}
			attrs := woiBaseAttrs()
			if c.extra != nil {
				attrs = append(attrs, c.extra)
			}
			attrs = append(attrs, woiMapAttr("secrets_wo", "secrets_wo_version", into), woiVersionAttr("secrets_wo_version"))
			extra := map[string]any{"attributes": attrs}
			for k, v := range c.spec {
				extra[k] = v
			}
			spec := woiSpec(t, extra)
			woiWantErr(t, spec, `"secrets_wo"`, "writeOnlyInto")
		})
	}
}
