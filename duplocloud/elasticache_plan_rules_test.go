package duplocloud

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// DUPLOAI-5638: plan-time rules of the shipped elasticache spec. Drives the real
// provider server's ValidateResourceConfig, so attribute validators, requiredIf,
// conflictsWith and invalidWhen are all exercised exactly as terraform plan does.

const elcRes = "duploai_elasticache"

type elcH struct {
	t *testing.T
	h *qaAdvHarness
}

func newElcH(t *testing.T) *elcH {
	return &elcH{t: t, h: newQAAdvHarness(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })}
}

func elcStr(s string) tftypes.Value { return tftypes.NewValue(tftypes.String, s) }
func elcNum(n int64) tftypes.Value  { return tftypes.NewValue(tftypes.Number, n) }
func elcBool(b bool) tftypes.Value  { return tftypes.NewValue(tftypes.Bool, b) }

// base returns a config that is valid for the engine before any new rule applies.
func (e *elcH) base(engine, node string) map[string]tftypes.Value {
	set := map[string]tftypes.Value{
		"workspace_id": elcStr("ws1"), "name": elcStr("cache-one"),
		"resource_group_id": elcStr("rg1"), "environment_id": elcStr("env1"),
		"engine": elcStr(engine), "cache_node_type": elcStr(node), "engine_version": elcStr("7.1"),
	}
	if engine == "Memcached" {
		set["num_cache_nodes"] = elcNum(2)
	} else {
		set["num_cache_clusters"] = elcNum(2)
	}
	return set
}

func (e *elcH) with(set map[string]tftypes.Value, kv ...any) map[string]tftypes.Value {
	out := map[string]tftypes.Value{}
	for k, v := range set {
		out[k] = v
	}
	for i := 0; i < len(kv); i += 2 {
		k := kv[i].(string)
		if kv[i+1] == nil {
			delete(out, k)
		} else {
			out[k] = kv[i+1].(tftypes.Value)
		}
	}
	return out
}

// errs returns "<attribute path>: <detail>" for every error the validate call yields.
func (e *elcH) errs(set map[string]tftypes.Value) []string {
	e.t.Helper()
	cfg := e.h.dv(elcRes, e.h.obj(elcRes, set))
	vr, err := e.h.server.ValidateResourceConfig(e.h.ctx, &tfprotov6.ValidateResourceConfigRequest{TypeName: elcRes, Config: cfg,
		ClientCapabilities: &tfprotov6.ValidateResourceConfigClientCapabilities{WriteOnlyAttributesAllowed: true}})
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, d := range vr.Diagnostics {
		if d.Severity != tfprotov6.DiagnosticSeverityError {
			continue
		}
		at := ""
		if d.Attribute != nil {
			at = d.Attribute.String()
		}
		out = append(out, at+": "+d.Summary+" "+d.Detail)
	}
	return out
}

func (e *elcH) wantOK(name string, set map[string]tftypes.Value) {
	e.t.Helper()
	if got := e.errs(set); len(got) != 0 {
		e.t.Errorf("%s: expected no error, got %v", name, got)
	}
}

// wantErrOn requires an error located on the named attribute. A non-empty frag must
// also appear in the message.
func (e *elcH) wantErrOn(name string, set map[string]tftypes.Value, attr, frag string) {
	e.t.Helper()
	for _, g := range e.errs(set) {
		if strings.HasPrefix(g, fmt.Sprintf("AttributeName(%q)", attr)) && strings.Contains(g, frag) {
			return
		}
	}
	e.t.Errorf("%s: expected an error on %q mentioning %q, got %v", name, attr, frag, e.errs(set))
}

func TestElasticachePlanRules_BaselinesAreValid(t *testing.T) {
	e := newElcH(t)
	e.wantOK("redis", e.base("Redis", "cache.t3.micro"))
	e.wantOK("valkey", e.base("Valkey", "cache.r8gd.xlarge"))
	e.wantOK("memcached", e.base("Memcached", "cache.t4g.micro"))
	e.wantOK("redis sharded", e.with(e.base("Redis", "cache.r7g.large"), "num_cache_clusters", nil,
		"cluster_mode", elcStr("Enabled"), "num_node_groups", elcNum(2), "replicas_per_node_group", elcNum(1)))
}

func TestElasticachePlanRules_AuthTokenNeedsTransitEncryption(t *testing.T) {
	e := newElcH(t)
	r := e.base("Redis", "cache.m7g.large")
	for _, f := range []string{"auth_token", "auth_token_wo"} {
		extra := []any{f, elcStr("s3cret-token-value-1234")}
		if f == "auth_token_wo" {
			extra = append(extra, "auth_token_wo_version", elcNum(1))
		}
		e.wantErrOn(f+" with transit false", e.with(r, append(extra, "transit_encryption_enabled", elcBool(false))...), f, "transit_encryption_enabled")
		e.wantOK(f+" with transit true", e.with(r, append(extra, "transit_encryption_enabled", elcBool(true))...))
		e.wantOK(f+" with transit unset", e.with(r, extra...))
		e.wantOK(f+" with transit unknown", e.with(r, append(extra, "transit_encryption_enabled", tftypes.NewValue(tftypes.Bool, tftypes.UnknownValue))...))
		unk := e.with(r, f, tftypes.NewValue(tftypes.String, tftypes.UnknownValue), "transit_encryption_enabled", elcBool(false))
		if f == "auth_token_wo" {
			unk = e.with(unk, "auth_token_wo_version", elcNum(1))
		}
		e.wantOK(f+" unknown token, transit false", unk)
	}
	e.wantOK("no token, transit false", e.with(r, "transit_encryption_enabled", elcBool(false)))
	e.wantOK("empty token, transit false", e.with(r, "auth_token", elcStr(""), "transit_encryption_enabled", elcBool(false)))
}

func TestElasticachePlanRules_MemcachedRejectsRedisOnlyFields(t *testing.T) {
	e := newElcH(t)
	objList := func(attr string) tftypes.Value {
		ty := e.h.resType(elcRes).AttributeTypes[attr].(tftypes.List)
		elem := ty.ElementType.(tftypes.Object)
		m := map[string]tftypes.Value{}
		for n, at := range elem.AttributeTypes {
			m[n] = tftypes.NewValue(at, nil)
		}
		return tftypes.NewValue(ty, []tftypes.Value{tftypes.NewValue(elem, m)})
	}
	fields := map[string]tftypes.Value{
		"cluster_mode":                elcStr("Enabled"),
		"num_cache_clusters":          elcNum(2),
		"num_node_groups":             elcNum(2),
		"replicas_per_node_group":     elcNum(1),
		"node_group_configuration":    objList("node_group_configuration"),
		"auth_token":                  elcStr("s3cret-token-value-1234"),
		"auth_token_wo":               elcStr("s3cret-token-value-1234"),
		"log_delivery_configurations": objList("log_delivery_configurations"),
	}
	for f, v := range fields {
		mem := e.with(e.base("Memcached", "cache.m5.large"), f, v)
		if f == "auth_token_wo" {
			mem = e.with(mem, "auth_token_wo_version", elcNum(1))
		}
		e.wantErrOn("memcached + "+f, mem, f, "Memcached")
		// the same field on Redis / Valkey must not be rejected by the Memcached rule
		for _, eng := range []string{"Redis", "Valkey"} {
			rb := e.with(e.base(eng, "cache.m7g.large"), f, v)
			if f == "cluster_mode" { // Enabled needs shard fields instead of num_cache_clusters
				rb = e.with(rb, "num_cache_clusters", nil, "num_node_groups", elcNum(2), "replicas_per_node_group", elcNum(1))
			}
			for _, g := range e.errs(rb) {
				if strings.Contains(g, "Memcached") {
					t.Errorf("%s + %s: Memcached rule must not fire: %s", eng, f, g)
				}
			}
		}
		for _, st := range []tftypes.Value{
			tftypes.NewValue(v.Type(), tftypes.UnknownValue),
		} {
			um := e.with(e.base("Memcached", "cache.m5.large"), f, st)
			if f == "auth_token_wo" {
				um = e.with(um, "auth_token_wo_version", elcNum(1))
			}
			e.wantOK("memcached + unknown "+f, um)
		}
	}
	// engine unknown / null never trips an engine rule
	for _, f := range []string{"num_node_groups", "replicas_per_node_group"} {
		unk := e.with(e.base("Redis", "cache.m5.large"), "engine", tftypes.NewValue(tftypes.String, tftypes.UnknownValue), f, elcNum(1))
		for _, g := range e.errs(unk) {
			if strings.Contains(g, "Memcached") || strings.Contains(g, "family") {
				t.Errorf("unknown engine + %s: %s", f, g)
			}
		}
	}
	// cluster_mode left at its default "Disabled" must not count as set on Memcached
	e.wantOK("memcached, cluster_mode unset (default)", e.base("Memcached", "cache.m5.large"))
}

func TestElasticachePlanRules_ClusterModeEnabledRejectsNumCacheClusters(t *testing.T) {
	e := newElcH(t)
	sharded := e.with(e.base("Redis", "cache.r7g.large"), "num_cache_clusters", nil, "cluster_mode", elcStr("Enabled"),
		"num_node_groups", elcNum(2), "replicas_per_node_group", elcNum(1))
	e.wantOK("enabled without num_cache_clusters", sharded)
	e.wantErrOn("enabled + num_cache_clusters", e.with(sharded, "num_cache_clusters", elcNum(2)), "num_cache_clusters", "cluster_mode")
	e.wantOK("disabled + num_cache_clusters", e.with(e.base("Redis", "cache.r7g.large"), "cluster_mode", elcStr("Disabled")))
	e.wantOK("enabled unknown + num_cache_clusters", e.with(sharded, "num_cache_clusters", elcNum(2),
		"cluster_mode", tftypes.NewValue(tftypes.String, tftypes.UnknownValue)))
}

func TestElasticachePlanRules_DataTiering(t *testing.T) {
	e := newElcH(t)
	on := elcBool(true)
	e.wantErrOn("tiering + t3", e.with(e.base("Redis", "cache.t3.micro"), "data_tiering_enabled", on), "data_tiering_enabled", "")
	for _, n := range []string{"cache.r6gd.xlarge", "cache.r7gd.xlarge", "cache.r8gd.xlarge", "cache.r9gd.xlarge"} {
		e.wantOK("valkey tiering + "+n, e.with(e.base("Valkey", n), "data_tiering_enabled", on))
	}
	e.wantOK("redis tiering + r6gd", e.with(e.base("Redis", "cache.r6gd.xlarge"), "data_tiering_enabled", on))
	e.wantErrOn("memcached + tiering", e.with(e.base("Memcached", "cache.m5.large"), "data_tiering_enabled", on), "data_tiering_enabled", "")
	// cache_node_type is required, so null reports only the required error, never a tiering one
	for _, g := range e.errs(e.with(e.base("Redis", "x"), "cache_node_type", nil, "data_tiering_enabled", on)) {
		if strings.Contains(g, "data_tiering") || strings.Contains(g, "tiering") {
			t.Errorf("tiering + null node type: %s", g)
		}
	}
	e.wantOK("tiering + unknown node type", e.with(e.base("Redis", "x"), "cache_node_type", tftypes.NewValue(tftypes.String, tftypes.UnknownValue), "data_tiering_enabled", on))
	e.wantOK("tiering unset + non-gd", e.base("Redis", "cache.t3.micro"))
	e.wantOK("tiering false + non-gd", e.with(e.base("Redis", "cache.t3.micro"), "data_tiering_enabled", elcBool(false)))
	// DEFAULT TRAP: data_tiering_enabled defaults to false; a gd type with it unset is valid.
	e.wantOK("gd node type, tiering unset", e.base("Valkey", "cache.r7gd.xlarge"))
	e.wantOK("gd node type, tiering unknown", e.with(e.base("Valkey", "cache.r7gd.xlarge"), "data_tiering_enabled", tftypes.NewValue(tftypes.Bool, tftypes.UnknownValue)))
}

func TestElasticachePlanRules_EngineNodeFamily(t *testing.T) {
	e := newElcH(t)
	table := []struct {
		engine string
		ok     []string
		bad    []string
	}{
		{"Redis",
			[]string{"cache.m7g.large", "cache.r6gd.xlarge", "cache.t3.micro", "cache.c7gn.large", "cache.m1.small", "cache.t2.micro"},
			[]string{"cache.m8g.large", "cache.r8g.large", "cache.r7gd.xlarge", "cache.i8ge.large", "cache.c8gn.large", "cache.x1.large", "bogus"}},
		{"Memcached",
			[]string{"cache.m8g.large", "cache.r8g.large", "cache.m5.large", "cache.t4g.micro", "cache.c8gn.large"},
			[]string{"cache.r6gd.xlarge", "cache.r7gd.xlarge", "cache.r8gd.xlarge", "cache.i8ge.large", "cache.x1.large"}},
		{"Valkey",
			[]string{"cache.r8gd.xlarge", "cache.r7gd.xlarge", "cache.r6gd.xlarge", "cache.i8ge.large", "cache.m8g.large", "cache.c8gn.large", "cache.t4g.micro"},
			[]string{"cache.r9g.large", "cache.x1.large", "cache.foo.large"}},
	}
	for _, tc := range table {
		for _, n := range tc.ok {
			e.wantOK(tc.engine+" accepts "+n, e.base(tc.engine, n))
		}
		for _, n := range tc.bad {
			e.wantErrOn(tc.engine+" rejects "+n, e.base(tc.engine, n), "cache_node_type", "")
		}
		// message names the engine so the user knows which list applies
		e.wantErrOn(tc.engine+" message names engine", e.base(tc.engine, "cache.x1.large"), "cache_node_type", tc.engine)
	}
}

func TestElasticachePlanRules_EngineNodeFamilyEdgeCases(t *testing.T) {
	e := newElcH(t)
	unkS := tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
	noFamily := func(name string, set map[string]tftypes.Value) {
		t.Helper()
		for _, g := range e.errs(set) {
			if strings.Contains(g, "cache_node_type") && strings.Contains(g, "family") {
				t.Errorf("%s: unexpected family error %s", name, g)
			}
		}
	}
	e.wantOK("engine unknown, odd node type", e.with(e.base("Redis", "cache.x1.large"), "engine", unkS))
	noFamily("engine null, odd node type", e.with(e.base("Redis", "cache.x1.large"), "engine", nil))
	e.wantOK("node type unknown", e.with(e.base("Redis", "x"), "cache_node_type", unkS))
	noFamily("node type null", e.with(e.base("Redis", "x"), "cache_node_type", nil))
	// shape rule on the attribute rejects empty / whitespace / garbage
	for _, bad := range []string{"", "   ", "cache.t3", "cache..micro", "CACHE.T3.MICRO", "cache.t3.micro "} {
		e.wantErrOn(fmt.Sprintf("node type %q", bad), e.base("Redis", bad), "cache_node_type", "")
	}
	// a malformed node type gets exactly one error (the shape rule), never also a family or tiering error
	for _, bad := range []string{"bogus", "cache.t3", "CACHE.T4G.MICRO", "cache..micro"} {
		got := e.errs(e.with(e.base("Redis", bad), "data_tiering_enabled", elcBool(true)))
		if len(got) != 1 || !strings.Contains(got[0], "form") {
			t.Errorf("node type %q: want exactly one shape error, got %v", bad, got)
		}
	}
	// a well-formed node type from the wrong family gets exactly one error (the family rule)
	if got := e.errs(e.base("Redis", "cache.m8g.large")); len(got) != 1 || !strings.Contains(got[0], "family") {
		t.Errorf("cache.m8g.large on Redis: want exactly one family error, got %v", got)
	}
	// lowercase engine fails oneOf on engine, never the family rule
	low := e.base("redis", "cache.x1.large")
	e.wantErrOn("lowercase engine", low, "engine", "")
	for _, g := range e.errs(low) {
		if strings.Contains(g, "cache_node_type") && strings.Contains(g, "family") {
			t.Errorf("lowercase engine reached the family rule: %s", g)
		}
	}
	// a 10k-character node type is rejected, not hung
	e.wantErrOn("10k node type", e.base("Redis", "cache."+strings.Repeat("a", 10000)+".large"), "cache_node_type", "")
}

func TestElasticachePlanRules_NumericRanges(t *testing.T) {
	e := newElcH(t)
	type rng struct {
		attr     string
		lo, hi   int64
		redisCfg func() map[string]tftypes.Value
	}
	sharded := func() map[string]tftypes.Value {
		return e.with(e.base("Redis", "cache.r7g.large"), "num_cache_clusters", nil, "cluster_mode", elcStr("Enabled"),
			"num_node_groups", elcNum(2), "replicas_per_node_group", elcNum(1))
	}
	cases := []rng{
		{"num_cache_clusters", 1, 6, func() map[string]tftypes.Value { return e.base("Redis", "cache.r7g.large") }},
		{"num_node_groups", 1, 500, sharded},
		{"replicas_per_node_group", 0, 5, sharded},
		{"num_cache_nodes", 1, 40, func() map[string]tftypes.Value { return e.base("Memcached", "cache.m5.large") }},
		{"snapshot_retention_limit", 0, 35, func() map[string]tftypes.Value { return e.base("Redis", "cache.r7g.large") }},
	}
	for _, c := range cases {
		for _, v := range []int64{c.lo, c.hi} {
			e.wantOK(fmt.Sprintf("%s=%d", c.attr, v), e.with(c.redisCfg(), c.attr, elcNum(v)))
		}
		for _, v := range []int64{c.lo - 1, c.hi + 1} {
			e.wantErrOn(fmt.Sprintf("%s=%d", c.attr, v), e.with(c.redisCfg(), c.attr, elcNum(v)), c.attr, "")
		}
		e.wantOK(c.attr+" unknown", e.with(c.redisCfg(), c.attr, tftypes.NewValue(tftypes.Number, tftypes.UnknownValue)))
	}
}

func TestElasticachePlanRules_Name(t *testing.T) {
	e := newElcH(t)
	e.wantOK("valid name", e.with(e.base("Redis", "cache.t3.micro"), "name", elcStr("redis-9")))
	e.wantErrOn("empty name", e.with(e.base("Redis", "cache.t3.micro"), "name", elcStr("")), "name", "")
	e.wantOK("unknown name", e.with(e.base("Redis", "cache.t3.micro"), "name", tftypes.NewValue(tftypes.String, tftypes.UnknownValue)))
}

func TestElasticachePlanRules_ExampleShapesStayValid(t *testing.T) {
	e := newElcH(t)
	sec := e.with(e.base("Redis", "cache.t4g.small"), "transit_encryption_enabled", elcBool(true),
		"auth_token", elcStr("tok-0123456789abcdef"), "snapshot_retention_limit", elcNum(7), "encryption_mode", elcStr("ResourceGroupKmsKey"))
	e.wantOK("redis_secure", sec)
	wo := e.with(e.base("Redis", "cache.t4g.micro"), "transit_encryption_enabled", elcBool(true),
		"auth_token_wo", elcStr("tok-0123456789abcdef"), "auth_token_wo_version", elcNum(1))
	e.wantOK("redis_auth_wo", wo)
	e.wantOK("memcached example", e.with(e.base("Memcached", "cache.t4g.micro"), "num_cache_nodes", elcNum(3), "az_mode", elcStr("cross-az")))
	e.wantOK("valkey example", e.with(e.base("Valkey", "cache.r7g.large"), "num_cache_clusters", nil,
		"cluster_mode", elcStr("Enabled"), "num_node_groups", elcNum(3), "replicas_per_node_group", elcNum(2)))
}
