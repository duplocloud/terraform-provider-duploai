package duplocloud

// F-118 (DUPLOAI-3043): a credential field targeted by a write-only map must
// not set is_sensitive = false. Apply forces isSensitive = true on the field it
// injects, so a configured false would leave state and the backend disagreeing
// on every later plan. Plan-time validation rejects it; null and true are fine.

import (
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// credentialsWithSensitive declares credentials = [{ name = cred,
// credential_fields = [{ key = key, is_sensitive = sens }] }], value unset.
func (a *woiAP) credentialsWithSensitive(t *testing.T, cred, key string, sens tftypes.Value) tftypes.Value {
	t.Helper()
	lt := a.res(t).ValueType().(tftypes.Object).AttributeTypes["credentials"].(tftypes.List)
	ct := lt.ElementType.(tftypes.Object)
	ft := ct.AttributeTypes["credential_fields"].(tftypes.List)
	field := woiAPNullObj(ft.ElementType.(tftypes.Object), map[string]tftypes.Value{
		"key":          tftypes.NewValue(tftypes.String, key),
		"is_sensitive": sens,
	})
	cr := woiAPNullObj(ct, map[string]tftypes.Value{
		"name":              tftypes.NewValue(tftypes.String, cred),
		"credential_fields": tftypes.NewValue(ft, []tftypes.Value{field}),
	})
	return tftypes.NewValue(lt, []tftypes.Value{cr})
}

// systemCredentialWithSensitive declares system_credential = { name = name,
// credential_fields = [{ key = key, is_sensitive = sens }] }, value unset.
func (a *woiAP) systemCredentialWithSensitive(t *testing.T, name, key string, sens tftypes.Value) tftypes.Value {
	t.Helper()
	ot := a.res(t).ValueType().(tftypes.Object).AttributeTypes["system_credential"].(tftypes.Object)
	ft := ot.AttributeTypes["credential_fields"].(tftypes.List)
	field := woiAPNullObj(ft.ElementType.(tftypes.Object), map[string]tftypes.Value{
		"key":          tftypes.NewValue(tftypes.String, key),
		"is_sensitive": sens,
	})
	return woiAPNullObj(ot, map[string]tftypes.Value{
		"name":              tftypes.NewValue(tftypes.String, name),
		"credential_fields": tftypes.NewValue(ft, []tftypes.Value{field}),
	})
}

func TestWOIAP_Blue_F118_IsSensitiveFalseRejected(t *testing.T) {
	t.Parallel()
	a := newWOIAP(t)
	cases := []struct {
		name    string
		sens    tftypes.Value
		wantErr bool
	}{
		{"false", tftypes.NewValue(tftypes.Bool, false), true},
		{"null", tftypes.NewValue(tftypes.Bool, nil), false},
		{"true", tftypes.NewValue(tftypes.Bool, true), false},
		// Unknown at validate time: skipped (apply forces true).
		{"unknown", tftypes.NewValue(tftypes.Bool, tftypes.UnknownValue), false},
	}
	for _, tc := range cases {
		t.Run("credentials/"+tc.name, func(t *testing.T) {
			cfg := a.config(t, map[string]tftypes.Value{
				"name":                         tftypes.NewValue(tftypes.String, "prov-3043"),
				"credentials":                  a.credentialsWithSensitive(t, "default", "clientId", tc.sens),
				"credential_values_wo":         woiAPMap("default/clientId", "PLACEHOLDER-id"),
				"credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
			})
			checkF118(t, qaAdvErr(a.validate(t, cfg, true)), tc.wantErr, `credential_values_wo["default/clientId"]`)
		})
		t.Run("system_credential/"+tc.name, func(t *testing.T) {
			cfg := a.config(t, map[string]tftypes.Value{
				"name":                                tftypes.NewValue(tftypes.String, "prov-3043"),
				"system_credential":                   a.systemCredentialWithSensitive(t, "sys", "apiKey", tc.sens),
				"system_credential_values_wo":         woiAPMap("apiKey", "PLACEHOLDER-api"),
				"system_credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
			})
			checkF118(t, qaAdvErr(a.validate(t, cfg, true)), tc.wantErr, `system_credential_values_wo["apiKey"]`)
		})
	}
}

// A field not targeted by the write-only map may still set is_sensitive =
// false (released behaviour for plaintext fields).
func TestWOIAP_Blue_F118_UntargetedFieldKeepsFalse(t *testing.T) {
	t.Parallel()
	a := newWOIAP(t)
	lt := a.res(t).ValueType().(tftypes.Object).AttributeTypes["credentials"].(tftypes.List)
	ct := lt.ElementType.(tftypes.Object)
	ft := ct.AttributeTypes["credential_fields"].(tftypes.List)
	fe := ft.ElementType.(tftypes.Object)
	plain := woiAPNullObj(fe, map[string]tftypes.Value{
		"key":          tftypes.NewValue(tftypes.String, "region"),
		"value":        tftypes.NewValue(tftypes.String, "us-west-2"),
		"is_sensitive": tftypes.NewValue(tftypes.Bool, false),
	})
	slot := woiAPNullObj(fe, map[string]tftypes.Value{
		"key": tftypes.NewValue(tftypes.String, "secretAccessKey"),
	})
	cr := woiAPNullObj(ct, map[string]tftypes.Value{
		"name":              tftypes.NewValue(tftypes.String, "aws-main"),
		"credential_fields": tftypes.NewValue(ft, []tftypes.Value{plain, slot}),
	})
	cfg := a.config(t, map[string]tftypes.Value{
		"name":                         tftypes.NewValue(tftypes.String, "prov-3043"),
		"credentials":                  tftypes.NewValue(lt, []tftypes.Value{cr}),
		"credential_values_wo":         woiAPMap("aws-main/secretAccessKey", "PLACEHOLDER-sk"),
		"credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
	})
	if e := qaAdvErr(a.validate(t, cfg, true)); e != "" {
		t.Fatalf("untargeted is_sensitive = false rejected: %s", e)
	}
}

func checkF118(t *testing.T, e string, wantErr bool, keyRef string) {
	t.Helper()
	if !wantErr {
		if e != "" {
			t.Fatalf("want no error, got: %s", e)
		}
		return
	}
	if e == "" {
		t.Fatalf("want an is_sensitive = false error, got none")
	}
	for _, want := range []string{keyRef, "is_sensitive = false", "Nothing was sent"} {
		if !strings.Contains(e, want) {
			t.Errorf("error missing %q: %s", want, e)
		}
	}
}
