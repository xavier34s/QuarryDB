# Aggregation pipelines

quarrydb has a MongoDB-style aggregation framework: an ordered pipeline of
stages that filters, reshapes, unwinds, groups and sorts documents inside one
read-transaction snapshot. The leading part of the pipeline is compiled into a
regular query and executed by the access planner — secondary indexes, the
cost-based optimizer, full-text (`$text`) and vector sources all apply — and
only the stages the planner can't express run as streaming operators in Go.

```go
iter, err := coll.Aggregate(`[
    {"$match":  {"status": "published"}},
    {"$unwind": "$tags"},
    {"$group":  {"_id": "$tags", "n": {"$count": {}}, "lastEdit": {"$max": "$edited"}}},
    {"$sort":   {"n": -1}},
    {"$limit":  10}
]`).Iter(ctx)
defer iter.Close()
for iter.Next() {
    doc, _ := iter.Doc() // e.g. {"id":"go","n":42,"lastEdit":17498}
    ...
}
```

The pipeline is accepted in the same form as `Find()` filters: a JSON string,
`[]byte` (a **marshaled anyenc value**, not JSON text), `*anyenc.Value`, or
any JSON-marshalable Go value.

## 1. Stages

| Stage | Form | Notes |
|---|---|---|
| `$match` | `{"$match": <filter>}` | The full `Find()` filter language, including `$text` and `$knn` clauses, plus `$expr` (aggregation expressions as predicates — see section 2.1). |
| `$sort` | `{"$sort": {"a": 1, "b.c": -1}}` | 1 ascending, -1 descending; anyenc value order across types; missing sorts as null. Stable. |
| `$skip` / `$limit` | `{"$skip": 10}` / `{"$limit": 5}` | |
| `$count` | `{"$count": "n"}` | Terminal: emits the single document `{"n": <count>}`. |
| `$project` | `{"$project": {"a": 1, "b": "$x.y", "c": {"p": "$q"}}}` | Strictly explicit: only listed fields appear (`id` included **only if listed** — unlike Mongo's implicit `_id`). Exclusion (`"a": 0`) is not supported. Bare numbers and booleans are include flags (Mongo): `{"a": 5}` includes the stored field `a`; a literal number needs `{"$literal": 5}`. |
| `$addFields` / `$set` | `{"$addFields": {"b": "$x.y"}}` | Overlays computed fields; an expression evaluating to missing removes the field. All expressions are evaluated against the **stage input** (Mongo): a field added by the same stage is not visible to its sibling expressions. |
| `$unwind` | `"$tags"` or `{"path": "$tags", "preserveNullAndEmptyArrays": true}` | Default drops documents whose path is missing/null/empty; preserve emits them as-is (empty array: field removed). Non-array values pass through. |
| `$group` | see below | Hash aggregation. |
| `$lookup` | `{"$lookup": {"from"?: c, "localField": f, "foreignField": "id", "as": out}}` | Self-join point lookup on the primary key — see section 4. |
| `$facet` | `{"$facet": {"name": [stage...], ...}}` | Named sub-pipelines over one shared scan — see section 5. |
| `$out` | `{"$out": "coll"}` | Replaces the target collection's contents with the results — see section 6. Must be the last stage; not allowed inside `$facet`. |
| `$merge` | `{"$merge": {"into": c, "on"?: "id", "whenMatched"?: m, "whenNotMatched"?: n}}` or `{"$merge": "coll"}` | Upserts the results into the target by `id` — see section 6. Same placement rules as `$out`. |

Not supported in v1: cross-collection and pipeline-form `$lookup` (see
section 4), `$bucket`, exclusion projections,
nested (dotted) output field names, and compute expression operators beyond
the set of section 2 (`$dateToString`, `$toUpper`, ...) — the expression
parser rejects unknown operators explicitly so they can be added compatibly
later.

A pipeline that does not parse is rejected as a structured `*query.ParseError`
with `Source` `"pipeline"`: `Path` locates the failure inside the pipeline
document with the stage index as the leading segment (`"1.$match.a.$gt"`),
`Op` names the stage or operator at fault, and
`errors.Is(err, query.ErrUnknownOperator)` identifies vocabulary misses —
unknown stage, accumulator, or expression operator. The stage and accumulator
vocabularies are exported as data (`quarrydb.AggregateStages()`,
`quarrydb.AggregateAccumulators()`), so consumers advertising the grammar
never hand-copy the lists.

## 2. Expressions

Inside `$project`/`$addFields` values, `$group` keys and accumulator arguments:

- **Field references** — `"$a.b.c"` (dot paths into the document; FTS/$knn
  virtual fields work too: `"$_score"`, `"$_distance"`). Paths traverse
  arrays implicitly (Mongo field-path semantics): when a non-numeric segment
  meets an array, the remaining path is mapped over the array's **object**
  elements and the non-missing results are collected, in order, into an
  array — scalar/array elements and elements lacking the field are skipped
  (no null padding), and the result is an array even when nothing collects
  (`[]`, never missing). Collected values that are themselves arrays stay
  nested (no flattening), and traversal repeats at each array level along
  the path (`"$a.b.c"` through two array levels yields nested arrays). A
  terminal segment returns the value as is: `"$a"` naming an array is the
  whole array. Engine extension over Mongo: a **numeric** segment indexes an
  array (`"$a.0"` is `a`'s first element; out of range → missing) instead of
  collecting object fields named `"0"`.
- **Literals** — any non-`$` value; `{"$literal": "$kept-verbatim"}` escapes a
  literal that starts with `$`.
- **Document/array expressions** — `{"x": "$a", "y": 1}` and `["$a", 1]`
  evaluate their members (Mongo expression-context rules); a missing member is
  omitted from objects and becomes null in arrays.
- **Compute operators** — arithmetic, string, conditional and comparison
  expressions, composable to any depth:
  `{"$cond": [{"$lt": ["$a", 10]}, "low", {"$concat": ["$a", "!"]}]}`.

| Operator | Form | Notes |
|---|---|---|
| `$add`, `$multiply` | `{"$add": [e, ...]}` | Variadic; an empty operand list yields the identity (`0` / `1`). `$add` with exactly one dateTime operand among numbers shifts the date by their sum of millis; two dateTimes → `null`. `$multiply` is numeric-only. |
| `$subtract`, `$divide` | `{"$subtract": [a, b]}` | Exactly two operands. `$subtract`: `[date, date]` → millis number, `[date, number]` → date, `[number, date]` → `null`. `$divide` by zero → `null`. |
| `$abs` | `{"$abs": e}` | |
| `$round` | `{"$round": [x, place?]}` | Half to even (banker's: `1.5`→`2`, `2.5`→`2`); `place` in `[-20, 100]`, default `0`, negative rounds left of the decimal point. |
| `$concat` | `{"$concat": [e, ...]}` | String operands; an empty operand list yields `""`. |
| `$replaceOne` | `{"$replaceOne": {"input": e, "find": e, "replacement": e}}` | Replaces the **first** occurrence of `find` in `input`; no occurrence leaves `input` unchanged. All three required (object form only). An empty `find` matches at position 0 and prepends the replacement. Null/missing operands → `null` (as in Mongo); a non-string operand → `null` too (Mongo errors; regex `find` is not supported). |
| `$replaceAll` | `{"$replaceAll": {"input": e, "find": e, "replacement": e}}` | Replaces **every** occurrence of `find`, left to right, non-overlapping; replaced regions are not rescanned. Same contract as `$replaceOne` otherwise; an empty `find` prepends the replacement **once** (pinned; Mongo docs leave the case unstated). |
| `$split` | `{"$split": [string, delimiter]}` | Array of the substrings between delimiter occurrences: adjacent delimiters produce empty strings, no occurrence yields `[input]`. Exactly two operands; the delimiter must be a non-empty string — an empty **literal** delimiter is a parse error, a delimiter expression evaluating to `""` → `null` (Mongo errors at runtime; regex delimiters are not supported). |
| `$size` | `{"$size": e}` | Number of elements in the array operand. A null/missing or non-array operand → `null` (Mongo errors). `{"$size": {"$split": ["$notes", "\n"]}}` counts lines. |
