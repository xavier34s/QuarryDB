package query

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

func MustParseSort(sorts ...any) Sort {
	s, err := ParseSort(sorts...)
	if err != nil {
		panic(err)
	}
	return s
}

func ParseSort(sorts ...any) (Sort, error) {
	var result = make(Sorts, 0, len(sorts))
	for _, s := range sorts {
		switch v := s.(type) {
		case string:
			sf, err := parseSortString(v)
			if err != nil {
				return nil, err
			}
			result = append(result, sf)
		case Sort:
			if len(v.Fields()) == 0 {
				return nil, fmt.Errorf("sort interface must provide some fields")
			}
			result = append(result, v)
		default:
			return nil, fmt.Errorf("unexpected sort argument type: %T", s)
		}
	}
	if len(result) == 1 {
		return result[0], nil
	}
	return result, nil
}

func parseSortString(ss string) (Sort, error) {
	if t := strings.TrimLeft(ss, " \t\n\r"); strings.HasPrefix(t, "{") {
		return parseSortJSON(t)
	}
	res := &SortField{}
	if strings.HasPrefix(ss, "-") {
		res.Field = ss[1:]
		res.Reverse = true
		res.Path = strings.Split(ss[1:], ".")
	} else {
		res.Field = ss
		res.Path = strings.Split(ss, ".")
	}
	if len(res.Path) == 0 {
		return nil, fmt.Errorf("empty sort condition")
	}
	return res, nil
}

// parseSortJSON parses an object-form sort. Currently only the relevance
// projection {"<field>":{"$meta":"textScore"}} is supported, which orders
// full-text results by descending BM25 score. The field name is cosmetic.
func parseSortJSON(ss string) (Sort, error) {
	v, err := anyenc.ParseJson(ss)
	if err != nil {
		return nil, fmt.Errorf("invalid sort object: %w", err)
	}
	obj, err := v.Object()
	if err != nil {
		return nil, fmt.Errorf("sort object must be a JSON object")
	}
	var (
		ts    *TextScoreSort
		perr  error
		count int
	)
	obj.Visit(func(key []byte, val *anyenc.Value) {
		if perr != nil {
			return
		}
		count++
		mo, e := val.Object()
