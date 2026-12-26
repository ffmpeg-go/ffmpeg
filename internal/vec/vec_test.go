// tests of the vectors
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or
// modify it under the terms of the GNU Lesser General Public
// License as published by the Free Software Foundation; either
// version 2.1 of the License, or (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the GNU
// Lesser General Public License for more details.

//go:build goexperiment.simd && (amd64 || arm64)

package vec

import (
	"encoding/binary"
	"go/parser"
	"go/token"
	"io/fs"
	"math"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// inputs is the random data for one test of all operations.
type inputs struct {
	bytes, moreBytes   [32]uint8
	words, moreWords   [16]int16
	ints, moreInts     [8]int32
	floats, moreFloats [8]float32
	indices            [8]uint32
}

// newInputs makes random data. Some values are at the limits of their types.
//
// Parameters:
//   - r: the random numbers.
func newInputs(r *rand.Rand) *inputs {
	var in inputs
	limits := []int32{math.MinInt32, math.MaxInt32, 0, -1, math.MinInt16, math.MaxInt16, math.MaxUint16, 1 << 16}
	number := func() int32 {
		if r.IntN(4) == 0 {
			return limits[r.IntN(len(limits))]
		}
		return int32(r.Uint32()) >> r.IntN(32)
	}
	for i := range in.bytes {
		in.bytes[i], in.moreBytes[i] = uint8(number()), uint8(number())
	}
	for i := range in.words {
		in.words[i], in.moreWords[i] = int16(number()), int16(number())
	}
	for i := range in.ints {
		in.ints[i], in.moreInts[i] = number(), number()
		in.floats[i], in.moreFloats[i] = float32(r.NormFloat64()*1e4), float32(r.IntN(9)-4)
		in.indices[i] = r.Uint32()
	}
	in.floats[r.IntN(8)] = in.moreFloats[r.IntN(8)]
	return &in
}

// limit returns the value in the range of a type with 16 bits that is the nearest one to v.
//
// Parameters:
//   - v: the value.
//   - low, high: the range.
func limit(v, low, high int32) int32 { return min(max(v, low), high) }

// compare shows an error if a vector does not have the calculated elements.
//
// Parameters:
//   - t: the test.
//   - name: the name of the operation.
//   - got: the elements of the vector.
//   - want: calculates the element with an index.
func compare[T uint8 | uint16 | int16 | int32 | uint32 | uint64 | int64](t *testing.T, name string, got []T, want func(i int) T) {
	t.Helper()
	for i, v := range got {
		if w := want(i); v != w {
			t.Errorf("%s: the element %d of %v is not %v", name, i, got, w)
			return
		}
	}
}

// compareFloats is [compare] for floating-point values. It compares the bits.
//
// Parameters: refer to compare.
func compareFloats(t *testing.T, name string, got Float32x8, want func(i int) float32) {
	t.Helper()
	var values [8]uint32
	got.ToBits().StoreArray(&values)
	compare(t, name, values[:], func(i int) uint32 { return math.Float32bits(want(i)) })
}

// TestOperations compares the operations that do not have the same meaning on all processors with plain calculations.
func TestOperations(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 500 {
		in := newInputs(r)
		testBytes(t, in)
		testWords(t, in)
		testInts(t, in)
		testFloats(t, in)
		ClearUpperHalves()
		if t.Failed() {
			return
		}
	}
}

// testBytes tests the operations for vectors of bytes.
//
// Parameters:
//   - t: the test.
//   - in: the data.
func testBytes(t *testing.T, in *inputs) {
	a, b := LoadUint8x32Array(&in.bytes), LoadUint8x32Array(&in.moreBytes)
	var bytes [32]uint8
	// permute is the model for the two operations.
	permute := func(i int) uint8 {
		if in.moreBytes[i] >= 128 {
			return 0
		}
		return in.bytes[i&^15+int(in.moreBytes[i]&15)]
	}
	a.PermuteOrZeroGrouped(b.BitsToInt8()).StoreArray(&bytes)
	compare(t, "PermuteOrZeroGrouped", bytes[:], permute)
	var half [16]uint8
	a.GetLo().PermuteOrZero(b.GetLo().BitsToInt8()).StoreArray(&half)
	compare(t, "PermuteOrZero", half[:], permute)
	a.ConcatShiftBytesRightGrouped(b, 5).StoreArray(&bytes)
	compare(t, "ConcatShiftBytesRightGrouped", bytes[:], func(i int) uint8 {
		if i&15 < 11 {
			return in.moreBytes[i+5]
		}
		return in.bytes[i-11]
	})
	var words [16]int16
	a.GetLo().BitsToInt8().ExtendToInt16().StoreArray(&words)
	compare(t, "ExtendToInt16", words[:], func(i int) int16 { return int16(int8(in.bytes[i])) })

	var sums [4]uint64
	a.SumOf8AbsDiff(b).StoreArray(&sums)
	compare(t, "SumOf8AbsDiff", sums[:], func(i int) (sum uint64) {
		for j := 8 * i; j < 8*i+8; j++ {
			sum += uint64(max(in.bytes[j], in.moreBytes[j]) - min(in.bytes[j], in.moreBytes[j]))
		}
		return sum
	})
	var extended [16]int16
	a.DotProductPairsSaturated(b.BitsToInt8()).StoreArray(&extended)
	compare(t, "DotProductPairsSaturated", extended[:], func(i int) int16 {
		product := func(i int) int32 { return int32(in.bytes[i]) * int32(int8(in.moreBytes[i])) }
		return int16(limit(product(2*i)+product(2*i+1), math.MinInt16, math.MaxInt16))
	})
	var wide [8]uint32
	a.GetLo().ExtendLo8ToUint32().StoreArray(&wide)
	compare(t, "ExtendLo8ToUint32", wide[:], func(i int) uint32 { return uint32(in.bytes[i]) })
}

// testWords tests the operations for vectors of 16-bit values.
//
// Parameters: refer to testBytes.
func testWords(t *testing.T, in *inputs) {
	a, b := LoadInt16x16Array(&in.words), LoadInt16x16Array(&in.moreWords)
	var words [16]int16
	a.MulHigh(b).StoreArray(&words)
	compare(t, "MulHigh", words[:], func(i int) int16 { return int16(int32(in.words[i]) * int32(in.moreWords[i]) >> 16) })
	var unsigned [16]uint16
	a.ToBits().MulHigh(b.ToBits()).StoreArray(&unsigned)
	compare(t, "MulHigh without signs", unsigned[:], func(i int) uint16 {
		return uint16(uint32(uint16(in.words[i])) * uint32(uint16(in.moreWords[i])) >> 16)
	})
	var ints [8]int32
	a.DotProductPairs(b).StoreArray(&ints)
	compare(t, "DotProductPairs", ints[:], func(i int) int32 {
		return int32(in.words[2*i])*int32(in.moreWords[2*i]) + int32(in.words[2*i+1])*int32(in.moreWords[2*i+1])
	})
	a.GetLo().ExtendToInt32().StoreArray(&ints)
	compare(t, "ExtendToInt32", ints[:], func(i int) int32 { return int32(in.words[i]) })
	a.InterleaveHiGrouped(b).StoreArray(&words)
	compare(t, "InterleaveHiGrouped", words[:], func(i int) int16 {
		return [2][16]int16{in.words, in.moreWords}[i&1][i&^7+4+i&7/2]
	})
}

// testInts tests the operations for vectors of 32-bit values.
//
// Parameters: refer to testBytes.
func testInts(t *testing.T, in *inputs) {
	a, b := LoadInt32x8Array(&in.ints), LoadInt32x8Array(&in.moreInts)
	pair := [2][8]int32{in.ints, in.moreInts}
	// source returns the element of a or b that has the position i after an operation that joins the two vectors in each half.
	source := func(i int) int32 { return pair[i&7/4][i&8/2+i&3] }
	var words [16]int16
	a.SaturateToInt16ConcatGrouped(b).StoreArray(&words)
	compare(t, "SaturateToInt16ConcatGrouped", words[:], func(i int) int16 { return int16(limit(source(i), math.MinInt16, math.MaxInt16)) })
	var unsigned [16]uint16
	a.SaturateToUint16ConcatGrouped(b).StoreArray(&unsigned)
	compare(t, "SaturateToUint16ConcatGrouped", unsigned[:], func(i int) uint16 { return uint16(limit(source(i), 0, math.MaxUint16)) })

	var ints [8]int32
	a.MulSign(b).StoreArray(&ints)
	compare(t, "MulSign", ints[:], func(i int) int32 {
		switch {
		case in.moreInts[i] < 0:
			return -in.ints[i]
		case in.moreInts[i] == 0:
			return 0
		}
		return in.ints[i]
	})
	var products [4]int64
	a.MulWidenEven(b).StoreArray(&products)
	compare(t, "MulWidenEven", products[:], func(i int) int64 { return int64(in.ints[2*i]) * int64(in.moreInts[2*i]) })
	a.Permute(LoadUint32x8Array(&in.indices)).StoreArray(&ints)
	compare(t, "Permute", ints[:], func(i int) int32 { return in.ints[in.indices[i]&7] })
	a.ConcatPermute128Scalars(3, 0, b).StoreArray(&ints)
	compare(t, "ConcatPermute128Scalars", ints[:], func(i int) int32 { return pair[1-i/4][4*(1-i/4)+i&3] })
	a.PermuteScalarsGrouped(2, 0, 3, 1).StoreArray(&ints)
	compare(t, "PermuteScalarsGrouped", ints[:], func(i int) int32 { return in.ints[i&4+[4]int{2, 0, 3, 1}[i&3]] })
	var mask uint8
	for i, v := range in.ints {
		if v > in.moreInts[i] {
			mask |= 1 << i
		}
	}
	if got := a.Greater(b).ToBits(); got != mask {
		t.Errorf("ToBits: %#x, not %#x", got, mask)
	}
}

// testFloats tests the operations for vectors of floating-point values.
//
// Parameters: refer to testBytes.
func testFloats(t *testing.T, in *inputs) {
	a, b := LoadFloat32x8Array(&in.floats), LoadFloat32x8Array(&in.moreFloats)
	compareFloats(t, "Max", a.Max(b), func(i int) float32 { return max(in.floats[i], in.moreFloats[i]) })
	compareFloats(t, "Min", a.Min(b), func(i int) float32 { return min(in.floats[i], in.moreFloats[i]) })
	var ints [8]int32
	a.Round().ConvertToInt32().StoreArray(&ints)
	compare(t, "Round and ConvertToInt32", ints[:], func(i int) int32 { return int32(math.RoundToEven(float64(in.floats[i]))) })
	for n := range 10 {
		part := make([]float32, n)
		if count := a.StorePart(part); count != min(n, 8) || !slices.Equal(part[:count], in.floats[:count]) {
			t.Errorf("StorePart: %d elements %v, not %v", count, part, in.floats)
		}
	}
}

// TestReshape checks that a change of the type of a vector keeps all bits in the order of a little-endian processor.
func TestReshape(t *testing.T) {
	var data [32]uint8
	for i := range data {
		data[i] = uint8(i * 7)
	}
	v := LoadUint8x32Array(&data)
	var words [16]uint16
	var ints [8]uint32
	var longs [4]uint64
	v.ReshapeToUint16s().StoreArray(&words)
	v.ReshapeToUint32s().StoreArray(&ints)
	v.ReshapeToUint64s().StoreArray(&longs)
	ClearUpperHalves()
	compare(t, "ReshapeToUint16s", words[:], func(i int) uint16 { return binary.LittleEndian.Uint16(data[2*i:]) })
	compare(t, "ReshapeToUint32s", ints[:], func(i int) uint32 { return binary.LittleEndian.Uint32(data[4*i:]) })
	compare(t, "ReshapeToUint64s", longs[:], func(i int) uint64 { return binary.LittleEndian.Uint64(data[8*i:]) })
}

// TestImports checks that each package with vectors also imports archsimd. If a package does not, the compiler cannot inline the
// methods of the vectors, and the package is much slower.
func TestImports(t *testing.T) {
	const layer, methods = `"github.com/avsuite-go/ffmpeg/internal/vec"`, `"simd/archsimd"`
	uses, imports := map[string]bool{}, map[string]bool{}
	err := filepath.WalkDir("../..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(path, "_vector.go") || entry.IsDir() {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			uses[filepath.Dir(path)] = uses[filepath.Dir(path)] || spec.Path.Value == layer
			imports[filepath.Dir(path)] = imports[filepath.Dir(path)] || spec.Path.Value == methods
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(uses) == 0 {
		t.Error("the test found no packages")
	}
	for directory, used := range uses {
		if used && !imports[directory] {
			t.Errorf("%s does not import %s", directory, methods)
		}
	}
}
