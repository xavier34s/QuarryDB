package parser

import (
	"encoding/json"

	"github.com/valyala/fastjson"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

func Parse(v any) (*anyenc.Value, error) {
	switch vt := v.(type) {
	case *anyenc.Value:
		return vt, nil
	case *fastjson.Value:
