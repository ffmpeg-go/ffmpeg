// dav1d, tests of the functions that use the most time
// Copyright © 2018-2021, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

package dav1d

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
)

// kernelStride is the number of samples in a row of the test pictures.
const kernelStride = 160

// randomSamples returns samples that are random, or that are mostly the smallest and the largest value, or that are similar.
//
// Parameters:
//   - random: the source of the numbers.
//   - size: the number of samples.
//   - most: the largest value.
func randomSamples[P int16 | sample](random *rand.Rand, size, most int) []P {
	pix, kind := make([]P, size), random.IntN(4)
	base := random.IntN(most - 15)
	for i := range pix {
		switch kind {
		case 0:
			pix[i] = P(random.IntN(most + 1))
		case 1:
			pix[i] = P(random.IntN(2) * most)
		default:
			pix[i] = P(base + random.IntN(1<<(3*kind-5)))
		}
	}
	return pix
}

// randomTaps returns an interpolation filter, or nil.
//
// Parameters:
//   - random: the source of the numbers.
//   - size: the size of the block in the direction of the filter.
func randomTaps(random *rand.Rand, size int) *[8]int8 {
	if random.IntN(3) == 0 {
		return nil
	}
	return tapsFor(uint8(random.IntN(4)), size, 1+random.IntN(15))
}

// kernelCase calls the functions of a table with random input.
type kernelCase[P sample] struct {
	random *rand.Rand
	depth  uint
	most   int
}

// size returns the random size of a block.
func (c *kernelCase[P]) size() int { return 4 << c.random.IntN(6) }

// interpolation returns a random block of a reference. The end of the samples is sometimes the end of the block.
func (c *kernelCase[P]) interpolation() *interpolation[P] {
	s := &interpolation[P]{stride: kernelStride, width: c.size(), height: c.size(), most: int32(c.most)}
	s.src = randomSamples[P](c.random, kernelStride*(s.height+6)+s.width+7+c.random.IntN(2)*vectorPadding, c.most)
	s.across, s.down = randomTaps(c.random, s.width), randomTaps(c.random, s.height)
	return s
}

// mixture returns random predictions.
func (c *kernelCase[P]) mixture() *mixture[P] {
	m := &mixture[P]{stride: kernelStride, width: c.size(), height: c.size(), most: int32(c.most)}
	for _, list := range []*[]int16{&m.first, &m.second} {
		s := c.interpolation()
		s.width, s.height = m.width, m.height
		s.src = randomSamples[P](c.random, kernelStride*(s.height+7)+vectorPadding, c.most)
		*list = make([]int16, m.width*m.height+16)
		prepare(*list, s, new(middle))
	}
	return m
}

// directional returns a random block for the directional filter.
//
// Parameters:
//   - src: the samples. The distance between two rows is kernelStride.
//   - start: the position of the block.
func (c *kernelCase[P]) directional(src []int16, start int) *directionalBlock[P] {
	var memory strip
	memory.reset(kernelStride - 16)
	extra, small := c.depth-8, uint(c.random.IntN(2))
	return &directionalBlock[P]{
		stride: kernelStride, src: src, start: start, sourceStride: kernelStride, steps: memory.steps[c.random.IntN(8):],
		width: 8 >> small, height: 8 >> (small & uint(c.random.IntN(2))), depth: c.depth,
		strengths: strengths{
			int32(c.random.IntN(16) << extra), []int32{0, 1, 2, 4}[c.random.IntN(4)] << extra, uint(2+c.random.IntN(5)) + extra,
		},
	}
}

// restoration returns a random unit for the restoration filters.
func (c *kernelCase[P]) restoration() *restorationBlock[P] {
	b := &restorationBlock[P]{
		stride: kernelStride, sourceStride: kernelStride, width: 1 + c.random.IntN(140), height: 1 + c.random.IntN(stripeRows),
		unit: new(restorationUnit), depth: c.depth, most: int32(c.most),
	}
	b.src = randomSamples[int16](c.random, kernelStride*(b.height+6)+vectorPadding, c.most)
	for _, taps := range []*[3]int8{&b.unit.horizontal, &b.unit.vertical} {
		*taps = [3]int8{int8(c.random.IntN(16) - 5), int8(c.random.IntN(32) - 23), int8(c.random.IntN(64) - 17)}
	}
	b.unit.set = uint8(c.random.IntN(16))
	b.unit.weights = [2]int8{int8(c.random.IntN(128) - 96), int8(c.random.IntN(128) - 32)}
	return b
}

// edges returns random edges. Many of the samples of the test pictures are in flat areas.
func (c *kernelCase[P]) edges() *edgeRun[P] {
	r := &edgeRun[P]{
		start: 8*kernelStride + 8, along: 1, across: kernelStride, levels: make([][2]uint8, 64), index: 32, alongLevels: 1, acrossLevels: 32,
		sizes: []*[3]int{&lumaSizes, &chromaSizes}[c.random.IntN(2)], limits: new(edgeLimits), most: int32(c.most),
	}
	if c.random.IntN(2) == 0 {
		r.along, r.across = r.across, r.along
	}
	r.limits.set(c.random.IntN(8))
	for i := range r.levels {
		r.levels[i][0] = uint8(c.random.IntN(2) * c.random.IntN(64))
	}
	for i := range 1 + c.random.IntN(32) {
		if class := c.random.IntN(4); class < 3 {
			r.masks[class] |= 1 << uint(i)
		}
	}
	return r
}

// coefficients returns random coefficients for a transform, its size and its type.
func (c *kernelCase[P]) coefficients() (values residual, size, kind int) {
	r := c.random
	size = r.IntN(transformSizes)
	d := &transformDimensions[size]
	kinds := transformTypes
	if largest := max(d.log2Width, d.log2Height); largest > size32x32 {
		kinds = 1
	} else if largest == size32x32 {
		kinds = 2
	}
	if kind = r.IntN(kinds); kinds == 2 {
		kind *= identityIdentity
	}
	if size == size4x4 && r.IntN(8) == 0 {
		kind = walshWalsh
	}
	order := scanOrders[size]
	values.values, values.last = make([]int32, len(order)), min(r.IntN(len(order)), r.IntN(len(order)), r.IntN(len(order)))
	for i := range values.last + 1 {
		position := order[i]
		switch rows := min(4<<d.log2Height, 32); transformClasses[kind] {
		case classHorizontal:
			position = uint16(i)
		case classVertical:
			position = uint16(i/(4<<d.log2Width) + i%(4<<d.log2Width)*rows)
		}
		// The energy of a usual block is not larger than the energy of the samples.
		values.values[position] = int32(r.NormFloat64() * float64(c.most*4) / math.Sqrt(float64(1+i)))
	}
	return values, size, kind
}

// residual is the input of a transform. The last field is the number of the last coefficient in the order of the bitstream.
type residual struct {
	values []int32
	last   int
}

// grain returns a random block for the film grain.
func (c *kernelCase[P]) grain() *grainBlockOf[P] {
	r, small := c.random, uint(c.random.IntN(2))
	b := &grainBlockOf[P]{
		grainMaker: &grainMaker{grainData: &grainData{fromLuma: r.IntN(3) == 0, scaleShift: 8 + r.IntN(4)}, depth: c.depth},
		plane:      1, smallX: small, x: grainBlock >> small * r.IntN(3), width: 1 + r.IntN(grainBlock>>small), most: int32(c.most),
	}
	b.chromaLumaGain[0], b.chromaGain[0], b.chromaOffset[0] = r.IntN(256)-128, r.IntN(256)-128, r.IntN(512)-256
	b.lumaWidth = (b.x+b.width)<<small - r.IntN(2)*int(small)
	return b
}

// testKernels compares the vector code for a type of samples with the plain code.
//
// Parameters:
//   - t: the test.
//   - all: the versions.
//   - depths: the numbers of bits in a sample.
func testKernels[P sample](t *testing.T, all func(func(string, kernels[P]) bool), depths []uint) {
	plain := plainKernels[P]()
	for name, k := range all {
		c := kernelCase[P]{random: rand.New(rand.NewPCG(1, 2))}
		random, memory := c.random, new(restorer)
		for i := range 300 {
			c.depth = depths[i%len(depths)]
			c.most = 1<<c.depth - 1
			// check calls a function of the two versions with the same samples.
			check := func(what string, call func(k *kernels[P], pix []P)) {
				t.Helper()
				got := randomSamples[P](random, kernelStride*136, c.most)
				want := slices.Clone(got)
				call(&k, got)
				call(&plain, want)
				for i, v := range want {
					if got[i] != v {
						t.Fatalf("%s, %s, %d bits: sample %d, %d is %d, not %d", name, what, c.depth, i%kernelStride, i/kernelStride, got[i], v)
					}
				}
			}
			at := random.IntN(7)*kernelStride + random.IntN(16)
			var rows middle

			s := c.interpolation()
			check("interpolate", func(k *kernels[P], pix []P) { k.interpolate(pix[at:], kernelStride, s, &rows) })
			got, want := make([]int16, s.width*s.height+16), make([]int16, s.width*s.height+16)
			k.prepare(got, s, &rows)
			plain.prepare(want, s, &rows)
			if size := s.width * s.height; !slices.Equal(got[:size], want[:size]) {
				t.Fatalf("%s, %dx%d, %d bits: the prepared prediction is different", name, s.width, s.height, c.depth)
			}

			m, weight := c.mixture(), int32(random.IntN(17))
			weights := make([]uint8, m.width*m.height)
			for i := range weights {
				weights[i] = uint8(random.IntN(65))
			}
			check("average", func(k *kernels[P], pix []P) { m.dst = pix[at:]; k.average(m, weight) })
			check("combine", func(k *kernels[P], pix []P) { m.dst = pix[at:]; k.combine(m, weights) })
			if m.width*m.height >= 64 {
				k.findWeights(m, weights)
				found := slices.Clone(weights)
				if plain.findWeights(m, weights); !slices.Equal(found, weights) {
					t.Fatalf("%s, %d bits: the weights are different", name, c.depth)
				}
			}
			other, size := randomSamples[P](random, kernelStride*136, c.most), 2<<random.IntN(5)
			check("blend", func(k *kernels[P], pix []P) {
				k.blend(pix[at:], kernelStride, other, weights, m.width, m.height, kernelStride, 1, m.width)
				k.blend(pix[at:], kernelStride, other, overlapWeights[size:], size*3>>2, m.height, kernelStride, 1, 0)
				k.blend(pix[at:], kernelStride, other, overlapWeights[size:], m.width, size*3>>2, kernelStride, 0, 1)
			})

			strip, start := randomSamples[int16](random, kernelStride*12, c.most), 2*kernelStride+2+random.IntN(100)
			extra := c.depth - 8
			direction, variance := k.findDirection(strip[start:], kernelStride, extra)
			if d, v := findDirection(strip[start:], kernelStride, extra); direction != d || variance != v {
				t.Fatalf("%s, %d bits: the direction is %d with %d, not %d with %d", name, c.depth, direction, variance, d, v)
			}
			for i := range strip {
				if row, x := i/kernelStride, i%kernelStride; random.IntN(4) == 0 && (row < 2 || row > 9 || x < start%kernelStride) {
					strip[i] = noSample
				}
			}
			b := c.directional(strip, start)
			check("directional filter", func(k *kernels[P], pix []P) { b.dst = pix[at:]; k.filterAlong(b) })

			u := c.restoration()
			check("Wiener filter", func(k *kernels[P], pix []P) { u.dst = pix[at:]; k.wiener(memory, u) })
			check("guided filter", func(k *kernels[P], pix []P) { u.dst = pix[at:]; k.guided(memory, u) })

			e := c.edges()
			check("edges", func(k *kernels[P], pix []P) { e.pix = pix; k.filterRun(e) })

			coefficients, size, kind := c.coefficients()
			check("transform", func(k *kernels[P], pix []P) {
				values := slices.Clone(coefficients.values)
				k.addTransform(pix[at:], kernelStride, values, coefficients.last, size, kind, int32(c.most), new(transformBuffer))
				if slices.Max(values) != 0 || slices.Min(values) != 0 {
					t.Fatalf("%s: some coefficients are not zero after the transform", name)
				}
			})

			g, line, noise := c.grain(), randomSamples[P](random, 2*grainBlock*3+vectorPadding, c.most), new([grainBlock]int16)
			for i := range noise {
				noise[i] = int16(random.IntN(c.most+1) - c.most/2 - 1)
				g.scales[i] = int16(random.IntN(256))
			}
			check("noise", func(k *kernels[P], pix []P) { k.addNoise(g, pix[at:], line, noise) })
			k.findIndexes(g, line[1:], line)
			indexes := g.indexes
			if plain.findIndexes(g, line[1:], line); indexes != g.indexes {
				t.Fatalf("%s, %d bits: the positions for the grain are different", name, c.depth)
			}
		}
	}
}

// TestKernels compares the vector code with the plain code.
func TestKernels(t *testing.T) {
	t.Run("bytes", func(t *testing.T) { t.Parallel(); testKernels(t, byteKernels.All(), []uint{8}) })
	t.Run("words", func(t *testing.T) { t.Parallel(); testKernels(t, wordKernels.All(), []uint{10, 12}) })
}

// benchmarkKernels measures the speed of all versions for a type of samples.
//
// Parameters:
//   - b: the benchmark.
//   - all: the versions.
//   - depth: the number of bits in a sample.
func benchmarkKernels[P sample](b *testing.B, all func(func(string, kernels[P]) bool), depth uint) {
	c := kernelCase[P]{random: rand.New(rand.NewPCG(1, 2)), depth: depth, most: 1<<depth - 1}
	dst, rows, memory := randomSamples[P](c.random, kernelStride*136, c.most), new(middle), new(restorer)
	taps, prepared := tapsFor(tapsRegular, 64, 5), make([]int16, 64*64)
	block := func(size int, across, down *[8]int8) *interpolation[P] {
		src := randomSamples[P](c.random, kernelStride*80, c.most)
		return &interpolation[P]{src: src, stride: kernelStride, width: size, height: size, across: across, down: down, most: int32(c.most)}
	}
	rowsOnly, columnsOnly, large, small := block(64, taps, nil), block(64, nil, taps), block(64, taps, taps), block(8, taps, taps)
	pair := &mixture[P]{dst: dst, stride: kernelStride, first: prepared, second: prepared, width: 16, height: 16, most: int32(c.most)}
	weights := make([]uint8, 16*16)
	strip := randomSamples[int16](c.random, kernelStride*12, c.most)
	along, unit := c.directional(strip, 2*kernelStride+2), c.restoration()
	along.dst, along.width, along.height, along.primary, along.secondary = dst, 8, 8, 4, 2
	unit.dst, unit.width, unit.height = dst, 64, 64
	unit.src = randomSamples[int16](c.random, kernelStride*70+vectorPadding, c.most)
	edges, grain, noise := c.edges(), c.grain(), new([grainBlock]int16)
	edges.masks, edges.sizes, edges.pix = [3]uint32{0xF, 0xF0, 0xF00}, &lumaSizes, make([]P, kernelStride*136)
	for i := range edges.levels {
		edges.levels[i][0] = 30
	}
	grain.width, grain.lumaWidth = 16, kernelStride
	buffer, values := new(transformBuffer), make([]int32, 32*32)
	// transform returns a call for a transform. The first coefficients have values.
	transform := func(k *kernels[P], size, kind, last int) func() {
		return func() {
			for i, position := range scanOrders[size][:last+1] {
				values[position] = int32(100 - i%200)
			}
			k.addTransform(dst, kernelStride, values, last, size, kind, int32(c.most), buffer)
		}
	}
	for name, k := range all {
		for _, c := range []struct {
			what string
			call func()
		}{
			{"cosine 4x4", transform(&k, size4x4, cosineCosine, 8)},
			{"sine 8x8", transform(&k, size8x8, sineSine, 20)},
			{"cosine 16x16", transform(&k, size16x16, cosineCosine, 40)},
			{"cosine 32x32", transform(&k, size32x32, cosineCosine, 100)},
			{"cosine 64x64", transform(&k, size64x64, cosineCosine, 100)},
			{"mean 16x16", transform(&k, size16x16, cosineCosine, 0)},
			{"filter rows 64x64", func() { k.prepare(prepared, rowsOnly, rows) }},
			{"filter columns 64x64", func() { k.prepare(prepared, columnsOnly, rows) }},
			{"filter both 64x64", func() { k.interpolate(dst, kernelStride, large, rows) }},
			{"filter both 8x8", func() { k.interpolate(dst, kernelStride, small, rows) }},
			{"average 16x16", func() { k.average(pair, 8) }},
			{"combine 16x16", func() { k.combine(pair, weights) }},
			{"find weights 16x16", func() { k.findWeights(pair, weights) }},
			{"blend 16x16", func() { k.blend(dst, kernelStride, dst, weights, 16, 16, kernelStride, 1, 16) }},
			{"find direction 8x8", func() { k.findDirection(strip[2*kernelStride:], kernelStride, 0) }},
			{"directional filter 8x8", func() { k.filterAlong(along) }},
			{"Wiener filter 64x64", func() { k.wiener(memory, unit) }},
			{"guided filter 64x64", func() { k.guided(memory, unit) }},
			{"48 samples of edges", func() { k.filterRun(edges) }},
			{"positions for grain 16x1", func() { k.findIndexes(grain, dst, dst) }},
			{"noise 16x1", func() { k.addNoise(grain, dst, dst, noise) }},
		} {
			b.Run(c.what+"/"+name, func(b *testing.B) {
				for b.Loop() {
					c.call()
				}
			})
		}
	}
}

// BenchmarkKernels measures the speed of all versions.
func BenchmarkKernels(b *testing.B) {
	b.Run("8 bits", func(b *testing.B) { benchmarkKernels(b, byteKernels.All(), 8) })
	b.Run("10 bits", func(b *testing.B) { benchmarkKernels(b, wordKernels.All(), 10) })
}
