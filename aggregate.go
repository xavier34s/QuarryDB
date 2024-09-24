package quarrydb

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/aggregate"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/query"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// AggQuery is a MongoDB-style aggregation pipeline over a collection.
//
// The longest pushable pipeline prefix ($match chains, then $sort/$skip/
// $limit in canonical order) is compiled into a regular query and executed by
// the access planner — indexes, CBO, full-text ($text) and vector sources all
// apply, including their _score/_distance virtual fields. The remaining
// stages stream over the result inside the same read transaction. $expr
// predicates in $match are always residual per-document conditions: the
// ordinary filter keys around them still push down, the expressions never
// become index bounds (see docs/aggregation.md).
//
// An AggQuery and the Iterator it produces are single-goroutine (never shared
// across goroutines): compiled expressions carry per-pipeline scratch state
// (e.g. $concat's buffer) and are not reentrant.
type AggQuery interface {
	// GroupLimit overrides the maximum number of unique $group keys
	// (default aggregate.DefaultGroupLimit; negative = unlimited).
	GroupLimit(n int) AggQuery

	// AccumArrayLimit overrides the maximum $push / $addToSet array length
	// (default aggregate.DefaultAccumArrayLimit; negative = unlimited).
	AccumArrayLimit(n int) AggQuery

	// MemoryLimit overrides the retained-bytes budget shared by the
	// pipeline's blocking stages — $group state and in-pipeline $sort
	// (default aggregate.DefaultMemoryLimit; negative = unlimited).
	MemoryLimit(bytes int) AggQuery

	// IndexHint adds or removes boost for indexes considered by the pushed
	// prefix's query plan.
	IndexHint(hints ...IndexHint) AggQuery

	// ReadOnly marks the query read-only: Iter/Count on a pipeline
	// containing $merge/$out then fail fast with ErrAggregateReadOnly —
	// before any read work, target creation or write transaction. Explain
	// stays available (it never writes). This is the cheap pre-flight for
	// read-only gateway endpoints; a read transaction passed via context
	// also blocks the sinks (ErrTxIsReadOnly), but only at write time,
	// after the whole read phase ran.
	ReadOnly() AggQuery

	// Iter executes the pipeline and returns an Iterator over result
	// documents. Score and Distance report 0 on aggregation iterators; for a
	// full-text or vector $match prefix the values remain available as the
	// _score / _distance document fields. See Iterator for the
	// mutation-while-iterating contract (undefined, SQLite-style). An
	// unclosed iterator pins its read transaction — the snapshot/WAL cannot
	// advance past it — so always Close.
	//
	// A pipeline ending in $merge/$out executes its write eagerly inside
	// Iter, before it returns (Mongo's aggregate() semantics); the returned
	// iterator yields zero rows, and Close without Next changes nothing —
	// the write already happened. See docs/aggregation.md.
	Iter(ctx context.Context) (Iterator, error)

	// Count executes the pipeline and returns the number of result documents.
	// For a $merge/$out pipeline it executes the write and returns the number
	// of documents written to the target.
	Count(ctx context.Context) (int, error)

	// Explain returns the access plan of the pushed prefix and the list of
	// in-pipeline stages.
	Explain(ctx context.Context) (Explain, error)
}

func (c *collection) Aggregate(pipeline any) AggQuery {
	q := &aggQuery{c: c}
	q.pipeline, q.err = aggregate.ParsePipeline(pipeline)
	return q
}

// AggregateStages returns the stage vocabulary accepted by Aggregate's
// pipeline parser — every stage key it recognizes ($set being $addFields'
// alias), sorted and with the leading '$'. Like query.Operators, it is the
// parser's own vocabulary exported as data: use it to advertise the grammar
// (docs, error payloads) instead of hand-copying the list. A pipeline that
// does not parse is reported as a *query.ParseError with Source "pipeline",
// whose Path's leading segment is the failing stage's index.
func AggregateStages() []string { return aggregate.Stages() }

// AggregateAccumulators returns the $group accumulator vocabulary accepted by
// Aggregate's pipeline parser, sorted and with the leading '$'.
func AggregateAccumulators() []string { return aggregate.Accumulators() }

type aggQuery struct {
	c        *collection
	pipeline aggregate.Pipeline
	limits   aggregate.Limits
	hints    []IndexHint
	readOnly bool
	err      error
}

func (q *aggQuery) GroupLimit(n int) AggQuery {
	q.limits.MaxGroups = n
	return q
}

func (q *aggQuery) AccumArrayLimit(n int) AggQuery {
	q.limits.MaxAccumArrayLen = n
	return q
}

func (q *aggQuery) MemoryLimit(bytes int) AggQuery {
	q.limits.MaxMemoryBytes = bytes
	return q
}

func (q *aggQuery) IndexHint(hints ...IndexHint) AggQuery {
	q.hints = hints
	return q
}

func (q *aggQuery) ReadOnly() AggQuery {
	q.readOnly = true
	return q
}

// checkReadOnly fails a ReadOnly query whose pipeline ends in a $merge/$out
// sink — before any read work, target creation or write tx.
func (q *aggQuery) checkReadOnly() error {
	if !q.readOnly {
		return nil
	}
	if sink, _ := aggregate.CutSink(q.pipeline); sink != nil {
		return fmt.Errorf("%w: pipeline contains %s", ErrAggregateReadOnly, aggregate.SinkName(sink))
	}
	return nil
}

// prefixQuery compiles the pushable pipeline prefix into a regular collection
// query and returns the remaining in-pipeline stages.
func (q *aggQuery) prefixQuery(ctx context.Context) (*collQuery, aggregate.Pipeline, error) {
	prefix, rest := aggregate.SplitPrefix(q.pipeline)
	if err := q.validateInPipelineStages(ctx, rest); err != nil {
		return nil, nil, err
	}
	return &collQuery{
