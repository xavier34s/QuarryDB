package aggregate

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/parser"
	"github.com/xavier34s/QuarryDB/v2/query"
)

// Pipeline is a parsed aggregation pipeline: an ordered list of stage specs.
type Pipeline []StageSpec

// StageSpec is a parsed pipeline stage description (not yet an executable
// Stage; see Build).
type StageSpec interface {
	fmt.Stringer
	stageSpec()
}

// MatchSpec is a parsed $match stage: the ordinary query-filter part and the
// $expr predicates, AND-ed together. Filter is index-eligible when the stage
// sits in the pushdown prefix; Exprs are always residual per-document
// predicates (Mongo semantics) — they never become index bounds.
type MatchSpec struct {
	Filter query.Filter // nil when the spec is pure $expr (or empty)
	Exprs  []Expr       // nil when the spec has no $expr
}

type SortSpec struct {
	Sort   query.Sorts
	Fields []query.SortField // parsed order, for String()/pushdown checks
}

type SkipSpec struct{ N int }

type LimitSpec struct{ N int }

type CountSpec struct{ Field string }

// ProjectField is one output field of $project / $addFields.
type ProjectField struct {
	Name string
	Expr Expr
}

type ProjectSpec struct{ Fields []ProjectField }

type AddFieldsSpec struct{ Fields []ProjectField }

type UnwindSpec struct {
	Field                      string // original spelling without "$"
	Path                       []string
	PreserveNullAndEmptyArrays bool
}

// AccumOp identifies a $group accumulator operator.
type AccumOp uint8

const (
	AccumSum AccumOp = iota
	AccumAvg
	AccumMin
	AccumMax
	AccumCount
	AccumFirst
	AccumLast
	AccumPush
	AccumAddToSet
)

var accumOpNames = [...]string{"$sum", "$avg", "$min", "$max", "$count", "$first", "$last", "$push", "$addToSet"}

func (op AccumOp) String() string { return accumOpNames[op] }

// AccumSpec is one accumulator of a $group stage. Arg is nil for $count.
type AccumSpec struct {
	Name string
	Op   AccumOp
	Arg  Expr
}

type GroupSpec struct {
	Key    Expr
	Accums []AccumSpec
}

// FacetSpec is a parsed $facet stage: named sub-pipelines fanned out over one
// shared input stream. Names and Pipelines are parallel, in spec order.
type FacetSpec struct {
	Names     []string
	Pipelines []Pipeline
}

// LookupSpec is a parsed $lookup stage, scoped to a self-join point lookup on
// the primary key: From (optional) must name the aggregated collection itself
// — the parser doesn't know that name, so the root package validates it at
// execution setup — and the foreign field is always the primary key "id"
// (enforced at parse time).
type LookupSpec struct {
	From       string // "" = self-join implied
	LocalField string
	LocalPath  []string
	As         string
}

func (MatchSpec) stageSpec()     {}
func (SortSpec) stageSpec()      {}
func (SkipSpec) stageSpec()      {}
func (LimitSpec) stageSpec()     {}
func (CountSpec) stageSpec()     {}
func (ProjectSpec) stageSpec()   {}
func (AddFieldsSpec) stageSpec() {}
func (UnwindSpec) stageSpec()    {}
func (GroupSpec) stageSpec()     {}
func (LookupSpec) stageSpec()    {}
func (FacetSpec) stageSpec()     {}

func (s MatchSpec) String() string {
	parts := make([]string, 0, 1+len(s.Exprs))
	if s.Filter != nil {
		parts = append(parts, s.Filter.String())
	}
	for _, e := range s.Exprs {
		parts = append(parts, fmt.Sprintf(`{"$expr":%s}`, e))
	}
	switch len(parts) {
	case 0:
		return "$match {}"
	case 1:
		return "$match " + parts[0]
	default:
		return fmt.Sprintf(`$match {"$and":[%s]}`, strings.Join(parts, ", "))
	}
}

func (s SortSpec) String() string {
	var b strings.Builder
	b.WriteString("$sort {")
	for i, f := range s.Fields {
		if i > 0 {
			b.WriteByte(',')
		}
		dir := 1
		if f.Reverse {
			dir = -1
		}
		fmt.Fprintf(&b, "%q:%d", f.Field, dir)
	}
	b.WriteByte('}')
	return b.String()
}

func (s SkipSpec) String() string  { return fmt.Sprintf("$skip %d", s.N) }
func (s LimitSpec) String() string { return fmt.Sprintf("$limit %d", s.N) }
func (s CountSpec) String() string { return fmt.Sprintf("$count %q", s.Field) }

func projectFieldsString(name string, fields []ProjectField) string {
	var b strings.Builder
	b.WriteString(name)
	b.WriteString(" {")
	for i, f := range fields {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%q:%s", f.Name, f.Expr)
	}
	b.WriteByte('}')
	return b.String()
}

func (s ProjectSpec) String() string   { return projectFieldsString("$project", s.Fields) }
func (s AddFieldsSpec) String() string { return projectFieldsString("$addFields", s.Fields) }

func (s UnwindSpec) String() string {
	if s.PreserveNullAndEmptyArrays {
		return fmt.Sprintf("$unwind {path:%q, preserveNullAndEmptyArrays:true}", "$"+s.Field)
	}
	return fmt.Sprintf("$unwind %q", "$"+s.Field)
}

func (s GroupSpec) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "$group {id:%s", s.Key)
	for _, a := range s.Accums {
		fmt.Fprintf(&b, ",%q:{%s:%s}", a.Name, a.Op, exprOrEmpty(a.Arg))
	}
	b.WriteByte('}')
	return b.String()
}

func (s LookupSpec) String() string {
	var b strings.Builder
	b.WriteString("$lookup {")
	if s.From != "" {
		fmt.Fprintf(&b, "%q:%q,", "from", s.From)
	}
	fmt.Fprintf(&b, `"localField":%q,"foreignField":"id","as":%q}`, s.LocalField, s.As)
	return b.String()
}

func (s FacetSpec) String() string {
	var b strings.Builder
	b.WriteString("$facet {")
	for i, name := range s.Names {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%q:[", name)
		for j := range s.Pipelines[i] {
			if j > 0 {
				b.WriteString(", ")
			}
			b.WriteString(stageString(s.Pipelines[i], j))
		}
		b.WriteByte(']')
	}
	b.WriteByte('}')
	return b.String()
}

func exprOrEmpty(e Expr) string {
	if e == nil {
		return "{}"
	}
	return e.String()
}

// MustParsePipeline is ParsePipeline that panics on error (tests).
func MustParsePipeline(pipeline any) Pipeline {
	p, err := ParsePipeline(pipeline)
	if err != nil {
		panic(err)
	}
	return p
}

// stageParsers is the pipeline grammar's stage vocabulary as data: the single
// source of truth for stage recognition. parseStage dispatches through it and
// Stages exports it — so the parser, its errors, and the advertised
// vocabulary cannot drift apart.
var stageParsers = map[string]func(*anyenc.Value) (StageSpec, error){
	"$match":     parseMatch,
	"$sort":      parseSortStage,
	"$skip":      parseSkip,
	"$limit":     parseLimit,
	"$count":     parseCount,
	"$project":   parseProject,
	"$addFields": parseAddFields,
	"$set":       parseAddFields, // alias
	"$unwind":    parseUnwind,
	"$group":     parseGroup,
	"$lookup":    parseLookup,
	"$merge":     parseMerge,
	"$out":       parseOut,
}

// $facet is registered in init: parseFacet recurses through parseStage, which
// reads stageParsers — a literal entry would be an initialization cycle.
func init() {
	stageParsers["$facet"] = parseFacet
}

// Stages returns the stage vocabulary accepted by the pipeline parser —
// every stage key ParsePipeline recognizes ($set is $addFields' alias),
// sorted and with the leading '$'. The slice is a fresh copy: callers may
// keep or mutate it. Use it to advertise the grammar (docs, error payloads)
// instead of hand-copying the list.
func Stages() []string {
	res := make([]string, 0, len(stageParsers))
	for name := range stageParsers {
		res = append(res, name)
	}
	sort.Strings(res)
	return res
}

// Accumulators returns the $group accumulator vocabulary, sorted and with the
// leading '$'. The slice is a fresh copy: callers may keep or mutate it.
func Accumulators() []string {
	res := append([]string(nil), accumOpNames[:]...)
	sort.Strings(res)
	return res
}

// ParsePipeline parses a JSON-ish aggregation pipeline (any input accepted by
// the same parser as Find conditions) into stage specs. The result is fully
// detached from the input value. Rejections are reported as *query.ParseError
// with Source "pipeline", whose Path's leading segment is the stage index
// ("1.$match.a.$gt"); see query.ParseError.
func ParsePipeline(pipeline any) (Pipeline, error) {
	if pipeline == nil {
		return nil, nil // empty pipeline: plain passthrough scan
	}
	if p, ok := pipeline.(Pipeline); ok {
		return p, nil
	}
	v, err := parser.Parse(pipeline)
	if err != nil {
		return nil, err
	}
