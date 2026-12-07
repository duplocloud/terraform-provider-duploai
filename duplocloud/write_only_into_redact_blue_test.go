package duplocloud

// DUPLOAI-3043 Blue coverage for the PUT use sites of the injected-value
// redaction (F-112 covers the create POST): the updateAfterCreate follow-up
// PUT and an in-place Update both send under a context carrying the values
// they injected, so a 4xx quoting the PUT body back never shows them.

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/duplocloud/terraform-provider-duploai/duplosdk"
)

// woi3FailPuts points h's client at a server that answers every PUT with a 400
// quoting the request body and the given raw values as plain text; other
// methods go to h's recording backend.
func woi3FailPuts(t *testing.T, h *woi3, quoted ...string) {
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

func woi3ErrText(d diag.Diagnostics) string {
	var b strings.Builder
	for _, e := range d.Errors() {
		b.WriteString(e.Summary() + ": " + e.Detail() + "\n")
	}
	return b.String()
}

func woi3WantRedactedErr(t *testing.T, errText string, secrets ...string) {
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

func TestWOI3Blue_UpdateAfterCreatePutErrorRedactsInjected(t *testing.T) {
	t.Parallel()
	const sec = "UAC-put-s3cr3t+/<x>"
	h := newWOI3Fixture(t, map[string]any{"updateAfterCreate": true}, nil)
	woi3FailPuts(t, h, sec)
	d := h.create(h.obj(map[string]tftypes.Value{
		"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
		"credential_values_wo":         woi3Map("default/secret_key", sec),
		"credential_values_wo_version": woi3Num(1),
	}))
	woi3WantRedactedErr(t, woi3ErrText(d), sec, "UAC-put-s3cr3t")
}

func TestWOI3Blue_UpdatePutErrorRedactsInjected(t *testing.T) {
	t.Parallel()
	const old, sec = "UPD-old-s3cr3t", "UPD-new-s3cr3t+/<x>"
	h := newWOI3Fixture(t, nil, nil)
	cfg := func(v string, ver int) tftypes.Value {
		return h.obj(map[string]tftypes.Value{
			"credentials":                  h.creds(woi3C{name: "default", fields: []woi3F{{key: "secret_key"}}}),
			"credential_values_wo":         woi3Map("default/secret_key", v),
			"credential_values_wo_version": woi3Num(ver),
		})
	}
	prior, d := h.createState(cfg(old, 1))
	if d.HasError() {
		t.Fatalf("create: %v", d)
	}
	woi3FailPuts(t, h, sec)
	woi3WantRedactedErr(t, woi3ErrText(h.update(prior, cfg(sec, 2))), sec, "UPD-new-s3cr3t")
}
