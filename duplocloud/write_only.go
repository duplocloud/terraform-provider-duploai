package duplocloud

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/duplocloud/terraform-provider-duploai/duplosdk"
)

// ── Write-only arguments (Terraform 1.11+) ───────────────────────────────────
//
// A WriteOnly attribute is an alternative to an existing state-stored secret
// attribute: the value comes from config, goes into the request, and never
// reaches plan or state (the framework nulls it in every response). Because it
// cannot be diffed, its VersionAttribute decides when it is sent: on create
// whenever it is set, on update only when the version changed. The existing
// attribute is untouched, so configs on older Terraform keep working as before.

// writeOnlyAttrs returns the spec's WriteOnly attributes.
func (r *dynamicResource) writeOnlyAttrs() []AttributeSpec {
	var out []AttributeSpec
	for _, a := range r.spec.Attributes {
		if a.WriteOnly {
			out = append(out, a)
		}
	}
	return out
}

// writeOnlyVersionChanged reports, per WriteOnly attribute, whether its version
// attribute differs between plan and prior state — i.e. whether this update
// must send the value.
func (r *dynamicResource) writeOnlyVersionChanged(plan, state tftypes.Value) map[string]bool {
	var p, s map[string]tftypes.Value
	if plan.As(&p) != nil || state.As(&s) != nil {
		return nil
	}
	out := map[string]bool{}
	for _, a := range r.writeOnlyAttrs() {
		pv, sv := p[a.VersionAttribute], s[a.VersionAttribute]
		if !pv.IsNull() && !pv.Equal(sv) {
			out[a.Name] = true
		}
	}
	return out
}

// addWriteOnlyValues writes the config value of each WriteOnly attribute that
// send selects into the request body, at its create or update path.
func (r *dynamicResource) addWriteOnlyValues(config tftypes.Value, verb string, body map[string]any, send func(AttributeSpec) bool) {
	var top map[string]tftypes.Value
	if body == nil || config.As(&top) != nil {
		return
	}
	for _, a := range r.writeOnlyAttrs() {
		if !send(a) {
			continue
		}
		p := a.effectiveCreatePath()
		if verb == "update" {
			p = a.effectiveUpdatePath()
		}
		if p == "" {
			continue
		}
		if val, ok := attrToRequest(a, top[a.Name]); ok {
			setPath(body, strings.Split(p, "."), val)
		}
	}
}

// writeOnlyInUsePaths returns the update paths of the WriteOnly attributes in use
// (version set in the plan). mergeIntoCurrent keeps the stored value at these
// paths instead of deleting it as "planned null": a write-only secret is always
// null in the plan, and an update that is not rotating it must leave it exactly
// as stored. Deleting it made the backend see the secret as removed — flipping a
// skill-provisioned resource to Processing — before its hook restored the stored
// value, after which no reconcile was dispatched and the resource stayed
// Processing (seen live on RDS and ElastiCache).
func (r *dynamicResource) writeOnlyInUsePaths(plan map[string]tftypes.Value) map[string]bool {
	out := map[string]bool{}
	for _, a := range r.writeOnlyAttrs() {
		if v, ok := plan[a.VersionAttribute]; ok && !v.IsNull() {
			if p := a.effectiveUpdatePath(); p != "" {
				out[p] = true
			}
		}
	}
	return out
}

// resendOmittedWriteOnly writes the config value of each ResendWhenOmitted
// write-only attribute in use (its update path in inUse) into merged when the
// current record carries no real value there: absent, empty, or masked with
// redactedPrefix. A record that still returns the secret keeps it untouched.
func (r *dynamicResource) resendOmittedWriteOnly(merged map[string]any, config tftypes.Value, inUse map[string]bool) {
	var top map[string]tftypes.Value
	if config.As(&top) != nil {
		return
	}
	for _, a := range r.writeOnlyAttrs() {
		p := a.effectiveUpdatePath()
		if !a.ResendWhenOmitted || p == "" || !inUse[p] {
			continue
		}
		segs := strings.Split(p, ".")
		if cur, ok := lookupPath(merged, segs); ok && cur != nil {
			if s, isStr := cur.(string); !isStr || (s != "" && !strings.HasPrefix(s, redactedPrefix)) {
				continue
			}
		}
		if val, ok := attrToRequest(a, top[a.Name]); ok {
			setPath(merged, segs, val)
		}
	}
}

// keepShadowedNull holds null, in a refreshed state, every attribute that shares
// a WriteOnly attribute's create path while that write-only alternative is in use
// (its version is set): such an attribute is null in the prior state because the
// user moved the secret to the write-only argument, and reading the API's echo
// of the secret into it would put the secret back into state and show a diff.
func (r *dynamicResource) keepShadowedNull(prior, next tftypes.Value) tftypes.Value {
	wo := r.writeOnlyAttrs()
	if len(wo) == 0 {
		return next
	}
	var p, n map[string]tftypes.Value
	if prior.As(&p) != nil || next.As(&n) != nil {
		return next
	}
	changed := false
	for _, w := range wo {
		// A writeOnlyInto map has no create path: matching on "" would null
		// every path-less attribute (URL parameters, version attributes).
		if w.WriteOnlyInto != "" {
			continue
		}
		if v, ok := p[w.VersionAttribute]; !ok || v.IsNull() || !v.IsKnown() {
			continue
		}
		for _, a := range r.spec.Attributes {
			if a.WriteOnly || a.effectiveCreatePath() != w.effectiveCreatePath() {
				continue
			}
			if pv, ok := p[a.Name]; ok && pv.IsNull() && !n[a.Name].IsNull() {
				n[a.Name] = tftypes.NewValue(n[a.Name].Type(), nil)
				changed = true
			}
		}
	}
	if !changed {
		return next
	}
	return tftypes.NewValue(next.Type(), n)
}

// writeOnlyValidator requires a WriteOnly value and its version together: a value
// with no version could never send a later change (silently ignored), and a
// version with no value would keep the write-only handling active for a secret
// that is no longer configured.
type writeOnlyValidator struct{ spec ResourceSpec }

func (v writeOnlyValidator) Description(_ context.Context) string {
	return "Requires a write-only attribute and its version attribute to be set together."
}

func (v writeOnlyValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v writeOnlyValidator) ValidateResource(_ context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	for _, a := range v.spec.Attributes {
		if !a.WriteOnly {
			continue
		}
		valueSet, versionSet := !configAttrNull(req.Config.Raw, a.Name), !configAttrNull(req.Config.Raw, a.VersionAttribute)
		if valueSet && !versionSet {
			resp.Diagnostics.AddAttributeError(path.Root(a.VersionAttribute), "Missing "+a.VersionAttribute,
				fmt.Sprintf("%s is write-only, so Terraform cannot detect when it changes. Set %s (for example to 1) "+
					"and increase it whenever %s changes; only then is the new value sent.", a.Name, a.VersionAttribute, a.Name))
		}
		// A version with no value would make updates re-send the stored secret
		// as if the write-only argument were still in use.
		if versionSet && !valueSet {
			resp.Diagnostics.AddAttributeError(path.Root(a.VersionAttribute), "Missing "+a.Name,
				fmt.Sprintf("%s versions %s; set %s too, or remove %s.", a.VersionAttribute, a.Name, a.Name, a.VersionAttribute))
		}
	}
	validateWriteOnlyIntoKeys(v.spec, req.Config.Raw, &resp.Diagnostics)
}

// ── writeOnlyInto: write-only map(string) injected into a credential list ────
//
// A writeOnlyInto map supplies secrets for fields of the standard DuploAI
// credential shape: a top-level target attribute that is a list(object) of
// credentials matched by child `name` (map key "<credential name>/<field key>")
// or a single object (map key "<field key>"), each with a list(object)
// `credential_fields` matched by child `key`. The map value goes to the field's
// `value` child and its `is_sensitive` child is forced true, so the backend
// keeps the stored secret whenever a later update omits it. Every body key is
// taken from those attributes' apiPaths, never hard-coded.
//
// Injection runs on the fully built request body (attributes, constants,
// idRequestPath) and only ever writes into elements already there: a key whose
// credential or field is not in the body, appears twice, or sits in a slot of
// the wrong shape is an error naming the key, reported before any HTTP call —
// a secret is never silently dropped or appended somewhere unexpected.

// writeOnlyIntoKeys are the request-body paths a writeOnlyInto target resolves
// to for one verb. target is relative to the body root; the rest are relative
// to the credential element or field element.
type writeOnlyIntoKeys struct {
	targetName                                    string
	list                                          bool
	target, name, fields, key, value, isSensitive []string
}

// splitWriteOnlyIntoKey splits a list-target map key at its LAST '/' into the
// credential name (which may itself contain '/') and the field key. Both sides
// must be non-blank.
func splitWriteOnlyIntoKey(key string) (name, field string, err error) {
	i := strings.LastIndex(key, "/")
	if i < 0 {
		return "", "", fmt.Errorf("key must have the form \"<credential name>/<field key>\"")
	}
	name, field = key[:i], key[i+1:]
	if strings.TrimSpace(name) == "" {
		return "", "", fmt.Errorf("the credential name before the last '/' is empty; the key must have the form \"<credential name>/<field key>\"")
	}
	if strings.TrimSpace(field) == "" {
		return "", "", fmt.Errorf("the field key after the last '/' is empty; the key must have the form \"<credential name>/<field key>\"")
	}
	return name, field, nil
}

// childRequestPath is the body path of a nested child as objectToRequest writes
// it (requestPath, falling back to the attribute name).
func childRequestPath(attrs []AttributeSpec, name string) ([]string, bool) {
	c := findAttr(attrs, name)
	if c == nil {
		return nil, false
	}
	p := c.requestPath()
	if p == "" {
		p = c.Name
	}
	return strings.Split(p, "."), true
}

// resolveWriteOnlyIntoKeys resolves a's writeOnlyInto target to its body paths
// for verb ("create" or "update") from the spec's apiPaths.
func (r *dynamicResource) resolveWriteOnlyIntoKeys(a AttributeSpec, verb string) (writeOnlyIntoKeys, error) {
	k := writeOnlyIntoKeys{targetName: a.WriteOnlyInto}
	t := findAttr(r.spec.Attributes, a.WriteOnlyInto)
	if t == nil {
		return k, fmt.Errorf("writeOnlyInto target %q is not an attribute of %s", a.WriteOnlyInto, r.spec.Name)
	}
	info, _ := parseType(t.Type)
	k.list = info.coll != ""
	p := t.effectiveCreatePath()
	if verb == "update" {
		p = t.effectiveUpdatePath()
	}
	if p == "" {
		return k, fmt.Errorf("%s is not sent in the %s request", t.Name, verb)
	}
	k.target = strings.Split(p, ".")
	ok := true
	var got bool
	if k.list {
		k.name, got = childRequestPath(t.Attributes, "name")
		ok = ok && got
	}
	k.fields, got = childRequestPath(t.Attributes, "credential_fields")
	ok = ok && got
	if f := findAttr(t.Attributes, "credential_fields"); f != nil {
		k.key, got = childRequestPath(f.Attributes, "key")
		ok = ok && got
		k.value, got = childRequestPath(f.Attributes, "value")
		ok = ok && got
		k.isSensitive, got = childRequestPath(f.Attributes, "is_sensitive")
		ok = ok && got
	}
	if !ok {
		return k, fmt.Errorf("writeOnlyInto target %q does not have the credential shape (name, credential_fields.key/value/is_sensitive)", t.Name)
	}
	return k, nil
}

// hasWriteOnlyInto reports whether the spec has any writeOnlyInto map.
func (r *dynamicResource) hasWriteOnlyInto() bool {
	for _, a := range r.writeOnlyAttrs() {
		if a.WriteOnlyInto != "" {
			return true
		}
	}
	return false
}

// writeOnlyIntoSendAll selects every entry (create, update-after-create).
func writeOnlyIntoSendAll(AttributeSpec) func(string) bool {
	return func(string) bool { return true }
}

// writeOnlyIntoSendKeys selects the entries of writeOnlyInto map a an update
// sends: every entry when its version changed, otherwise only entries whose
// (credential name, field key) pair is absent from prior state — a new field or
// a renamed credential, which the backend would otherwise store blank. A pair
// present in prior state with a null value (after import) counts as present. A
// malformed key is selected so injection reports it.
func (r *dynamicResource) writeOnlyIntoSendKeys(a AttributeSpec, versionChanged bool, prior tftypes.Value) func(string) bool {
	if versionChanged {
		return func(string) bool { return true }
	}
	t := findAttr(r.spec.Attributes, a.WriteOnlyInto)
	present := map[[2]string]bool{}
	list := false
	if t != nil {
		info, _ := parseType(t.Type)
		list = info.coll != ""
		for _, c := range writeOnlyIntoCredentials(tfObjAttr(prior, t.Name), list) {
			for _, f := range tfListElems(c["credential_fields"]) {
				if key, ok := tfString(f["key"]); ok {
					name := ""
					if list {
						name, _ = tfString(c["name"])
					}
					present[[2]string{name, key}] = true
				}
			}
		}
	}
	return func(key string) bool {
		if !list {
			return !present[[2]string{"", key}]
		}
		name, field, err := splitWriteOnlyIntoKey(key)
		if err != nil {
			return true
		}
		return !present[[2]string{name, field}]
	}
}

// injectWriteOnlyInto writes each selected entry of every writeOnlyInto map in
// config into its credential field of the built body: value = map value,
// isSensitive = true. Any entry that cannot be placed adds an error naming the
// attribute and the exact map key; then nothing is written at all and the
// caller must stop before the HTTP call. It returns ctx carrying the values it
// wrote, so the client redacts them from API errors and logged bodies; the
// caller must send the request under that context.
func (r *dynamicResource) injectWriteOnlyInto(ctx context.Context, config tftypes.Value, verb string, body map[string]any, send func(AttributeSpec) func(string) bool, diags *diag.Diagnostics) context.Context {
	var top map[string]tftypes.Value
	if config.As(&top) != nil {
		return ctx
	}
	type write struct {
		field map[string]any
		k     writeOnlyIntoKeys
		val   string
	}
	var writes []write
	failed := false
	for _, a := range r.writeOnlyAttrs() {
		if a.WriteOnlyInto == "" {
			continue
		}
		mv, ok := top[a.Name]
		if !ok || mv.IsNull() || !mv.IsKnown() {
			continue
		}
		var m map[string]tftypes.Value
		if mv.As(&m) != nil {
			continue
		}
		sel := send(a)
		keys := make([]string, 0, len(m))
		for key := range m {
			if sel(key) {
				keys = append(keys, key)
			}
		}
		if len(keys) == 0 {
			continue
		}
		sort.Strings(keys)
		fail := func(key, reason string) {
			failed = true
			diags.AddAttributeError(path.Root(a.Name).AtMapKey(key), "Cannot send write-only value",
				writeOnlyIntoKeyError(a.Name, key, reason))
		}
		k, err := r.resolveWriteOnlyIntoKeys(a, verb)
		if err != nil {
			for _, key := range keys {
				fail(key, err.Error())
			}
			continue
		}
		for _, key := range keys {
			field, reason := placeWriteOnlyIntoKey(body, k, key)
			if reason != "" {
				fail(key, reason)
				continue
			}
			v := m[key]
			var s string
			if !v.IsKnown() || v.IsNull() || v.As(&s) != nil {
				fail(key, "the value is unknown or null")
				continue
			}
			if strings.TrimSpace(s) == "" {
				fail(key, "the value is empty; an empty secret is never sent")
				continue
			}
			writes = append(writes, write{field: field, k: k, val: s})
		}
	}
	if failed {
		return ctx
	}
	vals := make([]string, 0, len(writes))
	for _, w := range writes {
		setPath(w.field, w.k.value, w.val)
		setPath(w.field, w.k.isSensitive, true)
		vals = append(vals, w.val)
	}
	return duplosdk.WithRedactedValues(ctx, vals...)
}

// placeWriteOnlyIntoKey finds the body field element key addresses, or returns
// why it cannot (never creates or appends anything).
func placeWriteOnlyIntoKey(body map[string]any, k writeOnlyIntoKeys, key string) (map[string]any, string) {
	cred, field, reason := parseWriteOnlyIntoKey(k, key)
	if reason != "" {
		return nil, reason
	}
	target := strings.Join(k.target, ".")
	slot, ok := lookupPath(body, k.target)
	if !ok || slot == nil {
		return nil, fmt.Sprintf("the request body has no %s (is %s set in the configuration?)", target, k.targetName)
	}
	var holders []map[string]any
	if k.list {
		elems, isList := slot.([]any)
		if !isList {
			return nil, fmt.Sprintf("%s in the request body is not a list", target)
		}
		for _, e := range elems {
			if em, isObj := e.(map[string]any); isObj {
				holders = append(holders, em)
			}
		}
	} else {
		obj, isObj := slot.(map[string]any)
		if !isObj {
			return nil, fmt.Sprintf("%s in the request body is not an object", target)
		}
		holders = []map[string]any{obj}
	}
	creds := make([]writeOnlyIntoCred, 0, len(holders))
	for _, h := range holders {
		c := writeOnlyIntoCred{}
		if n, found := lookupPath(h, k.name); k.list && found {
			c.name, c.hasName = n.(string)
		}
		fs, found := lookupPath(h, k.fields)
		elems, isList := fs.([]any)
		switch {
		case !found || fs == nil:
			c.fieldsState = writeOnlyIntoFieldsMissing
		case !isList:
			c.fieldsState = writeOnlyIntoFieldsNotList
		}
		for _, e := range elems {
			em, isObj := e.(map[string]any)
			if !isObj {
				continue
			}
			f := writeOnlyIntoField{elem: em}
			if kv, found := lookupPath(em, k.key); found {
				f.key, f.hasKey = kv.(string)
			}
			if cur, found := lookupPath(em, k.value); found && cur != nil && cur != "" {
				f.valueSet = true
			}
			c.fields = append(c.fields, f)
		}
		creds = append(creds, c)
	}
	f, reason := matchWriteOnlyIntoKey(k, creds, cred, field)
	if reason != "" {
		return nil, reason
	}
	return f.elem, ""
}

// writeOnlyIntoCred / writeOnlyIntoField are one credential and its fields,
// read from either the request body (apply) or the configuration (plan), so
// both paths match a writeOnlyInto key with the same rules and messages.
type writeOnlyIntoCred struct {
	name        string
	hasName     bool
	fieldsState int
	fields      []writeOnlyIntoField
}

type writeOnlyIntoField struct {
	key      string
	hasKey   bool
	valueSet bool
	// notSensitive is is_sensitive configured explicitly false (plan path
	// only). Apply forces isSensitive = true on an injected field, so a
	// configured false would leave state and the backend disagreeing for good.
	// The apply path never sets it: the body there is built from the plan,
	// where an unset optional+computed is_sensitive may carry a prior false.
	notSensitive bool
	elem         map[string]any // body element (apply path only)
}

const (
	writeOnlyIntoFieldsOK = iota
	writeOnlyIntoFieldsMissing
	writeOnlyIntoFieldsNotList
)

// parseWriteOnlyIntoKey splits key into credential name (list targets) and
// field key, or returns why the key is malformed.
func parseWriteOnlyIntoKey(k writeOnlyIntoKeys, key string) (cred, field, reason string) {
	if k.list {
		var err error
		if cred, field, err = splitWriteOnlyIntoKey(key); err != nil {
			return "", "", err.Error()
		}
		return cred, field, ""
	}
	if strings.TrimSpace(key) == "" {
		return "", "", "the field key is empty"
	}
	return "", key, ""
}

// matchWriteOnlyIntoKey finds the single field (cred, field) addresses among
// creds (exactly one element for an object target), or returns why it cannot.
func matchWriteOnlyIntoKey(k writeOnlyIntoKeys, creds []writeOnlyIntoCred, cred, field string) (*writeOnlyIntoField, string) {
	var holder *writeOnlyIntoCred
	where := strings.Join(k.target, ".")
	if k.list {
		var hits []*writeOnlyIntoCred
		for i := range creds {
			if creds[i].hasName && creds[i].name == cred {
				hits = append(hits, &creds[i])
			}
		}
		switch len(hits) {
		case 0:
			return nil, fmt.Sprintf("no %s element named %q in the request body", k.targetName, cred)
		case 1:
			holder = hits[0]
		default:
			return nil, fmt.Sprintf("%d %s elements are named %q; the name must be unique", len(hits), k.targetName, cred)
		}
		where = fmt.Sprintf("%s element %q", k.targetName, cred)
	} else {
		if len(creds) != 1 {
			return nil, fmt.Sprintf("%s in the request body is not an object", where)
		}
		holder = &creds[0]
	}
	switch holder.fieldsState {
	case writeOnlyIntoFieldsMissing:
		return nil, fmt.Sprintf("%s has no credential_fields", where)
	case writeOnlyIntoFieldsNotList:
		return nil, fmt.Sprintf("credential_fields of %s in the request body is not a list", where)
	}
	var hits []*writeOnlyIntoField
	for i := range holder.fields {
		if holder.fields[i].hasKey && holder.fields[i].key == field {
			hits = append(hits, &holder.fields[i])
		}
	}
	switch len(hits) {
	case 0:
		return nil, fmt.Sprintf("%s has no credential_fields key %q", where, field)
	case 1:
	default:
		return nil, fmt.Sprintf("%s has %d credential_fields with key %q; the key must be unique", where, len(hits), field)
	}
	if hits[0].valueSet {
		return nil, fmt.Sprintf("credential_fields key %q of %s also sets value; set the secret in one place only (leave value unset)", field, where)
	}
	if hits[0].notSensitive {
		return nil, fmt.Sprintf("credential_fields key %q of %s sets is_sensitive = false; a write-only secret is always sent as sensitive, so leave is_sensitive unset or true", field, where)
	}
	return hits[0], ""
}

// writeOnlyIntoConfigCreds reads the credentials of a configured target value
// for matchWriteOnlyIntoKey. ok is false when the target is null or anything a
// match depends on (the list, an element, a name, credential_fields, a key) is
// unknown at validate time: apply checks those once they resolve. An unknown
// value counts as not set.
func writeOnlyIntoConfigCreds(v tftypes.Value, list bool) ([]writeOnlyIntoCred, bool) {
	if v.Type() == nil || v.IsNull() || !v.IsKnown() {
		return nil, false
	}
	var objs []tftypes.Value
	if list {
		if v.As(&objs) != nil {
			return nil, false
		}
	} else {
		objs = []tftypes.Value{v}
	}
	creds := make([]writeOnlyIntoCred, 0, len(objs))
	for _, o := range objs {
		var m map[string]tftypes.Value
		if !o.IsKnown() || o.As(&m) != nil {
			return nil, false
		}
		if o.IsNull() {
			continue
		}
		c := writeOnlyIntoCred{}
		if list {
			n := m["name"]
			if n.Type() != nil && !n.IsKnown() {
				return nil, false
			}
			c.name, c.hasName = tfString(n)
		}
		fs := m["credential_fields"]
		if fs.Type() != nil && !fs.IsKnown() {
			return nil, false
		}
		var elems []tftypes.Value
		if fs.Type() == nil || fs.IsNull() || fs.As(&elems) != nil {
			c.fieldsState = writeOnlyIntoFieldsMissing
		}
		for _, e := range elems {
			var em map[string]tftypes.Value
			if !e.IsKnown() || e.As(&em) != nil {
				return nil, false
			}
			if e.IsNull() {
				continue
			}
			kv := em["key"]
			if kv.Type() != nil && !kv.IsKnown() {
				return nil, false
			}
			f := writeOnlyIntoField{}
			f.key, f.hasKey = tfString(kv)
			if s, ok := tfString(em["value"]); ok && s != "" {
				f.valueSet = true
			}
			if sv := em["is_sensitive"]; sv.Type() != nil && sv.IsKnown() && !sv.IsNull() {
				var b bool
				f.notSensitive = sv.As(&b) == nil && !b
			}
			c.fields = append(c.fields, f)
		}
		creds = append(creds, c)
	}
	return creds, true
}

// validateWriteOnlyIntoKeys reports, at plan time, every key of a configured
// writeOnlyInto map that apply would refuse because it matches no configured
// credential field, the target block is not set, or that field also sets
// value or sets is_sensitive = false. Anything unknown at validate time is
// skipped; apply still checks it.
func validateWriteOnlyIntoKeys(spec ResourceSpec, config tftypes.Value, diags *diag.Diagnostics) {
	var top map[string]tftypes.Value
	if !config.IsKnown() || config.IsNull() || config.As(&top) != nil {
		return
	}
	r := &dynamicResource{spec: spec}
	for _, a := range spec.Attributes {
		if !a.WriteOnly || a.WriteOnlyInto == "" {
			continue
		}
		mv, ok := top[a.Name]
		if !ok || mv.IsNull() || !mv.IsKnown() {
			continue
		}
		var m map[string]tftypes.Value
		if mv.As(&m) != nil || len(m) == 0 {
			continue
		}
		k, err := r.resolveWriteOnlyIntoKeys(a, "create")
		if err != nil {
			continue // a spec error; apply reports it
		}
		tv := top[a.WriteOnlyInto]
		// A target left out of the config is known to be empty: every key
		// fails, as it does at apply.
		targetUnset := tv.Type() != nil && tv.IsKnown() && tv.IsNull()
		creds, ok := writeOnlyIntoConfigCreds(tv, k.list)
		if !ok && !targetUnset {
			continue
		}
		keys := make([]string, 0, len(m))
		for key := range m {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			cred, field, reason := parseWriteOnlyIntoKey(k, key)
			if reason == "" && targetUnset {
				reason = fmt.Sprintf("%s is not set; declare it with this field (value unset)", a.WriteOnlyInto)
			} else if reason == "" {
				_, reason = matchWriteOnlyIntoKey(k, creds, cred, field)
			}
			if reason != "" {
				diags.AddAttributeError(path.Root(a.Name), "Cannot send write-only value",
					writeOnlyIntoKeyError(a.Name, key, reason))
			}
		}
	}
}

// writeOnlyIntoKeyError is the detail of a writeOnlyInto key that cannot be
// sent, shared by plan-time validation and apply.
func writeOnlyIntoKeyError(attr, key, reason string) string {
	return fmt.Sprintf("%s[%q]: %s. Nothing was sent.", attr, key, reason)
}

// keepShadowedNullInto holds null, in a state built from an API response, the
// value of every credential field targeted by a writeOnlyInto map in use (its
// version set in prior): a field whose prior value is null. The secret went in
// through the write-only map; the API echoes it back as "", masked, or in plain
// text, and none of those may reach state. Elements are paired by credential
// name and field key, so a reordered response or a server-added field is
// handled; a field with a prior value (legacy plaintext) keeps the released
// behaviour.
func (r *dynamicResource) keepShadowedNullInto(prior, next tftypes.Value) tftypes.Value {
	var p, n map[string]tftypes.Value
	if prior.IsNull() || !prior.IsKnown() || next.IsNull() || !next.IsKnown() || prior.As(&p) != nil || next.As(&n) != nil {
		return next
	}
	changed := false
	for _, w := range r.writeOnlyAttrs() {
		if w.WriteOnlyInto == "" {
			continue
		}
		if v, ok := p[w.VersionAttribute]; !ok || v.IsNull() || !v.IsKnown() {
			continue
		}
		t := findAttr(r.spec.Attributes, w.WriteOnlyInto)
		pv, nv := p[w.WriteOnlyInto], n[w.WriteOnlyInto]
		if t == nil || pv.IsNull() || !pv.IsKnown() || nv.IsNull() || !nv.IsKnown() {
			continue
		}
		info, _ := parseType(t.Type)
		if info.coll == "" {
			if out, ch := nullShadowedCredential(pv, nv); ch {
				n[w.WriteOnlyInto], changed = out, true
			}
			continue
		}
		var pe, ne []tftypes.Value
		if pv.As(&pe) != nil || nv.As(&ne) != nil {
			continue
		}
		listChanged := false
		for i, e := range ne {
			pm := uniqueByString(pe, "name", tfObjAttr(e, "name"))
			if pm == nil {
				continue
			}
			if out, ch := nullShadowedCredential(*pm, e); ch {
				ne[i], listChanged = out, true
			}
		}
		if listChanged {
			n[w.WriteOnlyInto], changed = tftypes.NewValue(nv.Type(), ne), true
		}
	}
	if !changed {
		return next
	}
	return tftypes.NewValue(next.Type(), n)
}

// nullShadowedCredential nulls next's credential_fields values whose prior field
// (same key) had a null value.
func nullShadowedCredential(prior, next tftypes.Value) (tftypes.Value, bool) {
	var pc, nc map[string]tftypes.Value
	if prior.As(&pc) != nil || next.As(&nc) != nil {
		return next, false
	}
	pf, nf := pc["credential_fields"], nc["credential_fields"]
	var pe, ne []tftypes.Value
	if pf.IsNull() || !pf.IsKnown() || nf.IsNull() || !nf.IsKnown() || pf.As(&pe) != nil || nf.As(&ne) != nil {
		return next, false
	}
	changed := false
	for i, e := range ne {
		pm := uniqueByString(pe, "key", tfObjAttr(e, "key"))
		if pm == nil {
			continue
		}
		var pfm, nfm map[string]tftypes.Value
		if pm.As(&pfm) != nil || e.As(&nfm) != nil {
			continue
		}
		pval, nval := pfm["value"], nfm["value"]
		if !pval.IsKnown() || !pval.IsNull() || nval.IsNull() {
			continue
		}
		nfm["value"] = tftypes.NewValue(nval.Type(), nil)
		ne[i], changed = tftypes.NewValue(e.Type(), nfm), true
	}
	if !changed {
		return next, false
	}
	nc["credential_fields"] = tftypes.NewValue(nf.Type(), ne)
	return tftypes.NewValue(next.Type(), nc), true
}

// uniqueByString returns the single element of elems whose string child attr
// equals want (a known string), or nil when there is none or more than one.
func uniqueByString(elems []tftypes.Value, attr string, want tftypes.Value) *tftypes.Value {
	w, ok := tfString(want)
	if !ok {
		return nil
	}
	var hit *tftypes.Value
	for i := range elems {
		if s, ok := tfString(tfObjAttr(elems[i], attr)); ok && s == w {
			if hit != nil {
				return nil
			}
			hit = &elems[i]
		}
	}
	return hit
}

// tfObjAttr returns child attr of object value v (a null value when absent).
func tfObjAttr(v tftypes.Value, attr string) tftypes.Value {
	var m map[string]tftypes.Value
	if v.IsNull() || !v.IsKnown() || v.As(&m) != nil {
		return tftypes.Value{}
	}
	return m[attr]
}

// tfString returns v as a Go string when it is a known, non-null string.
func tfString(v tftypes.Value) (string, bool) {
	var s string
	if v.Type() == nil || v.IsNull() || !v.IsKnown() || v.As(&s) != nil {
		return "", false
	}
	return s, true
}

// tfListElems decodes a known list/set of objects into their attribute maps.
func tfListElems(v tftypes.Value) []map[string]tftypes.Value {
	var elems []tftypes.Value
	if v.Type() == nil || v.IsNull() || !v.IsKnown() || v.As(&elems) != nil {
		return nil
	}
	out := make([]map[string]tftypes.Value, 0, len(elems))
	for _, e := range elems {
		var m map[string]tftypes.Value
		if e.IsNull() || !e.IsKnown() || e.As(&m) != nil {
			continue
		}
		out = append(out, m)
	}
	return out
}

// writeOnlyIntoCredentials returns the credential objects of a target value:
// each list element, or the single object.
func writeOnlyIntoCredentials(v tftypes.Value, list bool) []map[string]tftypes.Value {
	if !list {
		var m map[string]tftypes.Value
		if v.Type() == nil || v.IsNull() || !v.IsKnown() || v.As(&m) != nil {
			return nil
		}
		return []map[string]tftypes.Value{m}
	}
	return tfListElems(v)
}
