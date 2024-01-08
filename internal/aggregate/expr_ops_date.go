package aggregate

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/query"
)

// dateUnit is a calendar/time unit accepted by the date operators.
type dateUnit uint8

const (
	unitYear dateUnit = iota
	unitQuarter
	unitMonth
	unitWeek
	unitDay
	unitHour
	unitMinute
	unitSecond
	unitMillisecond
)

var dateUnitNames = [...]string{
	"year", "quarter", "month", "week", "day", "hour", "minute", "second", "millisecond",
}

func (u dateUnit) String() string { return dateUnitNames[u] }

// dateUnitMs is the fixed millisecond span of the sub-month units; zero for
// the calendar units (year/quarter/month), which have no fixed length.
var dateUnitMs = [...]int64{0, 0, 0, 7 * dayMs, dayMs, 3600000, 60000, 1000, 1}

const dayMs = 86400000

// Mongo's $dateTrunc reference point 2000-01-01T00:00:00 (a Saturday), as a
// civil day serial and as millis.
const (
	refDays2000 = 10957
	refMs2000   = refDays2000 * dayMs
)

// dateYearMax bounds years handed to time.Date: within it neither the
// construction nor UnixMilli can overflow int64 (the millis range ends in
// year ±292278994); outside, the result is unrepresentable → null.
const dateYearMax = 292_000_000

var weekdayNames = [...]string{
	"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday",
}

// dateOpObject collects the named parameters of a date operator's object
// form. slots maps parameter name to destination; a non-object operand and
// unknown or duplicate keys are parse errors.
func dateOpObject(op string, v *anyenc.Value, slots map[string]**anyenc.Value) error {
	if v.Type() != anyenc.TypeObject {
		return &query.ParseError{Op: op, Reason: op + " requires an object"}
	}
	obj, _ := v.Object()
	var perr error
	obj.Visit(func(key []byte, item *anyenc.Value) {
		if perr != nil {
			return
		}
		slot, ok := slots[string(key)]
		if !ok {
			perr = atPath(&query.ParseError{
				Op:     op,
				Reason: "unknown " + op + " parameter: " + string(key),
			}, string(key))
			return
		}
		if *slot != nil {
			perr = atPath(&query.ParseError{
				Op:     op,
				Reason: "duplicate " + op + " parameter: " + string(key),
			}, string(key))
			return
		}
		*slot = item
	})
	return perr
}

// literalStringParam enforces the parse-time-literal contract of
// unit/timezone/startOfWeek: a plain string, not an expression — a deliberate
// divergence from Mongo, which accepts dynamic expressions here (see
// docs/aggregation.md).
func literalStringParam(op, name string, v *anyenc.Value) (string, error) {
	if v.Type() == anyenc.TypeString {
		s := string(v.GetStringBytes())
		if !strings.HasPrefix(s, "$") {
			return s, nil
		}
	}
	return "", atPath(&query.ParseError{
		Op:     op,
		Reason: op + " '" + name + "' must be a literal string (expressions are not supported)",
	}, name)
}

func parseDateUnit(op string, v *anyenc.Value) (dateUnit, error) {
	s, err := literalStringParam(op, "unit", v)
	if err != nil {
		return 0, err
	}
	for i, n := range dateUnitNames {
		if n == s {
			return dateUnit(i), nil
		}
	}
	return 0, atPath(&query.ParseError{
		Op:     op,
		Reason: "unknown " + op + " unit: " + s,
	}, "unit")
}

// resolveTimezone maps a literal timezone spelling to a *time.Location once
// at parse time: an Olson name ("Europe/Berlin") or a fixed offset ("+02:00",
// "-0500", "+02").
func resolveTimezone(op string, v *anyenc.Value) (*time.Location, string, error) {
	s, err := literalStringParam(op, "timezone", v)
	if err != nil {
		return nil, "", err
	}
	if s != "" {
		if s[0] == '+' || s[0] == '-' {
			if off, ok := fixedZoneOffset(s); ok {
				return time.FixedZone(s, off), s, nil
			}
		} else if loc, lerr := time.LoadLocation(s); lerr == nil {
			return loc, s, nil
		}
	}
	return nil, "", atPath(&query.ParseError{
		Op:     op,
		Reason: "unknown timezone: " + s,
	}, "timezone")
}

// fixedZoneOffset parses ±HH, ±HHMM and ±HH:MM into seconds east of UTC.
func fixedZoneOffset(s string) (seconds int, ok bool) {
	sign := 1
	if s[0] == '-' {
		sign = -1
	}
	rest := s[1:]
	var hh, mm string
	switch len(rest) {
	case 2:
		hh, mm = rest, "00"
	case 4:
		hh, mm = rest[:2], rest[2:]
	case 5:
		if rest[2] != ':' {
			return 0, false
		}
		hh, mm = rest[:2], rest[3:]
	default:
		return 0, false
	}
	h, ok1 := twoDigits(hh)
	m, ok2 := twoDigits(mm)
	if !ok1 || !ok2 || h > 23 || m > 59 {
		return 0, false
	}
	return sign * (h*3600 + m*60), true
}

func twoDigits(s string) (int, bool) {
	if len(s) != 2 || s[0] < '0' || s[0] > '9' || s[1] < '0' || s[1] > '9' {
