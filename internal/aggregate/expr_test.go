package aggregate

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

func evalExprOn(t *testing.T, exprJson string, doc *anyenc.Value) *anyenc.Value {
	t.Helper()
	e, err := ParseExpr(anyenc.MustParseJson(exprJson))
	require.NoError(t, err)
	v, err := e.Eval(&anyenc.Arena{}, doc)
	require.NoError(t, err)
	return v
}

func TestArithExprEval(t *testing.T) {
	doc := anyenc.MustParseJson(`{"a": 10, "b": 3, "s": "str", "z": 0, "nul": null}`)
	eval := func(t *testing.T, exprJson string) *anyenc.Value {
		return evalExprOn(t, exprJson, doc)
	}
	num := func(t *testing.T, exprJson string) float64 {
		v := eval(t, exprJson)
		require.Equal(t, anyenc.TypeNumber, v.Type())
		return v.GetFloat64()
	}
	null := func(t *testing.T, exprJson string) {
		v := eval(t, exprJson)
		require.NotNil(t, v)
		assert.Equal(t, anyenc.TypeNull, v.Type())
	}

	t.Run("nested composition", func(t *testing.T) {
		assert.Equal(t, float64(17), num(t, `{"$add": ["$a", {"$multiply": ["$b", 2]}, 1]}`))
	})
	t.Run("variadic and shorthand", func(t *testing.T) {
		assert.Equal(t, float64(24), num(t, `{"$multiply": [2, 3, 4]}`))
		assert.Equal(t, float64(10), num(t, `{"$add": "$a"}`))
		assert.Equal(t, float64(5), num(t, `{"$multiply": [5]}`))
	})
	t.Run("empty operand list yields the identity", func(t *testing.T) {
		assert.Equal(t, float64(0), num(t, `{"$add": []}`))
		assert.Equal(t, float64(1), num(t, `{"$multiply": []}`))
	})
	t.Run("subtract and divide", func(t *testing.T) {
		assert.Equal(t, float64(7), num(t, `{"$subtract": ["$a", "$b"]}`))
		assert.Equal(t, float64(2.5), num(t, `{"$divide": ["$a", 4]}`))
	})
	t.Run("divide by zero", func(t *testing.T) {
		null(t, `{"$divide": ["$a", 0]}`)
		null(t, `{"$divide": ["$a", "$z"]}`)
	})
	t.Run("null and missing propagate", func(t *testing.T) {
		null(t, `{"$add": ["$nope", 1]}`)
		null(t, `{"$add": ["$nul", 1]}`)
		null(t, `{"$subtract": [{"$literal": null}, 1]}`)
	})
	t.Run("non-finite result", func(t *testing.T) {
		null(t, `{"$multiply": [1e308, 10]}`)
		null(t, `{"$divide": [1e308, 1e-308]}`)
		// The overflowing nested expr is already null; it propagates.
		null(t, `{"$subtract": [{"$multiply": [1e308, 10]}, 1]}`)
	})
	t.Run("non-numeric operand", func(t *testing.T) {
		null(t, `{"$add": ["$s", 1]}`)
		null(t, `{"$multiply": [true, 2]}`)
	})
}

// TestArithDateEval pins date arithmetic in $add/$subtract: one dateTime
// among numbers shifts by their millis sum; [date,date] subtraction is a
// millis number; anything else with a date is null.
func TestArithDateEval(t *testing.T) {
	doc := anyenc.MustParseJson(`{"d1": {"$date": 1000}, "d2": {"$date": 2000}, "s": "x", "n": 5}`)
	date := func(t *testing.T, exprJson string, wantMs int64) {
		v := evalExprOn(t, exprJson, doc)
		require.Equal(t, anyenc.TypeDateTime, v.Type(), exprJson)
		ms, err := v.DateTimeMillis()
		require.NoError(t, err)
		assert.Equal(t, wantMs, ms, exprJson)
	}
	num := func(t *testing.T, exprJson string) float64 {
		v := evalExprOn(t, exprJson, doc)
		require.Equal(t, anyenc.TypeNumber, v.Type(), exprJson)
		return v.GetFloat64()
	}
	null := func(t *testing.T, exprJson string) {
		v := evalExprOn(t, exprJson, doc)
		require.NotNil(t, v, exprJson)
		assert.Equal(t, anyenc.TypeNull, v.Type(), exprJson)
	}

	t.Run("$add date plus numbers", func(t *testing.T) {
		date(t, `{"$add": ["$d1", 500]}`, 1500)
		date(t, `{"$add": [250, "$d1", 250]}`, 1500) // position-independent
		date(t, `{"$add": ["$d1"]}`, 1000)
		date(t, `{"$add": ["$d1", 0.9]}`, 1000) // fraction of a milli truncates
	})
	t.Run("$add nests", func(t *testing.T) {
		date(t, `{"$add": [{"$add": ["$d1", 200]}, 300]}`, 1500)
		v := evalExprOn(t, `{"$subtract": [{"$add": ["$d1", 500]}, "$d1"]}`, doc)
		assert.Equal(t, float64(500), v.GetFloat64())
	})
	t.Run("$add two dates is null", func(t *testing.T) {
		null(t, `{"$add": ["$d1", "$d2"]}`)
	})
	t.Run("$subtract date minus date", func(t *testing.T) {
		assert.Equal(t, float64(1000), num(t, `{"$subtract": ["$d2", "$d1"]}`))
		assert.Equal(t, float64(-1000), num(t, `{"$subtract": ["$d1", "$d2"]}`))
	})
	t.Run("$subtract date minus number", func(t *testing.T) {
		date(t, `{"$subtract": ["$d1", 250]}`, 750)
	})
	t.Run("fractional millis truncate toward zero", func(t *testing.T) {
		date(t, `{"$add": ["$d1", -1.9]}`, 999)
		date(t, `{"$subtract": ["$d1", 1.9]}`, 999)
	})
	t.Run("$subtract number minus date is null", func(t *testing.T) {
		null(t, `{"$subtract": [2000, "$d1"]}`)
	})
	t.Run("dates with non-numeric partners are null", func(t *testing.T) {
		null(t, `{"$add": ["$d1", "$s"]}`)
		null(t, `{"$subtract": ["$d1", "$s"]}`)
		null(t, `{"$subtract": ["$d1", "$nope"]}`)
	})
	t.Run("$multiply and $divide stay numeric-only", func(t *testing.T) {
		null(t, `{"$multiply": ["$d1", 2]}`)
		null(t, `{"$divide": ["$d1", 2]}`)
	})
}

// mustUTC parses an RFC3339 timestamp for date-operator expectations.
func mustUTC(t *testing.T, s string) time.Time {
	t.Helper()
	tm, err := time.Parse(time.RFC3339, s)
	require.NoError(t, err)
	return tm.UTC()
}

// evalDate evaluates exprJson expecting a dateTime and returns it as UTC.
func evalDate(t *testing.T, exprJson string, doc *anyenc.Value) time.Time {
	t.Helper()
	v := evalExprOn(t, exprJson, doc)
	require.Equal(t, anyenc.TypeDateTime, v.Type(), exprJson)
	ms, err := v.DateTimeMillis()
	require.NoError(t, err)
	return time.UnixMilli(ms).UTC()
}

func evalNull(t *testing.T, exprJson string, doc *anyenc.Value) {
	t.Helper()
	v := evalExprOn(t, exprJson, doc)
	require.NotNil(t, v, exprJson)
	assert.Equal(t, anyenc.TypeNull, v.Type(), exprJson)
}

func TestDateAddExprEval(t *testing.T) {
	doc := anyenc.MustParseJson(`{
		"jan31":  {"$date": "2026-01-31T10:30:00Z"},
		"leap":   {"$date": "2024-01-31T00:00:00Z"},
		"feb29":  {"$date": "2024-02-29T12:00:00Z"},
		"preDst": {"$date": "2026-03-28T12:00:00Z"},
		"preFall":  {"$date": "2026-10-24T10:00:00Z"},
		"postFall": {"$date": "2026-10-25T11:00:00Z"},
		"amb":    {"$date": "2026-10-24T00:30:00Z"},
		"mid":    {"$date": "2026-03-14T23:30:00Z"},
		"apollo": {"$date": "1969-07-20T20:17:00Z"},
		"mar31":  {"$date": "2026-03-31T00:00:00Z"},
		"n": 5, "s": "x", "nul": null}`)
	date := func(t *testing.T, exprJson, want string) {
		assert.Equal(t, mustUTC(t, want), evalDate(t, exprJson, doc), exprJson)
	}

	t.Run("fixed-span units", func(t *testing.T) {
		date(t, `{"$dateAdd": {"startDate": "$preDst", "unit": "hour", "amount": 5}}`,
			"2026-03-28T17:00:00Z")
		date(t, `{"$dateAdd": {"startDate": "$apollo", "unit": "week", "amount": 2}}`,
			"1969-08-03T20:17:00Z")
		date(t, `{"$dateAdd": {"startDate": "$preDst", "unit": "millisecond", "amount": 1500}}`,
			"2026-03-28T12:00:01.5Z")
	})
	t.Run("day and week are DST-aware in the operative timezone", func(t *testing.T) {
		// Berlin springs forward 2026-03-29 02:00 (a 23h day) and falls back
		// 2026-10-25 03:00 (a 25h day): +1 day preserves the local clock.
		date(t, `{"$dateAdd": {"startDate": "$preDst", "unit": "day", "amount": 1, "timezone": "Europe/Berlin"}}`,
			"2026-03-29T11:00:00Z") // local 13:00 → 13:00, 23 absolute hours
		date(t, `{"$dateAdd": {"startDate": "$preFall", "unit": "day", "amount": 1, "timezone": "Europe/Berlin"}}`,
			"2026-10-25T11:00:00Z") // local 12:00 → 12:00, 25 absolute hours
		date(t, `{"$dateAdd": {"startDate": "$postFall", "unit": "day", "amount": -1, "timezone": "Europe/Berlin"}}`,
			"2026-10-24T10:00:00Z") // negative amounts walk back DST-aware too
		date(t, `{"$dateAdd": {"startDate": "$preDst", "unit": "week", "amount": -1, "timezone": "Europe/Berlin"}}`,
			"2026-03-21T12:00:00Z")
		// Without a timezone the UTC day is a plain 24h span.
		date(t, `{"$dateAdd": {"startDate": "$preDst", "unit": "day", "amount": 1}}`,
			"2026-03-29T12:00:00Z")
	})
	t.Run("day landing on a repeated wall time takes the earlier pass", func(t *testing.T) {
		// Oct 24 02:30 CEST + 1 day is Oct 25 02:30, which occurs twice;
		// the earlier (CEST) instant is exactly 24h later.
		date(t, `{"$dateAdd": {"startDate": "$amb", "unit": "day", "amount": 1, "timezone": "Europe/Berlin"}}`,
			"2026-10-25T00:30:00Z")
	})
	t.Run("month clamps to the last day", func(t *testing.T) {
		// time.AddDate would normalize Jan 31 + 1 month to Mar 3.
		date(t, `{"$dateAdd": {"startDate": "$jan31", "unit": "month", "amount": 1}}`,
			"2026-02-28T10:30:00Z")
		date(t, `{"$dateAdd": {"startDate": "$leap", "unit": "month", "amount": 1}}`,
			"2024-02-29T00:00:00Z") // leap year keeps the 29th
	})
	t.Run("quarter and year clamp too", func(t *testing.T) {
		date(t, `{"$dateAdd": {"startDate": "$jan31", "unit": "quarter", "amount": 1}}`,
			"2026-04-30T10:30:00Z")
		date(t, `{"$dateAdd": {"startDate": "$feb29", "unit": "year", "amount": 1}}`,
			"2025-02-28T12:00:00Z")
	})
	t.Run("calendar math happens in the operative timezone", func(t *testing.T) {
		// 2026-03-14T23:30Z is already March 15 in Berlin; +1 month lands on
		// local April 15 00:30 CEST = 2026-04-14T22:30Z.
		date(t, `{"$dateAdd": {"startDate": "$mid", "unit": "month", "amount": 1, "timezone": "Europe/Berlin"}}`,
			"2026-04-14T22:30:00Z")
		date(t, `{"$dateAdd": {"startDate": "$mid", "unit": "month", "amount": 1}}`,
			"2026-04-14T23:30:00Z") // default UTC
	})
	t.Run("negative amounts", func(t *testing.T) {
		date(t, `{"$dateAdd": {"startDate": "$mar31", "unit": "month", "amount": -1}}`,
			"2026-02-28T00:00:00Z")
		date(t, `{"$dateAdd": {"startDate": "$apollo", "unit": "day", "amount": -1}}`,
			"1969-07-19T20:17:00Z")
	})
	t.Run("amount is an expression", func(t *testing.T) {
		date(t, `{"$dateAdd": {"startDate": "$preDst", "unit": "day", "amount": {"$add": [1, 1]}}}`,
			"2026-03-30T12:00:00Z")
	})
	t.Run("null on faults", func(t *testing.T) {
		evalNull(t, `{"$dateAdd": {"startDate": "$preDst", "unit": "day", "amount": 1.5}}`, doc)
		evalNull(t, `{"$dateAdd": {"startDate": "$nope", "unit": "day", "amount": 1}}`, doc)
		evalNull(t, `{"$dateAdd": {"startDate": "$nul", "unit": "day", "amount": 1}}`, doc)
		evalNull(t, `{"$dateAdd": {"startDate": "$s", "unit": "day", "amount": 1}}`, doc)
		evalNull(t, `{"$dateAdd": {"startDate": "$n", "unit": "day", "amount": 1}}`, doc)
		evalNull(t, `{"$dateAdd": {"startDate": "$preDst", "unit": "day", "amount": "$nope"}}`, doc)
		evalNull(t, `{"$dateAdd": {"startDate": "$preDst", "unit": "year", "amount": 1e18}}`, doc)
	})
}

func TestDateDiffExprEval(t *testing.T) {
	doc := anyenc.MustParseJson(`{
		"a2359": {"$date": "2026-01-01T23:59:00Z"},
		"b0001": {"$date": "2026-01-02T00:01:00Z"},
		"d0":    {"$date": "2026-01-31T00:00:00Z"},
		"d1":    {"$date": "2026-01-31T23:59:00Z"},
		"dstA":  {"$date": "2026-03-28T22:59:00Z"},
		"dstB":  {"$date": "2026-03-28T23:00:00Z"},
		"h1":    {"$date": "2026-03-29T00:30:00Z"},
		"h2":    {"$date": "2026-03-29T01:30:00Z"},
		"feb1":  {"$date": "2026-02-01T00:00:00Z"},
		"sat":   {"$date": "2026-01-03T12:00:00Z"},
		"sun":   {"$date": "2026-01-04T12:00:00Z"},
		"mon":   {"$date": "2026-01-05T12:00:00Z"},
		"pre":   {"$date": "1969-12-31T23:59:00Z"},
		"post":  {"$date": "1970-01-01T00:01:00Z"},
		"q1":    {"$date": "2026-03-31T23:00:00Z"},
		"q2":    {"$date": "2026-04-01T01:00:00Z"},
		"y1":    {"$date": "2025-12-31T00:00:00Z"},
		"y2":    {"$date": "2026-01-01T00:00:00Z"},
		"s": "x"}`)
	diff := func(t *testing.T, start, end, unit, extra string) float64 {
		j := `{"$dateDiff": {"startDate": "` + start + `", "endDate": "` + end + `", "unit": "` + unit + `"` + extra + `}}`
		v := evalExprOn(t, j, doc)
		require.Equal(t, anyenc.TypeNumber, v.Type(), j)
		return v.GetFloat64()
	}

	t.Run("boundary crossings, not elapsed time", func(t *testing.T) {
		assert.Equal(t, float64(1), diff(t, "$a2359", "$b0001", "day", ""))
		assert.Equal(t, float64(0), diff(t, "$d0", "$d1", "day", ""))
		assert.Equal(t, float64(1), diff(t, "$a2359", "$b0001", "hour", ""))
		assert.Equal(t, float64(2), diff(t, "$a2359", "$b0001", "minute", ""))
		assert.Equal(t, float64(120), diff(t, "$a2359", "$b0001", "second", ""))
		assert.Equal(t, float64(120000), diff(t, "$a2359", "$b0001", "millisecond", ""))
	})
	t.Run("negative when start is after end", func(t *testing.T) {
		assert.Equal(t, float64(-1), diff(t, "$b0001", "$a2359", "day", ""))
		assert.Equal(t, float64(-1), diff(t, "$feb1", "$d1", "month", ""))
	})
	t.Run("day boundaries are local midnights", func(t *testing.T) {
		// dstA/dstB straddle midnight in Berlin but not in UTC.
		assert.Equal(t, float64(1), diff(t, "$dstA", "$dstB", "day", `, "timezone": "Europe/Berlin"`))
		assert.Equal(t, float64(0), diff(t, "$dstA", "$dstB", "day", ""))
	})
	t.Run("hour boundaries are absolute across DST", func(t *testing.T) {
		// Berlin local 01:30 CET → 03:30 CEST spans one absolute hour.
		assert.Equal(t, float64(1), diff(t, "$h1", "$h2", "hour", `, "timezone": "Europe/Berlin"`))
		// Local calendar days still count once: Mar 28 23:59 → Mar 29 03:30.
		assert.Equal(t, float64(1), diff(t, "$dstA", "$h2", "day", `, "timezone": "Europe/Berlin"`))
	})
	t.Run("month, quarter, year", func(t *testing.T) {
		assert.Equal(t, float64(1), diff(t, "$d1", "$feb1", "month", ""))
		assert.Equal(t, float64(1), diff(t, "$q1", "$q2", "quarter", ""))
		// At +02:00 both instants are April 1 local: same quarter.
		assert.Equal(t, float64(0), diff(t, "$q1", "$q2", "quarter", `, "timezone": "+02:00"`))
		assert.Equal(t, float64(1), diff(t, "$y1", "$y2", "year", ""))
