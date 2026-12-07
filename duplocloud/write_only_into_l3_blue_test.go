package duplocloud

// DUPLOAI-3043 L3 Blue-side coverage for use sites Red's rows do not reach:
// the updateAfterCreate pre-check (a misfit in the PUT body fails before the
// POST), the update-after-create injection error path, and the pure helpers.

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// updateAfterCreate + updateConstants replacing the target: the PUT body could
// never carry the secret, so Create must fail before the POST, not after it.
func TestWOI3Blue_UpdateAfterCreateMisfitFailsBeforePost(t *testing.T) {
	t.Parallel()
	h := newWOI3Fixture(t, map[string]any{
		"updateAfterCreate": true,
		"updateConstants":   []any{map[string]any{"path": "credentials", "value": "x"}},
	}, nil)
	woi3WantKeyErr(t, h, h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
		"credential_values_wo":         woi3Map("default/secret_key", woi3Secret),
		"credential_values_wo_version": woi3Num(1),
	})), woi3Attr, "default/secret_key")
}

// updateAfterCreate + idRequestPath on the target: the pre-check uses a
// placeholder id, so the collision is caught before the POST as well.
func TestWOI3Blue_UpdateAfterCreateIDRequestPathFailsBeforePost(t *testing.T) {
	t.Parallel()
	h := newWOI3Fixture(t, map[string]any{"updateAfterCreate": true, "idRequestPath": "credentials"}, nil)
	woi3WantKeyErr(t, h, h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
		"credential_values_wo":         woi3Map("default/secret_key", woi3Secret),
		"credential_values_wo_version": woi3Num(1),
	})), woi3Attr, "default/secret_key")
}

// Without a writeOnlyInto map the updateAfterCreate pre-check is skipped, so a
// spec with no write-only map keeps today's request sequence (POST then PUT).
func TestWOI3Blue_UpdateAfterCreateNoMapUnchanged(t *testing.T) {
	t.Parallel()
	h := newWOI3Fixture(t, map[string]any{"updateAfterCreate": true}, nil)
	woi3NoErr(t, h.create(h.obj(map[string]tftypes.Value{
		"credentials": h.creds(woi3C{name: "default", fields: []woi3F{{key: "region", value: "us-east-1"}}}),
	})))
	var methods []string
	for _, r := range h.writes() {
		methods = append(methods, r.method)
	}
	if len(methods) != 2 || methods[0] != "POST" || methods[1] != "PUT" {
		t.Fatalf("writes = %v, want [POST PUT]", methods)
	}
	if f := woi3BodyField(t, h.lastWrite("PUT"), woi3APKeys, "default", "region"); f["value"] != "us-east-1" {
		t.Errorf("PUT body changed: %v", f)
	}
}

func TestWOI3Blue_SplitWriteOnlyIntoKey(t *testing.T) {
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

// keepShadowedNullInto on a null/unknown prior (import, create plan without
// the target) leaves next untouched and never panics.
func TestWOI3Blue_KeepShadowedNullIntoNullPrior(t *testing.T) {
	t.Parallel()
	h := newWOI3Real(t)
	next := woi3ReadPrior(h, "x", "y", 1, 1)
	for _, prior := range []tftypes.Value{
		tftypes.NewValue(h.typ, nil),
		tftypes.NewValue(h.typ, tftypes.UnknownValue),
		h.prior(map[string]tftypes.Value{"credential_values_wo_version": woi3Num(1)}),
	} {
		if got := h.r.keepShadowedNullInto(prior, next); !got.Equal(next) {
			t.Errorf("prior %v changed next: %v", prior, got)
		}
	}
}
