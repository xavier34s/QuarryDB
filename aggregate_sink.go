package quarrydb

import (
	"context"
	"errors"
	"fmt"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/aggregate"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

// $merge / $out execution: the sink stages materialize pipeline results into
// a collection. The model is buffer-then-write:
//
//  1. The read part of the pipeline runs to EOF inside its own read
//     transaction (snapshot), exactly like a plain aggregation; every result
//     document is buffered as raw marshaled bytes. The buffered bytes count
//     against the pipeline's shared memory budget (MemoryLimit) — exceeding
//     it fails with ErrAggMemoryLimitExceeded before anything is written.
//  2. The read transaction is closed, THEN one write transaction applies the
//     buffered documents to the target through the regular collection write
//     path (insert/update/delete items), so range, full-text and vector
//     indexes — and schema cookies — stay correct and the materialized
//     documents are immediately queryable through every index type.
//
// The write is atomic: a single write tx covers target creation, the $out
// truncate and every document write, so readers in this process and in other
// processes see either the old contents or the new, never a mix, and any
// error (including the $merge "fail" modes) rolls the whole write back. The
// two phases run in different transactions: results reflect the read
// snapshot, and a write committed between the phases by another writer is
// simply overwritten ($out) or merged against ($merge) — same
// read-committed-style window Mongo has between its cursor and its writes.

var (
	// ErrAggregateIntoSource is returned when $merge/$out targets the
	// aggregated collection itself: the buffered-write model gives no
	// coherent semantics for replacing the pipeline's own source.
	ErrAggregateIntoSource = errors.New("quarrydb: aggregate: $merge/$out cannot target the aggregated collection")

	// ErrAggregateReadOnly is returned by Iter/Count when a query marked
	// ReadOnly carries a $merge/$out sink; the wrap names the stage.
	// Nothing is read, created or written.
	ErrAggregateReadOnly = errors.New("quarrydb: aggregate: read-only query cannot execute a write sink")

	// ErrMergeNoId is returned when a $merge result document lacks the "id"
	// field: without the key there is nothing to match on.
	ErrMergeNoId = errors.New(`quarrydb: aggregate: $merge requires every result document to carry an "id" field`)

	// ErrMergeMatched is returned by $merge whenMatched "fail" when the
	// target already has a document with a result's id. Nothing is persisted.
	ErrMergeMatched = errors.New(`quarrydb: aggregate: $merge whenMatched "fail": target already has a matching document`)

	// ErrMergeNotMatched is returned by $merge whenNotMatched "fail" when the
	// target has no document with a result's id. Nothing is persisted.
	ErrMergeNotMatched = errors.New(`quarrydb: aggregate: $merge whenNotMatched "fail": target has no matching document`)

	errAggMergePrimaryKey = errors.New(`quarrydb: aggregate: $merge on "id" requires the target collection's primary key to be "id"`)
)

// materialize executes a $merge/$out pipeline: drains the read part (rest),
// buffering marshaled result documents, then applies them to the sink's
// target collection in one write transaction. Returns the number of
// documents written (inserted, replaced or merged; keepExisting/discard
// skips and no-op replaces don't count).
func (q *aggQuery) materialize(ctx context.Context, cq *collQuery, rest aggregate.Pipeline, sink aggregate.StageSpec) (written int, err error) {
	var (
		targetName string
		merge      aggregate.MergeSpec
		isMerge    bool
	)
	switch sp := sink.(type) {
	case aggregate.OutSpec:
		targetName = sp.Coll
	case aggregate.MergeSpec:
		targetName, merge, isMerge = sp.Into, sp, true
	default:
		return 0, fmt.Errorf("quarrydb: aggregate: unsupported sink stage: %T", sink)
	}
	if targetName == q.c.Name() {
		return 0, fmt.Errorf("%w: %q", ErrAggregateIntoSource, targetName)
	}

	// Phase 1: drain the read pipeline, buffering raw marshaled documents in
	// one slab (compact bytes, not parsed values). offs[i] is doc i's end.
	it, err := q.iterRest(ctx, cq, rest)
	if err != nil {
		return 0, err
	}
	var (
		slab []byte
		offs []int
	)
	for it.Next() {
		doc, derr := it.Doc()
		if derr != nil {
			err = derr
			break
		}
		v := doc.Value()
		if isMerge && v.Get("id") == nil {
			err = fmt.Errorf("%w (result document %d)", ErrMergeNoId, len(offs))
			break
		}
		start := len(slab)
		slab = v.MarshalTo(slab)
		offs = append(offs, len(slab))
		if err = it.actx.Mem.Add(len(slab) - start); err != nil {
			break
		}
	}
	if err == nil {
		err = it.Err()
	}
	if cerr := it.Close(); cerr != nil && err == nil {
		err = cerr
	}
	if err != nil {
		return 0, err
	}

	// An empty $merge is a pure no-op: nothing to match or insert, the
	// target is not even created. $out always applies — it creates the
	// target and replaces its (possibly empty) contents.
	if isMerge && len(offs) == 0 {
		return 0, nil
	}

	// Phase 2: one write tx (a savepoint inside an ambient WriteTx) covering
	// target open-or-create and every document write.
	var targetC *collection
	err = q.c.db.doWriteTxW(ctx, func(wtx WriteTx, tx *btree.WriteTx) error {
		// wtx.Context carries the tx: a missing target is created inside
		// this same transaction, so a failed apply leaves no empty shell.
		target, terr := q.c.db.collection(wtx.Context(), targetName)
		if terr != nil {
