package duplocloud

// DUPLOAI-3043 L3 attack round 2 (after 8b74ed3, F-111 fix): the redaction
// added for typed pairs flagged isSensitive=true only works on a body that
// decodes as a JSON document holding the pair as an object. A backend 4xx/5xx
// whose body quotes the request as TEXT (a plain-text/HTML error page, or a
// JSON error whose "message" string embeds the serialized request) bypasses
// it: the non-JSON fallback regex matches field names only, and a JSON string
// value is never parsed. The write-only secret then reaches the user-visible
// apply diagnostic (terminal, CI log) and the DUPLO_LOG_HTTP_BODIES trace.
// Driven through the real embedded admin_provider spec on protocol v6; only
// the HTTP server is stubbed.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-log/tflogtest"
)

func TestWOIL3Atk2_ErrorBodyQuotingRequestNeverLeaksSecret(t *testing.T) {
	cases := []struct {
		name  string
		ctype string
		body  func(raw []byte) []byte
	}{
		{"plain-text error quoting the request", "text/plain", func(raw []byte) []byte {
			return append([]byte("Bad Request: invalid provider payload "), raw...)
		}},
		{"json error whose message string embeds the request", "application/json", func(raw []byte) []byte {
			out, _ := json.Marshal(map[string]any{"message": "invalid provider payload: " + string(raw)})
			return out
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DUPLO_LOG_HTTP_BODIES", "1")
			var posted []byte
			a := newWOIRealAPWith(t, func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				if r.Method == http.MethodPost {
					posted = raw
				}
				w.Header().Set("Content-Type", tc.ctype)
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write(tc.body(raw))
			})
			var out bytes.Buffer
			a.ctx = tflogtest.RootLogger(context.Background(), &out)
			const cs, ss = "L3A2-ERR-cred-AKIAEXAMPLE", "L3A2-ERR-sys-clientid"
			mapT := tftypes.Map{ElementType: tftypes.String}
			cfgVal := a.obj(map[string]tftypes.Value{
				"name":                                tftypes.NewValue(tftypes.String, "p-err"),
				"type":                                tftypes.NewValue(tftypes.String, "aws"),
				"credentials":                         woiL3aCreds(a, []string{"prod-eu", "accessKeyId"}),
				"system_credential":                   woiRealSysCred(a, "sys-cred-x", "clientId"),
				"credential_values_wo":                woiStrMap("prod-eu/accessKeyId", cs),
				"credential_values_wo_version":        tftypes.NewValue(tftypes.Number, 1),
				"system_credential_values_wo":         tftypes.NewValue(mapT, map[string]tftypes.Value{"clientId": tftypes.NewValue(tftypes.String, ss)}),
				"system_credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
			})
			cfg := a.dv(cfgVal)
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
			if !strings.Contains(string(posted), cs) || !strings.Contains(string(posted), ss) {
				t.Fatalf("fixture: the POST did not carry both injected secrets: %s", posted)
			}
			logged := out.String()
			for _, s := range []string{cs, ss} {
				if strings.Contains(diags, s) {
					t.Errorf("write-only secret %q reached the user-visible apply error: %s", s, diags)
				}
				if strings.Contains(logged, s) {
					t.Errorf("write-only secret %q reached the provider log (DUPLO_LOG_HTTP_BODIES=1) via the error body", s)
				}
			}
		})
	}
}
