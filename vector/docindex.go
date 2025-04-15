package vector

// DocResult is a search hit carrying the document id bytes (as quarrydb keys
// documents) instead of an internal label.
type DocResult struct {
	ID       []byte
	Distance float32
}

// DocFlatHNSW shows how a real quarrydb vector index composes the two pieces:
// an IDDict that turns document ids ([]byte) into dense uint32 labels, and a
// FlatHNSW arena graph keyed by those labels. It is the shape the collection
// layer would drive from its write transactions.
//
// Labels are stable for the life of a document id (they survive graph Compact,
// because Compact only reshuffles the graph's *internal* arena ids, never the
// labels it is keyed by). That stability is what lets the on-disk node records
// key by label without rewriting them on every compaction.
type DocFlatHNSW struct {
	dict *IDDict
	g    *FlatHNSW
}

// NewDocFlatHNSW creates an empty document-keyed index.
func NewDocFlatHNSW(dim int, m Metric, seed int64, capHint int) *DocFlatHNSW {
	return &DocFlatHNSW{
		dict: NewIDDict(capHint),
