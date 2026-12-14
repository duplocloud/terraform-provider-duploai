package duplocloud

// Masking of injected write-only values in logged bodies and in error
// text the backend quotes back.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-log/tflogtest"

	"github.com/duplocloud/terraform-provider-duploai/duplosdk"
)

// woiFailPuts points h's client at a server that answers every PUT with a 400
// quoting the request body and the given raw values as plain text; other
// methods go to h's recording backend.
func woiFailPuts(t *testing.T, h *woiEngine, quoted ...string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
		if rq.Method != http.MethodPut {
			h.handle(w, rq)
			return
		}
		raw, _ := io.ReadAll(rq.Body)
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("bad update " + strings.Join(quoted, " ") + " body " + string(raw)))
	}))
	t.Cleanup(srv.Close)
	c, err := duplosdk.NewClient(srv.URL+"/ctx/", "tok", false, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	h.r.Client = c
}

func woiErrText(d diag.Diagnostics) string {
	var b strings.Builder
	for _, e := range d.Errors() {
		b.WriteString(e.Summary() + ": " + e.Detail() + "\n")
	}
	return b.String()
}

func woiWantRedactedErr(t *testing.T, errText string, secrets ...string) {
	t.Helper()
	if !strings.Contains(errText, "400") || !strings.Contains(errText, "bad update") {
		t.Fatalf("fixture: want the backend's PUT 400; got: %s", errText)
	}
	for _, s := range secrets {
		if strings.Contains(errText, s) {
			t.Errorf("injected secret %q reached the error: %s", s, errText)
		}
	}
	if !strings.Contains(errText, "REDACTED") {
		t.Errorf("want the injected values replaced by REDACTED: %s", errText)
	}
}

// With DUPLO_LOG_HTTP_BODIES=1 the provider logs request bodies.
// A secret supplied through the write-only map lands in a typed
// {"key": ..., "value": ...} field that the engine itself marks isSensitive.
// The log must not carry it, whatever the field key is called. "accessKeyId"
// is the field example the admin_provider docs give, and "clientId" is a
// common system field; neither key name contains a secret word.
func TestWriteOnlyInto_Redact_BodyLogHidesInjectedValues(t *testing.T) {
	t.Setenv("DUPLO_LOG_HTTP_BODIES", "1")
	be := &woiEchoBackend{}
	a := newWOIAdminProviderServer(t, be)
	var out bytes.Buffer
	a.ctx = tflogtest.RootLogger(context.Background(), &out)
	const cs, ss = "WO-LOG-cred-AKIAEXAMPLE", "WO-LOG-sys-clientid"
	mapT := tftypes.Map{ElementType: tftypes.String}
	cfgVal := a.obj(map[string]tftypes.Value{
		"name":                                tftypes.NewValue(tftypes.String, "p-log"),
		"type":                                tftypes.NewValue(tftypes.String, "aws"),
		"credentials":                         woiCredsWithKeys(a, []string{"prod-eu", "accessKeyId"}),
		"system_credential":                   a.woiSysCred("sys-cred-x", "clientId"),
		"credential_values_wo":                woiStrMap("prod-eu/accessKeyId", cs),
		"credential_values_wo_version":        tftypes.NewValue(tftypes.Number, 1),
		"system_credential_values_wo":         tftypes.NewValue(mapT, map[string]tftypes.Value{"clientId": tftypes.NewValue(tftypes.String, ss)}),
		"system_credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
	})
	_, _ = woiPlanApplyNoLeak(t, a, a.dv(tftypes.NewValue(a.typ(), nil)), nil, cfgVal, cs, ss)
	if lg := be.log(); len(lg) == 0 || !strings.Contains(lg[0], cs) {
		t.Fatalf("fixture: the POST did not carry the injected secret: %v", lg)
	}
	logged := out.String()
	if !strings.Contains(logged, "duplo-request-body") {
		t.Fatalf("body logging did not run; log:\n%s", logged)
	}
	for _, s := range []string{cs, ss} {
		if strings.Contains(logged, s) {
			t.Errorf("write-only secret %q reached the provider log in clear text (DUPLO_LOG_HTTP_BODIES=1); "+
				"redaction keys on the field name only, not on isSensitive or the write-only target", s)
		}
	}
}

func TestWriteOnlyInto_Redact_ErrorQuotingValuesHidesThem(t *testing.T) {
	// cs carries characters Go's encoding/json escapes, so the request body
	// (and a backend quoting it verbatim) holds its escaped form.
	const cs, ss = `WO-ERR-cred-AKIA+ab/c<d>&"q`, "WO-ERR-sys-clientid"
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
			a := newWOIAdminProviderServerWith(t, func(w http.ResponseWriter, r *http.Request) {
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
				"credentials":                         woiCredsWithKeys(a, []string{"prod-eu", "accessKeyId"}),
				"system_credential":                   a.woiSysCred("sys-cred-x", "clientId"),
				"credential_values_wo":                woiStrMap("prod-eu/accessKeyId", cs),
				"credential_values_wo_version":        tftypes.NewValue(tftypes.Number, 1),
				"system_credential_values_wo":         tftypes.NewValue(mapT, map[string]tftypes.Value{"clientId": tftypes.NewValue(tftypes.String, ss)}),
				"system_credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
			})
			cfg := a.dv(cfgVal)
			prior := a.dv(tftypes.NewValue(a.typ(), nil))
			pr, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{
				TypeName: woiAdminProviderType, PriorState: prior, ProposedNewState: cfg, Config: cfg,
			})
			if err != nil {
				t.Fatal(err)
			}
			if e := qaAdvErr(pr.Diagnostics); e != "" {
				t.Fatalf("plan: %s", e)
			}
			ar, err := a.srv.ApplyResourceChange(a.ctx, &tfprotov6.ApplyResourceChangeRequest{
				TypeName: woiAdminProviderType, PriorState: prior, PlannedState: pr.PlannedState, Config: cfg, PlannedPrivate: pr.PlannedPrivate,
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
			for _, s := range []string{cs, string(csEsc[1 : len(csEsc)-1]), "WO-ERR-cred", ss} {
				if strings.Contains(diags, s) {
					t.Errorf("write-only secret %q reached the user-visible apply error: %s", s, diags)
				}
			}
			for _, s := range []string{"WO-ERR-cred", ss} {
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

// The backend error carries only neutral text: words that also appear as
// values of ordinary request fields (metadata "credentialType" = "aws",
// "tokenAccount" = "123456789012"). Write-only values are injected in the same
// request, so the value scrub is active; it must still leave every word the
// user needs to act on unchanged.
func TestWriteOnlyInto_Redact_NeutralErrorTextUnchanged(t *testing.T) {
	const backendMsg = "provider type aws is not enabled for account 123456789012; enable aws in settings"
	a := newWOIAdminProviderServerWith(t, func(w http.ResponseWriter, r *http.Request) {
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
		"credentials":                         woiCredsWithKeys(a, []string{"prod-eu", "accessKeyId"}),
		"system_credential":                   a.woiSysCred("sys-cred-x", "clientId"),
		"credential_values_wo":                woiStrMap("prod-eu/accessKeyId", "WO-neutral-cred-secret"),
		"credential_values_wo_version":        tftypes.NewValue(tftypes.Number, 1),
		"system_credential_values_wo":         tftypes.NewValue(mapT, map[string]tftypes.Value{"clientId": tftypes.NewValue(tftypes.String, "WO-neutral-sys-secret")}),
		"system_credential_values_wo_version": tftypes.NewValue(tftypes.Number, 1),
	})
	cfg := a.dv(cfgVal)
	prior := a.dv(tftypes.NewValue(a.typ(), nil))
	pr, err := a.srv.PlanResourceChange(a.ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName: woiAdminProviderType, PriorState: prior, ProposedNewState: cfg, Config: cfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := qaAdvErr(pr.Diagnostics); e != "" {
		t.Fatalf("plan: %s", e)
	}
	ar, err := a.srv.ApplyResourceChange(a.ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName: woiAdminProviderType, PriorState: prior, PlannedState: pr.PlannedState, Config: cfg, PlannedPrivate: pr.PlannedPrivate,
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

func TestWriteOnlyInto_Redact_UpdateAfterCreatePutError(t *testing.T) {
	t.Parallel()
	const sec = "UAC-put-s3cr3t+/<x>"
	h := newWOIEngineFixture(t, map[string]any{"updateAfterCreate": true}, nil)
	woiFailPuts(t, h, sec)
	d := h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}}}),
		"credential_values_wo":         woiStrMap("default/secret_key", sec),
		"credential_values_wo_version": woiNum(1),
	}))
	woiWantRedactedErr(t, woiErrText(d), sec, "UAC-put-s3cr3t")
}

func TestWriteOnlyInto_Redact_UpdatePutError(t *testing.T) {
	t.Parallel()
	const old, sec = "UPD-old-s3cr3t", "UPD-new-s3cr3t+/<x>"
	h := newWOIEngineFixture(t, nil, nil)
	cfg := func(v string, ver int) tftypes.Value {
		return h.obj(map[string]tftypes.Value{
			"credentials":                  h.creds(woiCred{name: "default", fields: []woiField{{key: "secret_key"}}}),
			"credential_values_wo":         woiStrMap("default/secret_key", v),
			"credential_values_wo_version": woiNum(ver),
		})
	}
	prior, d := h.createState(cfg(old, 1))
	if d.HasError() {
		t.Fatalf("create: %v", d)
	}
	woiFailPuts(t, h, sec)
	woiWantRedactedErr(t, woiErrText(h.update(prior, cfg(sec, 2))), sec, "UPD-new-s3cr3t")
}
