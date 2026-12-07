package duplocloud

// DUPLOAI-3043 L3 attack round 3 (after eeec0bb, F-112 fix): the literal scrub
// removes a request secret from response text in its raw form and in Go's
// JSON-string escape dialect (encoding/json, lowercase <, '+' and
// non-ASCII left raw). The DuploAI backend is ASP.NET Core: System.Text.Json's
// default JavaScriptEncoder escapes '+', '\'', '`', '<', '>', '&', '"' and
// every non-ASCII rune as \uXXXX with UPPERCASE hex. A backend error that
// quotes the request it received after re-serialising it (plain-text exception
// text, or a JSON problem/message string embedding it) therefore carries the
// secret in a form none of the scrub's variants match: an AWS-style secret
// access key containing '+' or '/' (the common case) or a non-ASCII secret
// leaks to the user-visible apply error and the DUPLO_LOG_HTTP_BODIES trace.
// Driven through the real embedded admin_provider spec on protocol v6; only
// the HTTP server is stubbed.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-log/tflogtest"
)

// woiNetEscape is s as a JSON string body (no quotes) in the escape dialect of
// .NET System.Text.Json's default encoder (JavaScriptEncoder.Default).
func woiNetEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || strings.ContainsRune("\"+'`<>&", r):
			fmt.Fprintf(&b, `\u%04X`, r)
		case r > 0x7e:
			for _, u := range utf16.Encode([]rune{r}) {
				fmt.Fprintf(&b, `\u%04X`, u)
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// woiNetMarshal re-serialises a decoded JSON document the way System.Text.Json
// would (default encoder), keys sorted for determinism.
func woiNetMarshal(v any) string {
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, `"`+woiNetEscape(k)+`":`+woiNetMarshal(t[k]))
		}
		return "{" + strings.Join(parts, ",") + "}"
	case []any:
		parts := make([]string, 0, len(t))
		for _, e := range t {
			parts = append(parts, woiNetMarshal(e))
		}
		return "[" + strings.Join(parts, ",") + "]"
	case string:
		return `"` + woiNetEscape(t) + `"`
	default:
		out, _ := json.Marshal(t)
		return string(out)
	}
}

func TestWOIL3Atk3_DotNetEscapedEchoNeverLeaksSecret(t *testing.T) {
	// Fragments on both sides of the character .NET escapes; neither may
	// survive anywhere the user or the log can see.
	const credHead, credTail = "L3A3NETcredHEAD", "credTAILwJalrXUtnFEMI"
	const sysHead, sysTail = "L3A3NETsysHEAD", "sysTAILclientid"
	secrets := []struct {
		name   string
		cs, ss string
	}{
		{"plus and slash (AWS secret access key shape)", credHead + "+K7MDENG/" + credTail, sysHead + "+bPxRf/" + sysTail},
		{"non-ASCII", credHead + "é" + credTail, sysHead + "ü" + sysTail},
		{"html-sensitive chars (uppercase hex)", credHead + "<&>" + credTail, sysHead + "'`" + sysTail},
	}
	shapes := []struct {
		name  string
		ctype string
		body  func(raw []byte) []byte
	}{
		{"plain-text exception quoting the re-serialised request", "text/plain", func(raw []byte) []byte {
			var doc any
			_ = json.Unmarshal(raw, &doc)
			return []byte("System.ArgumentException: invalid provider payload " + woiNetMarshal(doc))
		}},
		{"json problem whose detail string embeds the re-serialised request", "application/problem+json", func(raw []byte) []byte {
			var doc any
			_ = json.Unmarshal(raw, &doc)
			return []byte(`{"detail":"` + woiNetEscape("invalid provider payload: "+woiNetMarshal(doc)) + `","status":400}`)
		}},
	}
	for _, sc := range secrets {
		for _, sh := range shapes {
			t.Run(sc.name+"/"+sh.name, func(t *testing.T) {
				t.Setenv("DUPLO_LOG_HTTP_BODIES", "1")
				var posted []byte
				a := newWOIRealAPWith(t, func(w http.ResponseWriter, r *http.Request) {
					raw, _ := io.ReadAll(r.Body)
					if r.Method == http.MethodPost {
						posted = raw
					}
					w.Header().Set("Content-Type", sh.ctype)
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write(sh.body(raw))
				})
				var out bytes.Buffer
				a.ctx = tflogtest.RootLogger(context.Background(), &out)
				mapT := tftypes.Map{ElementType: tftypes.String}
				cfgVal := a.obj(map[string]tftypes.Value{
					"name":                                tftypes.NewValue(tftypes.String, "p-net"),
					"type":                                tftypes.NewValue(tftypes.String, "aws"),
					"credentials":                         woiL3aCreds(a, []string{"prod-eu", "secretAccessKey"}),
					"system_credential":                   woiRealSysCred(a, "sys-cred-x", "clientId"),
					"credential_values_wo":                woiStrMap("prod-eu/secretAccessKey", sc.cs),
					"credential_values_wo_version":        tftypes.NewValue(tftypes.Number, 1),
					"system_credential_values_wo":         tftypes.NewValue(mapT, map[string]tftypes.Value{"clientId": tftypes.NewValue(tftypes.String, sc.ss)}),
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
				var sent any
				if json.Unmarshal(posted, &sent) != nil || !strings.Contains(fmt.Sprint(sent), sc.cs) || !strings.Contains(fmt.Sprint(sent), sc.ss) {
					t.Fatalf("fixture: the POST did not carry both injected secrets: %s", posted)
				}
				logged := out.String()
				for _, frag := range []string{credHead, credTail, sysHead, sysTail} {
					if strings.Contains(diags, frag) {
						t.Errorf("secret fragment %q (backend echoed the secret .NET-escaped) reached the user-visible apply error: %s", frag, diags)
					}
					if strings.Contains(logged, frag) {
						t.Errorf("secret fragment %q (backend echoed the secret .NET-escaped) reached the provider log (DUPLO_LOG_HTTP_BODIES=1)", frag)
					}
				}
			})
		}
	}
}

// The literal scrub collects EVERY request value structural redaction blanks,
// including ordinary values under a secret-looking key name (a metadata entry
// "credentialType" = "aws"). It then deletes that value as a substring from
// the whole backend error text, so an unrelated, non-secret word the user
// needs to act on ("provider type aws ...") is rewritten to REDACTED in the
// apply diagnostic. Only values the request actually carries as secrets may be
// scrubbed from free text, and a scrub must not corrupt surrounding words.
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
