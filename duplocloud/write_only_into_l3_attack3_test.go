package duplocloud

// DUPLOAI-3043 L3 attack round 3 (F-114): the provider removes only the exact
// write-only values it injected from backend error text. Neutral words in the
// backend's message, including values of ordinary request fields, are never
// rewritten. Driven through the real embedded admin_provider spec on protocol
// v6; only the HTTP server is stubbed.

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// The backend error carries only neutral text: words that also appear as
// values of ordinary request fields (metadata "credentialType" = "aws",
// "tokenAccount" = "123456789012"). Write-only values are injected in the same
// request, so the value scrub is active; it must still leave every word the
// user needs to act on unchanged.
func TestWOIL3Atk3_ScrubDoesNotCorruptErrorWithNeutralValues(t *testing.T) {
	const backendMsg = "provider type aws is not enabled for account 123456789012; enable aws in settings"
	a := newWOIRealAPWith(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		out, _ := json.Marshal(map[string]any{"message": backendMsg})
		_, _ = w.Write(out)
	})
	mapT := tftypes.Map{ElementType: tftypes.String}
	cfgVal := a.obj(map[string]tftypes.Value{
		"name": tftypes.NewValue(tftypes.String, "p-neutral"),
		"type": tftypes.NewValue(tftypes.String, "aws"),
		"metadata": tftypes.NewValue(mapT, map[string]tftypes.Value{
			"credentialType": tftypes.NewValue(tftypes.String, "aws"),
			"tokenAccount":   tftypes.NewValue(tftypes.String, "123456789012"),
		}),
		"credentials":                         woiL3aCreds(a, []string{"prod-eu", "accessKeyId"}),
		"system_credential":                   woiRealSysCred(a, "sys-cred-x", "clientId"),
		"credential_values_wo":                woiStrMap("prod-eu/accessKeyId", "L3A3-neutral-cred-secret"),
		"credential_values_wo_version":        tftypes.NewValue(tftypes.Number, 1),
		"system_credential_values_wo":         tftypes.NewValue(mapT, map[string]tftypes.Value{"clientId": tftypes.NewValue(tftypes.String, "L3A3-neutral-sys-secret")}),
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
	if !strings.Contains(diags, backendMsg) {
		t.Errorf("the backend's non-secret error text was rewritten; want it to contain %q, got: %s", backendMsg, diags)
	}
}
