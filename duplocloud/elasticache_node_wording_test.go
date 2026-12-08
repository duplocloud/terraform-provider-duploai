package duplocloud

import (
	"strings"
	"testing"
)

// DUPLOAI-5638 review: the data-tiering wording must match the per-engine family
// rules. Redis accepts only r6gd among the gd types, Valkey r6gd and newer, so a
// message that sends a Redis user to r7gd leads straight into the family error.
// The Redis family list must also point at the AWS page it comes from.

const elcNodeTypesDoc = "https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/CacheNodes.SupportedTypes.html"

func elcTieringMessage(t *testing.T, s *ResourceSpec) string {
	t.Helper()
	for _, r := range s.InvalidWhen {
		if r.Attribute != "data_tiering_enabled" {
			continue
		}
		for _, c := range r.When {
			if c.Attribute == "cache_node_type" && c.NotMatches != "" {
				return r.Message
			}
		}
	}
	t.Fatal("data tiering node-type rule not found")
	return ""
}

// assertPerEngineTiering checks a text names Redis on r6gd only and Valkey on r6gd
// and newer, and no longer offers r7gd/r8gd to every engine or an open r<N>gd.
func assertPerEngineTiering(t *testing.T, what, text string) {
	t.Helper()
	for _, want := range []string{"Redis", "Valkey", "r6gd"} {
		if !strings.Contains(text, want) {
			t.Errorf("%s %q should mention %q", what, text, want)
		}
	}
	for _, bad := range []string{"r6gd, r7gd or r8gd", "r6gd, r7gd and r8gd", "r<N>gd", "Redis/Valkey"} {
		if strings.Contains(text, bad) {
			t.Errorf("%s %q must not say %q (Redis accepts only r6gd)", what, text, bad)
		}
	}
	// Redis is tied to r6gd only: the clause naming Redis must not list r7gd or r8gd.
	ri := strings.Index(text, "Redis")
	vi := strings.Index(text, "Valkey")
	if ri >= 0 && vi > ri {
		if redis := text[ri:vi]; strings.Contains(redis, "r7gd") || strings.Contains(redis, "r8gd") {
			t.Errorf("%s: Redis clause %q must offer only r6gd", what, redis)
		}
	} else if ri >= 0 && vi >= 0 {
		t.Errorf("%s %q: name Redis before Valkey so each engine's clause is unambiguous", what, text)
	}
}

func TestElasticacheWording_TieringMessagePerEngine(t *testing.T) {
	s := specByName(t, "elasticache")
	assertPerEngineTiering(t, "tiering message", elcTieringMessage(t, s))
}

func TestElasticacheWording_TieringDescriptionPerEngine(t *testing.T) {
	s := specByName(t, "elasticache")
	d := s.attr("data_tiering_enabled").Description
	assertPerEngineTiering(t, "data_tiering_enabled description", d)
	if !strings.Contains(d, "Memcached") {
		t.Errorf("description %q should still say Memcached is not supported", d)
	}
}

func TestElasticacheWording_NodeTypeDescription(t *testing.T) {
	s := specByName(t, "elasticache")
	d := s.attr("cache_node_type").Description
	if !strings.Contains(d, elcNodeTypesDoc) {
		t.Errorf("cache_node_type description should link the AWS node-type page %s, got %q", elcNodeTypesDoc, d)
	}
	// its data-tiering sentence must be per engine as well
	i := strings.Index(d, "Data tiering")
	if i < 0 {
		t.Fatalf("cache_node_type description %q lost its data tiering sentence", d)
	}
	assertPerEngineTiering(t, "cache_node_type tiering sentence", d[i:])
}

// The rules themselves are unchanged by the rewording: Redis tiering on r7gd is
// still refused (by the Redis family rule), Valkey tiering on r7gd is still allowed.
func TestElasticacheWording_RulesUnchanged(t *testing.T) {
	e := newElcH(t)
	on := elcBool(true)
	e.wantErrOn("redis tiering + r7gd", e.with(e.base("Redis", "cache.r7gd.xlarge"), "data_tiering_enabled", on), "cache_node_type", "Redis")
	e.wantOK("valkey tiering + r7gd", e.with(e.base("Valkey", "cache.r7gd.xlarge"), "data_tiering_enabled", on))
	e.wantErrOn("redis tiering + r6g", e.with(e.base("Redis", "cache.r6g.large"), "data_tiering_enabled", on), "data_tiering_enabled", "Redis")
}
