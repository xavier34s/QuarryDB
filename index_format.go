package quarrydb

import (
	"context"
	"errors"
	"strings"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

// indexFormatVersion is the current format of a range index: how a document's
// values map to the entries the index holds. Every range index's catalog
// record carries the version it was built under ("v"); a record without it
// predates versioning and reads as 0.
//
// Bump it, and append an entry to indexFormatChanges, whenever a change alters
// the entries an existing index would hold for the same documents. Open
// compares each range index's stamp against the table and rebuilds the
// indexes an intervening change affects (upgradeIndexFormats); the bump also
// retires the settled record every file carries (formatSettledKey).
const indexFormatVersion = 1

// indexFormatChanges describes every key-derivation change, oldest first: the
// entry at i introduced format version i+1 and reports whether an index
// definition is affected by it. An index stamped below the current version is
// rebuilt when at least one later entry reports it affected; otherwise its
// entries already match what the current code writes and it is left alone,
// stamp included.
var indexFormatChanges = [...]func(info IndexInfo) bool{
	// v1: a sparse index holds explicit nulls; a dotted path fans out through
	// arrays of objects, and fields sharing an array key each element, nested
	// arrays one level deeper included. A non-sparse index over top-level
	// fields only derives the same entries as before.
	func(info IndexInfo) bool {
		if info.Sparse {
			return true
		}
		for _, f := range info.Fields {
			if strings.Contains(f, ".") {
				return true
			}
		}
		return false
	},
}

// indexFormatOutdated reports whether a range index stamped at stored must be
// rebuilt for the current format. A stamp above the current version was
// written by a newer build: this build cannot know which changes lie between,
// so the index is rebuilt into this build's format and restamped, and the
// newer build rebuilds it back when it runs again.
func indexFormatOutdated(stored int, info IndexInfo) bool {
	if stored > indexFormatVersion {
		return true
	}
	for v := max(stored, 0); v < len(indexFormatChanges); v++ {
		if indexFormatChanges[v](info) {
			return true
		}
	}
	return false
}

// indexFormatRecord returns the stamps of a catalog record: the format its
// entries were built under ("v", 0 when the record predates versioning) and
// the format a rebuild last failed at ("vq", 0 when none; see
// upgradeIndexFormats). A record that does not parse reads as 0, 0.
func indexFormatRecord(raw []byte) (format, quarantined int) {
	var p anyenc.Parser
	v, err := p.Parse(raw)
	if err != nil {
		return 0, 0
	}
	return v.GetInt("v"), v.GetInt("vq")
}

// indexFormatOf returns the format stamp of a catalog record.
func indexFormatOf(raw []byte) int {
