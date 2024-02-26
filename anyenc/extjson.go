package anyenc

import (
	"encoding/base64"
	"time"

	"github.com/valyala/fastjson"
)

// Extended-JSON type wrappers carry anyenc's non-JSON value types through plain
// JSON, MongoDB-shell style. ParseJson / NewFromFastJson decode them into typed
// values and FastJson / String render them back, so anyenc's JSON API is a
// lossless round-trip for objectID, binary and vectorF32:
//
//	{"$oid":    "<24-hex>"}   <-> TypeObjectID
//	{"$binary": "<base64>"}   <-> TypeBinary
//	{"$vector": [<numbers>]}  <-> TypeVectorF32
//	{"$date":   "<RFC3339>"}  <-> TypeDateTime (decode also accepts Unix millis as a number)
//
// Decoding is lenient: a single-key object is read as a typed value only when
// its payload is well-formed (valid hex / base64 / number array); otherwise it
// stays an ordinary object, so a document that merely uses one of these keys is
// never rejected. A plain object of exactly this shape is therefore
// indistinguishable from the typed value — the same trade-off Extended JSON
// makes in MongoDB.
const (
	extTagObjectID = "$oid"
	extTagBinary   = "$binary"
	extTagVector   = "$vector"
	extTagDate     = "$date"
)

// dateTimeJsonLayout renders UTC millisecond precision ("2026-08-05T17:00:00.000Z");
// decoding accepts any RFC3339(Nano) string, truncated to millis.
