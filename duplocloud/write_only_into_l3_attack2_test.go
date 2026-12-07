package duplocloud

// DUPLOAI-3043 L3 attack round 2 (F-112): a backend 4xx whose body quotes
// the injected write-only values back, as plain text or inside a JSON string,
// must not show them in the user-visible apply error or the
// DUPLO_LOG_HTTP_BODIES trace. The provider knows the exact values it injected
// and replaces them, raw and in Go's JSON-escaped form. Driven through the real
// embedded admin_provider spec on protocol v6; only the HTTP server is stubbed.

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
	// cs carries characters Go's encoding/json escapes, so the request body
	// (and a backend quoting it verbatim) holds its escaped form.
	const cs, ss = `L3A2-ERR-cred-AKIA+ab/c<d>&"q`, "L3A2-ERR-sys-clientid"
	cases := []struct {
		name  string
		ctype string
		body  func(raw []byte) []byte
	}{
		{"plain-text error quoting the request", "text/plain", func(raw []byte) []byte {
			return append([]byte("Bad Request: invalid provider payload "), raw...)
		}},
		{"plain-text error quoting the raw values", "text/plain", func([]byte) []byte {
			return []byte("Bad Request: accessKeyId " + cs + " and clientId " + ss + " rejected")
		}},
		{"json error whose message string quotes the values", "application/json", func([]byte) []byte {
			out, _ := json.Marshal(map[string]any{"message": "accessKeyId " + cs + " and clientId " + ss + " rejected"})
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
			csEsc, _ := json.Marshal(cs)
			if !strings.Contains(string(posted), string(csEsc)) || !strings.Contains(string(posted), ss) {
				t.Fatalf("fixture: the POST did not carry both injected secrets: %s", posted)
			}
			logged := out.String()
			// The tflog sink JSON-encodes each message, so the log is checked for
			// prefixes free of escapable characters.
			for _, s := range []string{cs, string(csEsc[1 : len(csEsc)-1]), "L3A2-ERR-cred", ss} {
				if strings.Contains(diags, s) {
					t.Errorf("write-only secret %q reached the user-visible apply error: %s", s, diags)
				}
			}
			for _, s := range []string{"L3A2-ERR-cred", ss} {
				if strings.Contains(logged, s) {
					t.Errorf("write-only secret %q reached the provider log (DUPLO_LOG_HTTP_BODIES=1) via the error body", s)
				}
			}
			if !strings.Contains(diags, "rejected") && !strings.Contains(diags, "invalid provider payload") {
				t.Errorf("the backend's non-secret error text was lost: %s", diags)
			}
		})
	}
}
