package duplocloud

// DUPLOAI-3043 L3 attack round 4 (after 253d0e3, F-113/F-114 fix): the free-text
// scrub now collects only values "the request or the spec declares secret".
// The admin_provider spec declares credentials[].credential_fields[].value and
// system_credential.credential_fields[].value `sensitive: true`, but the
// engine's SensitivePaths only carry TOP-LEVEL sensitive attributes, so these
// nested spec-declared secrets reach the scrub only when the typed pair's key
// happens to look secret AND the pair is not flagged isSensitive:false. A
// backend 400 that quotes the request back as text therefore leaks the value of
// a spec-sensitive credential field whose key is not on the name list (a GCP
// "serviceAccountKey", an "accessKeyId") or that the user flagged
// is_sensitive = false (which, since 253d0e3, also turns OFF the scrub of a
// "clientSecret"). Driven through the real embedded admin_provider spec on
// protocol v6; only the HTTP server is stubbed.

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-log/tflogtest"
)

// woiL3a4Field is one credential_fields element {key, value, is_sensitive}.
type woiL3a4Field struct {
	key, value string
	sens       *bool
}

func woiL3a4Fields(ft tftypes.List, fields []woiL3a4Field) tftypes.Value {
	fet := ft.ElementType.(tftypes.Object)
	var out []tftypes.Value
	for _, f := range fields {
		fv := map[string]tftypes.Value{}
		for n, at := range fet.AttributeTypes {
			fv[n] = tftypes.NewValue(at, nil)
		}
		fv["key"] = tftypes.NewValue(tftypes.String, f.key)
		fv["value"] = tftypes.NewValue(tftypes.String, f.value)
		if f.sens != nil {
			fv["is_sensitive"] = tftypes.NewValue(tftypes.Bool, *f.sens)
		}
		out = append(out, tftypes.NewValue(fet, fv))
	}
	return tftypes.NewValue(ft, out)
}

func TestWOIL3Atk4_SpecSensitiveNestedValueNeverLeaksFromEcho(t *testing.T) {
	no := false
	cases := []struct {
		name  string
		field woiL3a4Field
	}{
		{"key not on the secret-name list, is_sensitive unset",
			woiL3a4Field{"serviceAccountKey", "L3A4gcpKEYxq9Zr7Vt2Wm", nil}},
		{"secret-named key flagged is_sensitive = false",
			woiL3a4Field{"clientSecret", "L3A4clientSECRETpL4nK8", &no}},
	}
	echoes := []struct {
		name  string
		ctype string
		body  func(raw []byte) []byte
	}{
		{"plain-text exception quoting the raw request", "text/plain", func(raw []byte) []byte {
			return append([]byte("System.ArgumentException: invalid provider payload "), raw...)
		}},
		{"json problem whose detail string embeds the request", "application/problem+json", func(raw []byte) []byte {
			return []byte(`{"detail":"invalid provider payload: ` + woiNetEscape(string(raw)) + `","status":400}`)
		}},
	}
	for _, tc := range cases {
		for _, ec := range echoes {
			for _, where := range []string{"credentials", "system_credential"} {
				t.Run(tc.name+"/"+ec.name+"/"+where, func(t *testing.T) {
					t.Setenv("DUPLO_LOG_HTTP_BODIES", "1")
					var posted []byte
					a := newWOIRealAPWith(t, func(w http.ResponseWriter, r *http.Request) {
						raw, _ := io.ReadAll(r.Body)
						if r.Method == http.MethodPost {
							posted = raw
						}
						w.Header().Set("Content-Type", ec.ctype)
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write(ec.body(raw))
					})
					var out bytes.Buffer
					a.ctx = tflogtest.RootLogger(context.Background(), &out)
					set := map[string]tftypes.Value{
						"name": tftypes.NewValue(tftypes.String, "p-gcp"),
						"type": tftypes.NewValue(tftypes.String, "gcp"),
					}
					if where == "credentials" {
						lt := a.typ().AttributeTypes["credentials"].(tftypes.List)
						et := lt.ElementType.(tftypes.Object)
						ev := map[string]tftypes.Value{}
						for n, at := range et.AttributeTypes {
							ev[n] = tftypes.NewValue(at, nil)
						}
						ev["name"] = tftypes.NewValue(tftypes.String, "prod-gcp")
						ev["credential_fields"] = woiL3a4Fields(et.AttributeTypes["credential_fields"].(tftypes.List), []woiL3a4Field{tc.field})
						set["credentials"] = tftypes.NewValue(lt, []tftypes.Value{tftypes.NewValue(et, ev)})
					} else {
						ot := a.typ().AttributeTypes["system_credential"].(tftypes.Object)
						ov := map[string]tftypes.Value{}
						for n, at := range ot.AttributeTypes {
							ov[n] = tftypes.NewValue(at, nil)
						}
						ov["name"] = tftypes.NewValue(tftypes.String, "sys-gcp")
						ov["credential_fields"] = woiL3a4Fields(ot.AttributeTypes["credential_fields"].(tftypes.List), []woiL3a4Field{tc.field})
						set["system_credential"] = tftypes.NewValue(ot, ov)
					}
					cfg := a.dv(a.obj(set))
					prior := a.dv(tftypes.NewValue(a.typ(), nil))
					pr, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{
						TypeName: woiAPType, PriorState: prior, ProposedNewState: cfg, Config: cfg,
					})
					if err != nil {
						t.Fatal(err)
					}
					if e := qaAdvErr(pr.Diagnostics); e != "" {
						t.Fatalf("plan: %s", e)
					}
					ar, err := a.srv.ApplyResourceChange(a.ctx, &tfprotov6.ApplyResourceChangeRequest{
						TypeName: woiAPType, PriorState: prior, PlannedState: pr.PlannedState, Config: cfg, PlannedPrivate: pr.PlannedPrivate,
					})
					if err != nil {
						t.Fatal(err)
					}
					diags := qaAdvErr(ar.Diagnostics)
					if !strings.Contains(diags, "400") {
						t.Fatalf("fixture: apply should fail with the backend's 400; diags: %q", diags)
					}
					if !strings.Contains(string(posted), tc.field.value) {
						t.Fatalf("fixture: the POST did not carry the credential value: %s", posted)
					}
					if strings.Contains(diags, tc.field.value) {
						t.Errorf("spec-sensitive credential_fields.value (key %q) reached the user-visible apply error via the backend's request echo: %s", tc.field.key, diags)
					}
					if strings.Contains(out.String(), tc.field.value) {
						t.Errorf("spec-sensitive credential_fields.value (key %q) reached the provider log (DUPLO_LOG_HTTP_BODIES=1)", tc.field.key)
					}
				})
			}
		}
	}
}
