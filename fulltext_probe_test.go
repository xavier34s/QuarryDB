package quarrydb

import (
	"fmt"
	"math"
	"math/rand"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/qplanner"
)

func qplannerEnableCounters(t *testing.T) {
	qplanner.ResetPerfCounters()
	qplanner.EnablePerfCounters(true)
	t.Cleanup(func() { qplanner.EnablePerfCounters(false) })
}

func qplannerSnapshot() qplanner.PerfCounters {
	return qplanner.SnapshotPerfCounters()
}

// Differential tests for the $text driver/probe plan duality: every legal plan
// for the same query must produce byte-identical rows, order, and scores. A
// bounded write selects rows by (score desc, IntDocID asc), so any divergence
// here is cross-device data divergence, not a perf bug. Plans are forced via
// IndexHint: the fulltext index name forces the driver, the primary-key field
// name the pk probe, and a secondary index name its probe.

const ftsProbeBoost = 1 << 30

// ftsProbeColl builds a corpus exercising every clause kind: zipf-ish plain
// terms, phrase pairs, a prefix family, docs with identical text (score ties),
// docs missing the text field, and a multikey tags index.
func ftsProbeColl(t *testing.T) (*fixture, Collection) {
	fx := newFixture(t)
	coll, err := fx.CreateCollection(ctx, "probe")
	require.NoError(t, err)
	require.NoError(t, coll.EnsureIndex(ctx, IndexInfo{Name: "ft", Kind: IndexKindFulltext, Fields: []string{"title", "body"}}))
	require.NoError(t, coll.EnsureIndex(ctx, IndexInfo{Name: "a", Fields: []string{"a"}}))
	require.NoError(t, coll.EnsureIndex(ctx, IndexInfo{Name: "tags", Fields: []string{"tags"}}))

	vocab := []string{"alpha", "beta", "gamma", "delta", "omega", "prefixone", "prefixtwo", "prefixthree"}
	var docs []string
	// 300 docs: IntDocIDs span 3 postings chunks (chunk size 128), so the
	// prober's single-chunk point-get is exercised against multi-chunk terms.
	for i := 0; i < 300; i++ {
		var words []string
		for w, word := range vocab {
			if i%(w+2) == 0 {
				words = append(words, word)
			}
		}
		if i%3 == 0 {
			words = append(words, "alpha", "beta") // adjacent → phrase "alpha beta"
		}
		if i%17 == 0 {
			words = append(words, fmt.Sprintf("uniq%d", i))
		}
		body := strings.Join(words, " ")
		if i%29 == 0 {
			body = "" // empty text
		}
		title := "doc"
		if i%4 == 0 {
			title = "alpha title"
		}
		docs = append(docs, fmt.Sprintf(
			`{"id":"d%03d","a":%d,"s":%d,"tags":["t%d","t%d"],"title":%q,"body":%q}`,
			i, i%10, (i*37)%50, i%5, i%7, title, body))
	}
	// A tie group: identical text, distinct ids — order must fall back to
	// IntDocID (insertion order) identically under every plan.
	for i := 0; i < 8; i++ {
		docs = append(docs, fmt.Sprintf(`{"id":"tie%d","a":%d,"s":0,"tags":["t0"],"title":"doc","body":"omega omega gamma"}`, i, i%10))
	}
	// A doc with no text fields at all.
	docs = append(docs, `{"id":"notext","a":1,"s":1,"tags":["t1"]}`)
	insertJSON(t, coll, docs...)
	return fx, coll
}

// ftsProbePlans are the plans to force for every query: the driver, the pk
// probe, and the two secondary-index probes. A hint that has no matching
// candidate for a given query is a no-op — the comparison then just re-checks
// the cheapest plan, which is harmless.
var ftsProbePlans = []struct {
	name string
	hint []IndexHint
}{
	{"cbo", nil},
	{"driver", []IndexHint{{IndexName: "ft", Boost: ftsProbeBoost}}},
	{"probe-ids", []IndexHint{{IndexName: "id", Boost: ftsProbeBoost}}},
	{"probe-a", []IndexHint{{IndexName: "a", Boost: ftsProbeBoost}}},
	{"probe-tags", []IndexHint{{IndexName: "tags", Boost: ftsProbeBoost}}},
}

func ftsProbeQueries() []map[string]any {
	text := func(kv ...any) map[string]any {
		m := map[string]any{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	}
	searches := []map[string]any{
		text("$search", "alpha"),
		text("$search", "omega"),
		text("$search", "uniq17"),
		text("$search", "alpha beta gamma"),
		text("$search", `"alpha beta"`),
		text("$search", `"alpha"`), // quoted SINGLE token: driver routes to scanTerm
		text("$search", "prefix*"),
		text("$search", "alpha prefixon*"), // expansion overlapping a plain-term family
		text("$search", "alpha", "$exclude", "beta"),
		text("$search", "alpha", "$exclude", "prefix*"), // negated prefix
		text("$search", "alpha", "$exclude", `"beta gamma"`),
		text("$search", "alpha", "$require", "gamma"),
		text("$search", "alpha", "$require", "nosuchterm"), // dead required clause: zero rows
		text("$search", "alpha beta", "$defaultOperator", "and"),
		text("$search", "alpha alpha beta"), // repeated term dedup
		text("$search", "nosuchterm"),
		text("$search", ""),
		// Anchors ride the positional path; $fields scopes every clause.
		text("$search", "^alpha"),
		text("$search", `^"alpha title"`),
		text("$search", `^"alpha beta"`, "$require", "gamma"),
		text("$search", "omega", "$exclude", "^alpha"),
		text("$search", "alpha", "$fields", "title"),
		text("$search", "alpha beta", "$fields", []any{"body"}, "$defaultOperator", "and"),
		text("$search", `"alpha beta"`, "$fields", "body"),
		text("$search", `"alpha"`, "$fields", "title"), // quoted single token, scoped
		text("$search", "^alpha", "$fields", "body"),
		text("$search", "alpha", "$fields", "title", "$exclude", "beta"),
		text("$search", "alpha", "$fields", "body", "$require", "^alpha"),
	}
	restrictions := []map[string]any{
		nil,
		{"id": map[string]any{"$in": []any{"d001", "d004", "d012", "tie3", "nope"}}},
		{"id": map[string]any{"$in": manyIds(40)}},
		{"id": map[string]any{"$gte": "d010", "$lt": "d060"}},
		{"a": 3},
		{"a": map[string]any{"$in": []any{1, 2}}},
		{"tags": "t2"},
