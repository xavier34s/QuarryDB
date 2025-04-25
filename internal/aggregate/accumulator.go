package aggregate

import (
	"bytes"
	"fmt"
	"unsafe"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/anyenc/anyencutil"
)

// Accumulator folds the per-row values of one $group output field.
//
// Step receives the already-evaluated argument expression (nil = missing);
// the value is transient — valid only during the call — so implementations
// retain data by marshaling into self-owned buffers. Finalize is called once,
// after the upstream drain; results may be allocated on out or on an
// accumulator-owned parser (the stage consumes the result before the next
// emit either way).
type Accumulator interface {
	Step(val *anyenc.Value) error
	Finalize(out *anyenc.Arena) (*anyenc.Value, error)
}

// accFactory creates one accumulator instance for a new group; mem is the
// pipeline run's retained-bytes account.
type accFactory func(mem *MemAccount) Accumulator

// makeAccFactories compiles accumulator specs into per-group instance factories.
func makeAccFactories(specs []AccumSpec, limits Limits) []accFactory {
	res := make([]accFactory, len(specs))
	for i, spec := range specs {
		switch spec.Op {
		case AccumSum:
			res[i] = func(*MemAccount) Accumulator { return &sumAcc{} }
		case AccumAvg:
			res[i] = func(*MemAccount) Accumulator { return &avgAcc{} }
		case AccumCount:
			res[i] = func(*MemAccount) Accumulator { return &countAcc{} }
		case AccumMin:
			res[i] = func(*MemAccount) Accumulator { return &minMaxAcc{} }
		case AccumMax:
			res[i] = func(*MemAccount) Accumulator { return &minMaxAcc{isMax: true} }
		case AccumFirst:
			res[i] = func(*MemAccount) Accumulator { return &firstLastAcc{first: true} }
		case AccumLast:
			res[i] = func(*MemAccount) Accumulator { return &firstLastAcc{} }
		case AccumPush:
			res[i] = func(mem *MemAccount) Accumulator {
				return &pushAcc{maxLen: limits.MaxAccumArrayLen, mem: mem}
			}
		case AccumAddToSet:
			res[i] = func(mem *MemAccount) Accumulator {
				return &pushAcc{maxLen: limits.MaxAccumArrayLen, mem: mem, seen: make(map[string]struct{})}
			}
		default:
			panic(fmt.Errorf("aggregate: unknown accumulator op: %d", spec.Op))
		}
	}
	return res
}

// sumAcc implements $sum: IEEE 754 float64 addition over numeric inputs;
// non-numbers and missing are ignored; an empty sum is 0 (Mongo semantics).
type sumAcc struct {
	sum float64
}

func (a *sumAcc) Step(val *anyenc.Value) error {
	if val != nil && val.Type() == anyenc.TypeNumber {
		a.sum += val.GetFloat64()
	}
	return nil
}

func (a *sumAcc) Finalize(out *anyenc.Arena) (*anyenc.Value, error) {
	return out.NewNumberFloat64(a.sum), nil
}
