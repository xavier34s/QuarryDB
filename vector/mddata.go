package vector

import (
	"fmt"
	"math"
	"math/rand"
	"strings"
)

// mddata.go builds a *realistic* benchmark dataset instead of uniform-random
// vectors (which are the pathological worst case for HNSW). It generates
// synthetic markdown documents with topic structure and embeds them with the
// feature-hashing trick — a deterministic, offline stand-in for a real embedding
// model (scikit-learn's HashingVectorizer). Documents that share a topic share
// vocabulary, so their vectors cluster: the geometry real sentence/document
// embeddings have, where HNSW recall is high and representative.
//
// It lives in a non-test file so both the test suite and the standalone
// cmd/vectorbench binary can use it.

// 12 topics, each with distinctive vocabulary; plus a shared "common" vocab.
var mdTopics = [][]string{
	{"kubernetes", "container", "pod", "cluster", "deployment", "ingress", "namespace", "helm", "node", "scaling", "sidecar", "operator"},
	{"invoice", "payment", "ledger", "accrual", "balance", "revenue", "expense", "tax", "audit", "receipt", "payable", "reconcile"},
	{"protein", "enzyme", "cellular", "genome", "mitochondria", "synthesis", "membrane", "molecular", "receptor", "peptide", "assay", "vivo"},
	{"glacier", "moraine", "sediment", "tectonic", "basalt", "erosion", "volcanic", "strata", "fossil", "quartz", "magma", "crust"},
	{"sonata", "concerto", "timbre", "counterpoint", "cadence", "octave", "tempo", "orchestral", "dissonance", "fugue", "vibrato", "libretto"},
	{"midfielder", "striker", "offside", "penalty", "dribble", "fixture", "tackle", "formation", "keeper", "winger", "aggregate", "relegation"},
	{"espresso", "fermentation", "marinade", "umami", "braise", "sourdough", "caramelize", "emulsion", "saute", "brisket", "garnish", "proofing"},
	{"orbit", "telescope", "nebula", "redshift", "exoplanet", "asteroid", "luminosity", "spectroscopy", "gravity", "quasar", "parsec", "corona"},
	{"plaintiff", "tort", "statute", "appellate", "deposition", "injunction", "liability", "precedent", "litigation", "subpoena", "damages", "counsel"},
	{"watercolor", "impasto", "chiaroscuro", "gouache", "perspective", "pigment", "fresco", "etching", "palette", "composition", "canvas", "gesso"},
	{"turbine", "torque", "bearing", "actuator", "hydraulic", "flange", "tolerance", "alloy", "fatigue", "weld", "bushing", "camshaft"},
	{"monsoon", "isobar", "cyclone", "humidity", "troposphere", "precipitation", "barometric", "albedo", "convection", "jetstream", "dewpoint", "front"},
}

var mdCommon = strings.Fields(`the a of to and in is for on with this that we can will it as are be by from or an at use also into each more most some many such how when which note example value system process result based using over after before between during`)

// genMarkdownDoc produces a markdown document with topic structure, returns the
// rendered markdown (for size accounting), its content tokens (for embedding),
// and the topic id.
func genMarkdownDoc(rng *rand.Rand) (md string, tokens []string, topic int) {
	topic = rng.Intn(len(mdTopics))
	tv := mdTopics[topic]
	nTokens := 90 + rng.Intn(340) // ~90..430 content words

	word := func() string {
		r := rng.Float64()
		switch {
		case r < 0.55: // topic vocabulary dominates
