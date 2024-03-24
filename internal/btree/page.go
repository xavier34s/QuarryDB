package btree

// SQLite-compatible page format implementation.
//
// Database header (first 100 bytes of page 1):
//
//	Offset  Size  Description
//	0       16    Magic string "quarrydb v2\000" (zero-padded to 16;
//	              "BTree format 1\000" still accepted, see dbMagicV1)
//	16      2     Page size in bytes
//	18      1     File format write version (1=legacy, 2=WAL)
//	19      1     File format read version (1=legacy, 2=WAL)
//	20      1     Reserved space at end of each page
//	21      1     Max embedded payload fraction (must be 64)
//	22      1     Min embedded payload fraction (must be 32)
//	23      1     Leaf payload fraction (must be 32)
//	24      4     File change counter
//	28      4     Size of database in pages
//	32      4     First freelist trunk page
//	36      4     Total freelist pages
//	40      4     Schema cookie
//	44      4     Schema format number
//	48      4     Default page cache size
//	52      4     Largest root b-tree page (auto-vacuum/incremental-vacuum)
//	56      4     Database text encoding (1=UTF8, 2=UTF16le, 3=UTF16be)
//	60      4     User version
//	64      4     Incremental vacuum mode
//	68      4     Application ID
//	72      16    KDF salt (zero for unencrypted databases)
//	88      4     Reserved for expansion (must be zero)
//	92      4     Version-valid-for number
//	96      4     SQLite version number
//
// B-tree page header (immediately after DB header on page 1):
//
//	Offset  Size  Description
//	0       1     Page type flag (2=interior index, 5=interior table,
//	                              10=leaf index, 13=leaf table)
//	1       2     Offset to first free block
//	3       2     Number of cells on page
//	5       2     Offset to first byte of cell content area
//	7       1     Number of fragmented free bytes
//	8       4     Right-most child pointer (interior pages only)
//
// Cell format for table leaf pages:
//
//	varint   Total payload size
//	varint   Row ID (key)
//	payload  Actual data (may overflow to overflow pages)
//
// Cell format for table interior pages:
//
//	4 bytes  Left child page number
//	varint   Row ID (key)

import (
	"encoding/binary"
	"hash/crc32"
)

const (
	// DefaultPageSize is the default database page size (4KB).
	DefaultPageSize = 4096

	// MinPageSize is the minimum allowed page size.
	MinPageSize = 512

	// MaxPageSize is the maximum allowed page size.
	MaxPageSize = 65536

	// dbHeaderSize is the size of the database file header on page 1.
	dbHeaderSize = 100

	// Magic string identifying our database format.
	// dbMagicV2 is the header magic written by newly created databases. The magic
	// field is 16 bytes, so both constants are zero-padded to that width and the
	// whole field is compared on read — no byte of it goes unchecked.
	dbMagicV2 = "quarrydb v2\x00\x00\x00\x00"
	// dbMagicV1 is the magic used before the rename. It is still accepted so that
	// databases created by earlier v2 builds keep opening.
	dbMagicV1 = "BTree format 1\x00\x00"
	// sqliteMagic is the header quarrydb v1 databases start with. Recognised
	// only so it can be reported distinctly; never accepted.
	sqliteMagic = "SQLite format 3\x00"

	// Page type flags (matching SQLite).
	pageTypeIntIdx  = 2  // Interior index b-tree page
	pageTypeIntTbl  = 5  // Interior table b-tree page
	pageTypeLeafIdx = 10 // Leaf index b-tree page
	pageTypeLeafTbl = 13 // Leaf table b-tree page

	// pageTypeFreelistTrunk marks a freelist trunk page.
	pageTypeFreelistTrunk = 0

	// maxEmbeddedPayloadFrac is the max fraction of page for embedded payload.
	maxEmbeddedPayloadFrac = 64

	// minEmbeddedPayloadFrac is the min fraction of page for embedded payload.
	minEmbeddedPayloadFrac = 32

	// leafPayloadFrac is the fraction of page for leaf payload.
	leafPayloadFrac = 32

	// overflowPtrSize is the size of the overflow page pointer at the end
	// of a leaf cell that has overflowed.
	overflowPtrSize = 4
	// maxPayloadAlloc is the maximum allocation size for key/value payloads
	// read from disk. Protects against OOM from corrupted varints that decode
	// to absurdly large values. 1 GB is generous for any real workload.
	maxPayloadAlloc = 1 << 30
)

// maxLocalPayload returns the max payload stored locally before overflow.
// Matches SQLite's formula for index B-trees.
func maxLocalPayload(usableSize int) int {
	return ((usableSize - 12) * 64 / 255) - 23
}

// minLocalPayload returns the min payload stored locally for overflow cells.
func minLocalPayload(usableSize int) int {
	return ((usableSize - 12) * 32 / 255) - 23
}

// overflowPageUsable returns the usable space per overflow page (usableSize - 4 byte next ptr).
// In SQLite, overflow pages also respect reserved space: ovflPageSize = usableSize - 4.
// Callers must pass usableSize (pageSize - reservedSpace), NOT raw pageSize.
func overflowPageUsable(usableSize int) int {
	return usableSize - 4
}

// localPayloadSize computes how many bytes of payload are stored locally
// when total payload exceeds maxLocal. Uses SQLite's surplus algorithm.
