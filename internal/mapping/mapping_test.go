package mapping

import (
	"errors"
	"math"
	"testing"

	. "github.com/dubi-project/dubi-go/base"
)

// noEnv has no registered types or codecs.
type noEnv struct{}

func (noEnv) Type(string) (func(Any, Var) bool, func(Any, Var) Any, bool) { return nil, nil, false }
func (noEnv) Decode(string, any) (any, error)                             { return nil, errors.New("no codec") }
func (noEnv) Encode(string, any) (any, error)                             { return nil, errors.New("no codec") }

func TestIntegerConversionPreservesValuesAndBounds(t *testing.T) {
	type namedFloat float64
	for _, test := range []struct {
		name, kind  string
		input, want any
	}{
		{"float64", "int64", float64(1000000), int64(1000000)},
		{"float32", "int64", float32(1000000), int64(1000000)},
		{"named float", "int64", namedFloat(1000000), int64(1000000)},
		{"negative", "int64", float64(-1000000), int64(-1000000)},
		{"integer string", "int64", "1000000", int64(1000000)},
		{"max signed integer", "int64", int64(math.MaxInt64), int64(math.MaxInt64)},
		{"max unsigned integer", "uint64", uint64(math.MaxUint64), uint64(math.MaxUint64)},
		{"exact large float", "int64", math.Nextafter(0x1p63, 0), int64(9223372036854774784)},
		{"exact large unsigned float", "uint64", math.Nextafter(0x1p64, 0), uint64(18446744073709549568)},
		{"signed minimum", "int64", float64(-0x1p63), int64(math.MinInt64)},
		{"small signed boundary", "int8", float64(127), int64(127)},
		{"small unsigned boundary", "uint8", float64(255), uint64(255)},
		{"negative zero", "uint64", math.Copysign(0, -1), uint64(0)},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := convert(noEnv{}, test.kind, test.input, &Var{})
			if err != nil || got != test.want {
				t.Fatalf("convert(%s, %v) = %#v, %v; want %#v", test.kind, test.input, got, err, test.want)
			}
		})
	}
}

func TestIntegerConversionRejectsFractionalAndOutOfRangeValues(t *testing.T) {
	for _, test := range []struct {
		name, kind string
		input      any
	}{
		{"fraction", "int64", 1000000.5},
		{"unsigned fraction", "uint64", 1000000.5},
		{"small fraction", "int64", 0.000001},
		{"signed overflow", "int64", float64(0x1p63)},
		{"unsigned overflow", "uint64", float64(0x1p64)},
		{"int8 overflow", "int8", float64(128)},
		{"uint8 overflow", "uint8", float64(256)},
		{"negative unsigned", "uint64", float64(-1)},
		{"NaN", "int64", math.NaN()},
		{"infinity", "int64", math.Inf(1)},
		{"fraction string", "int64", "1.5"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got, err := convert(noEnv{}, test.kind, test.input, &Var{}); err == nil {
				t.Fatalf("convert(%s, %v) accepted invalid integer: %#v", test.kind, test.input, got)
			}
		})
	}
}
