package query

import (
	"bytes"
	"sort"
	"strings"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/parser"
)

// modifierOps is the modifier grammar's operator vocabulary as data: the
// single source of truth for modifier recognition. parseModRoot dispatches
// through it and ModifierOperators exports it — so the parser, its errors,
// and the advertised vocabulary cannot drift apart.
var modifierOps = map[string]func(key []byte, val *anyenc.Value) (Modifier, error){
	"$set":      newSetModifier,
	"$unset":    newUnsetModifier,
	"$inc":      newIncModifier,
	"$rename":   newRenameModifier,
	"$pop":      newPopModifier,
	"$push":     newPushModifier,
	"$pull":     newPullModifier,
	"$pullAll":  newPullAllModifier,
	"$addToSet": newAddToSetModifier,
}

// ModifierOperators returns the operator vocabulary accepted by the modifier
// parser — every top-level '$'-key ParseModifier recognizes, sorted and with
// the leading '$'. The slice is a fresh copy: callers may keep or mutate it.
// Use it to advertise the grammar (docs, error payloads) instead of
// hand-copying the list.
func ModifierOperators() []string {
	res := make([]string, 0, len(modifierOps))
	for name := range modifierOps {
		res = append(res, name)
	}
	sort.Strings(res)
	return res
}

func MustParseModifier(modifier any) Modifier {
	res, err := ParseModifier(modifier)
	if err != nil {
		panic(err)
	}
	return res
}

// parseModifierPath validates a modifier field path and splits it on dots.
// Empty paths and empty segments are rejected before any walk reaches them:
// strings.Split("", ".") yields one empty segment, which would otherwise be a
// valid-looking lookup for a field with an empty name.
func parseModifierPath(op string, raw string) ([]string, error) {
	if raw == "" {
		return nil, &ParseError{Op: op, Reason: "field path must not be empty"}
	}
	parts := strings.Split(raw, ".")
	for _, part := range parts {
		if part == "" {
			return nil, &ParseError{Op: op, Reason: "field path " + raw + " contains an empty segment"}
		}
	}
	return parts, nil
}

// ParseModifier parses an update modifier document. Rejections are reported
// as *ParseError with Source "modifier"; see ParseError.
func ParseModifier(modifier any) (Modifier, error) {
	if m, ok := modifier.(Modifier); ok {
		return m, nil
	}

	v, err := parser.Parse(modifier)
	if err != nil {
		return nil, err
	}
	m, err := parseModRoot(v)
	if err != nil {
		return nil, withSource(err, "modifier")
	}
	return m, nil
}

func parseModRoot(v *anyenc.Value) (m Modifier, err error) {
	if v.Type() != anyenc.TypeObject {
		return nil, &ParseError{Reason: "modifier must be an object"}
	}
	obj, _ := v.Object()
	root := ModifierChain{}
	obj.Visit(func(key []byte, v *anyenc.Value) {
		if err != nil {
			return
		}
		create, ok := modifierOps[string(key)]
		if !ok {
			err = atPath(&ParseError{
				Op:     string(key),
				Reason: "unknown modifier: " + string(key),
				Err:    ErrUnknownOperator,
			}, string(key))
			return
		}
		var mods ModifierChain
		if mods, err = parseMod(string(key), v, create); err != nil {
			err = atPath(err, string(key))
			return
		}
		root = append(root, mods...)
	})
	if err != nil {
		return nil, err
	}
	if len(root) > 0 {
		return root, nil
	}
	return nil, &ParseError{Reason: "empty modifier"}
}

func parseMod(op string, v *anyenc.Value, create func(key []byte, val *anyenc.Value) (Modifier, error)) (root ModifierChain, err error) {
	if v.Type() != anyenc.TypeObject {
		return nil, &ParseError{Op: op, Reason: op + " must be an object of field paths"}
	}
	obj, _ := v.Object()
	obj.Visit(func(key []byte, v *anyenc.Value) {
		if err != nil {
			return
		}

		if bytes.HasPrefix(key, opBytesPrefix) {
			err = atPath(&ParseError{
				Op:     string(key),
				Reason: "unexpected operator " + string(key) + ", expected a field path",
			}, string(key))
			return
		}
		var mod Modifier
		if mod, err = create(key, v); err != nil {
			err = atPath(err, string(key))
			return
		}
		root = append(root, mod)
	})
	return
}

func newSetModifier(key []byte, v *anyenc.Value) (Modifier, error) {
	path, err := parseModifierPath("$set", string(key))
	if err != nil {
		return nil, err
	}
	return modifierSet{fieldPath: path, val: v}, nil
}

func newUnsetModifier(key []byte, _ *anyenc.Value) (Modifier, error) {
	path, err := parseModifierPath("$unset", string(key))
	if err != nil {
		return nil, err
	}
	return modifierUnset{fieldPath: path}, nil
}

func newIncModifier(key []byte, v *anyenc.Value) (Modifier, error) {
	if v.Type() != anyenc.TypeNumber {
		return nil, &ParseError{Op: "$inc", Reason: "$inc requires a numeric value, got " + v.String()}
	}
	path, err := parseModifierPath("$inc", string(key))
	if err != nil {
		return nil, err
	}
	return modifierInc{fieldPath: path, val: v.GetFloat64()}, nil
}

func newRenameModifier(key []byte, v *anyenc.Value) (Modifier, error) {
	path, err := parseModifierPath("$rename", string(key))
	if err != nil {
		return nil, err
	}
	stringBytes, err := v.StringBytes()
	if err != nil {
		return nil, &ParseError{Op: "$rename", Reason: "$rename requires a string target field path, got " + v.String(), Err: err}
	}
	target, err := parseModifierPath("$rename", string(stringBytes))
	if err != nil {
		return nil, err
	}
	return modifierRename{fieldPath: path, val: target}, nil
}

func newPopModifier(key []byte, v *anyenc.Value) (Modifier, error) {
	value, err := v.Int()
	if err != nil || (value != 1 && value != -1) {
		return nil, &ParseError{Op: "$pop", Reason: "$pop must be 1 (last) or -1 (first), got " + v.String(), Err: err}
	}
	path, err := parseModifierPath("$pop", string(key))
	if err != nil {
		return nil, err
	}
	return modifierPop{fieldPath: path, val: value}, nil
}

func newPushModifier(key []byte, v *anyenc.Value) (Modifier, error) {
	path, err := parseModifierPath("$push", string(key))
	if err != nil {
		return nil, err
	}
	return modifierPush{fieldPath: path, val: v}, nil
}

func newPullModifier(key []byte, v *anyenc.Value) (Modifier, error) {
	path, err := parseModifierPath("$pull", string(key))
	if err != nil {
		return nil, err
	}
	pull := modifierPull{fieldPath: path}
	if v.Type() == anyenc.TypeObject {
		// An object operand is a condition, as in Mongo; a malformed one is a
		// rejection, NOT a literal-equality fallback — a swallowed error here
		// makes the same bytes mean different pulls across library versions.
		if pull.filter, err = parseCompObj(v); err != nil {
			return nil, err
		}
		return pull, nil
	}
	pull.val = v
	return pull, nil
}

func newPullAllModifier(key []byte, v *anyenc.Value) (Modifier, error) {
	removedValues, err := v.Array()
	if err != nil {
		return nil, &ParseError{Op: "$pullAll", Reason: "$pullAll must be an array, got " + v.String(), Err: err}
	}
	path, err := parseModifierPath("$pullAll", string(key))
	if err != nil {
		return nil, err
	}
	return modifierPullAll{fieldPath: path, removedValues: removedValues}, nil
}

func newAddToSetModifier(key []byte, v *anyenc.Value) (Modifier, error) {
	path, err := parseModifierPath("$addToSet", string(key))
	if err != nil {
		return nil, err
	}
	return modifierAddToSet{fieldPath: path, val: v}, nil
}
