package duplocloud

// DUPLOAI-3043 L3 attack round 5 (after fc2584b, F-115 fix): sensitiveBodyPaths
// now emits the body path of EVERY spec-sensitive leaf, and requestSecretLiterals
// scrubs the values found at those paths from response text the backend quotes
// back. But redactPath only blanks a STRING at the path's end. A spec-sensitive
// attribute of collection type (k8s_secret string_data / data, map(string)
// sensitive at spec.k8sResource.stringData / spec.k8sResource.data) ends at a
// JSON object, so nothing is blanked, nothing is collected, and the plaintext
// secret values reach the request-body log and the user-visible apply error
// whenever the backend echoes the request (secret map keys deliberately avoid
// the field-name heuristic: "DB_PW", "SIGNING_MATERIAL"). Driven through the real embedded
// k8s_secret spec's endpoint (BuildEndpoint -> SensitivePaths) and the real
// duplosdk client; only the HTTP server is stubbed.

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/duplocloud/terraform-provider-duploai/duplosdk"
	"github.com/hashicorp/terraform-plugin-log/tflogtest"
)

func TestWOIL3Atk5_SensitiveMapAttributeValuesNeverLeakFromEcho(t *testing.T) {
	specs, err := loadResourceSpecs()
	if err != nil {
		t.Fatal(err)
	}
	var spec *ResourceSpec
	for i := range specs {
		if specs[i].Name == "k8s_secret" {
			spec = &specs[i]
		}
	}
	if spec == nil {
		t.Fatal("k8s_secret spec not embedded")
	}
	ep, err := spec.BuildEndpoint()
	if err != nil {
		t.Fatal(err)
	}
	const plain = "L3A5plainPW-q7Zr9Vt2"
	const b64 = "TDNBNWI2NFNFQ1JFVHE4Wm4="
	for _, ec := range []struct {
		name, ctype string
		body        func(raw []byte) []byte
	}{
		{"plain-text exception quoting the raw request", "text/plain", func(raw []byte) []byte {
			return append([]byte("System.ArgumentException: invalid secret payload "), raw...)
		}},
		{"json problem whose detail string embeds the request", "application/problem+json", func(raw []byte) []byte {
			return []byte(`{"detail":"invalid secret payload: ` + woiNetEscape(string(raw)) + `","status":400}`)
		}},
	} {
		t.Run(ec.name, func(t *testing.T) {
			t.Setenv("DUPLO_LOG_HTTP_BODIES", "1")
			var posted []byte
			hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				posted = raw
				w.Header().Set("Content-Type", ec.ctype)
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write(ec.body(raw))
			}))
			defer hs.Close()
			client, err := duplosdk.NewClient(hs.URL+"/ctx/", "tok", false, 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			ctx := tflogtest.RootLogger(context.Background(), &out)
			res := duplosdk.NewRESTResource[map[string]any](client, ep, map[string]string{"workspace_id": "ws-l3a5"}, nil).WithContext(ctx)
			body := map[string]any{
				"name": "db-creds",
				"spec": map[string]any{"k8sResource": map[string]any{
					"stringData": map[string]any{"DB_PW": plain},
					"data":       map[string]any{"SIGNING_MATERIAL": b64},
				}},
			}
			_, cerr := res.Create(&body)
			if cerr == nil {
				t.Fatal("fixture: create should fail with the backend's 400")
			}
			if !strings.Contains(string(posted), plain) || !strings.Contains(string(posted), b64) {
				t.Fatalf("fixture: POST did not carry the secret values: %s", posted)
			}
			for _, s := range []struct{ attr, v string }{{"string_data", plain}, {"data", b64}} {
				if strings.Contains(cerr.Error(), s.v) {
					t.Errorf("spec-sensitive map(string) %s value reached the user-visible error via the backend's request echo: %s", s.attr, cerr.Error())
				}
				if strings.Contains(out.String(), s.v) {
					t.Errorf("spec-sensitive map(string) %s value reached the provider log (DUPLO_LOG_HTTP_BODIES=1)", s.attr)
				}
			}
		})
	}
}
