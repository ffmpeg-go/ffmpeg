// Random metadata of Dolby Vision for tests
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

// Package dovitest makes streams of Dolby Vision with random metadata for tests.
package dovitest

import (
	"encoding/binary"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/dovi"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
)

// Generator makes the metadata of the pictures of a stream.
type Generator struct {
	random *rand.Rand
	config avcodec.DolbyVision
	last   *dovi.Metadata
}

// NewGenerator makes a generator.
//
// Parameters:
//   - seed: a number that selects the stream.
//   - config: the configuration of the stream.
func NewGenerator(seed uint64, config avcodec.DolbyVision) *Generator {
	return &Generator{random: rand.New(rand.NewPCG(seed, 0)), config: config}
}

// isSmall tells if the metadata must be small. The container of AV1 permits only 512 bytes.
func (g *Generator) isSmall() bool { return g.config.Profile == 10 }

// number returns a random number.
//
// Parameters:
//   - low, high: the limits. The two numbers are possible results.
func (g *Generator) number(low, high int) int { return low + g.random.IntN(high-low+1) }

// flag returns a random flag.
func (g *Generator) flag() bool { return g.random.IntN(2) != 0 }

// Next makes the metadata of the next picture. Many of its parts are the same as in the picture before it.
func (g *Generator) Next() *dovi.Metadata {
	last := g.last
	m := &dovi.Metadata{Header: g.header(), Color: dovi.UsualColor()}
	if last != nil && g.number(0, 9) > 0 {
		m.Header = last.Header
	}
	if last != nil && last.Header == m.Header && g.flag() {
		m.Mapping = last.Mapping
	} else {
		m.Mapping = g.mapping(&m.Header)
	}
	switch {
	case g.number(0, 9) == 0: // The picture has the usual colors and no blocks.
	case last != nil && len(last.Blocks) > 0 && g.flag():
		m.Color, m.Blocks = last.Color, last.Blocks
		m.Color.SceneRefresh = g.number(0, 1)
		if g.flag() {
			m.Blocks = append(slices.DeleteFunc(slices.Clone(m.Blocks), isDynamic), g.blocks(dynamicLevels)...)
		}
	default:
		m.Color, m.Blocks = g.color(), slices.Concat(g.blocks(staticLevels), g.blocks(dynamicLevels))
	}
	g.last = m
	return m
}

// header makes a header.
func (g *Generator) header() dovi.Header {
	h := dovi.Header{
		Type: 2, Format: g.number(0, 0xFF), Profile: 1, Level: g.number(0, 15), ChromaResamplingExplicit: g.flag(),
		CoefficientBits: g.number(13, 32), NormalizedIDC: g.number(0, 3), FullRange: g.flag(),
		BaseDepth: g.number(8, 16), EnhancementDepth: g.number(8, 16), Depth: g.number(8, 16),
		SpatialResampling: g.flag(), EnhancementSpatialResampling: g.flag(),
		NoResidual: g.config.Profile != 4 && g.config.Profile != 7, ExtendedMapping: g.number(0, 0xFE),
	}
	if g.number(0, 3) == 0 {
		h.CoefficientType, h.CoefficientBits = 1, 32
	}
	return h
}

// coefficient makes a coefficient.
//
// Parameters:
//   - h: the header.
//   - signed: true if it can be negative.
func (g *Generator) coefficient(h *dovi.Header, signed bool) int64 {
	if h.CoefficientType == 1 {
		return int64(float32(g.random.Float64()) * (1 << 32)) // FFmpeg does not correctly write negative numbers of this type.
	}
	integer, fraction := int64(g.number(0, 1<<g.number(0, 15)-1)), g.random.Int64N(1<<h.CoefficientBits)
	if signed && g.flag() {
		integer = -integer
	}
	return integer<<h.CoefficientBits | fraction
}

// pivots makes increasing numbers.
//
// Parameters:
//   - h: the header.
//   - list: gets the numbers.
func (g *Generator) pivots(h *dovi.Header, list []int) {
	most := min(1<<h.BaseDepth-1, math.MaxUint16/len(list))
	for i := range list {
		list[i] = g.number(0, most)
		if i > 0 {
			list[i] += list[i-1]
		}
	}
}

// mapping makes the functions.
//
// Parameters:
//   - h: the header.
func (g *Generator) mapping(h *dovi.Header) dovi.Mapping {
	m := dovi.Mapping{
		ColorSpace: g.number(0, 30), ChromaFormat: g.number(0, 30),
		EnhancementMethod: dovi.EnhancementNone, HorizontalPartitions: g.number(1, 1000), VerticalPartitions: g.number(1, 1000),
	}
	if g.flag() {
		m.ID = g.number(1, 3)
	}
	for i := range m.Curves {
		curve := &m.Curves[i]
		if curve.PivotCount = g.number(2, len(curve.Pivots)); g.isSmall() {
			curve.PivotCount = 2 + curve.PivotCount&1
		}
		g.pivots(h, curve.Pivots[:curve.PivotCount])
		for j := range curve.PivotCount - 1 {
			curve.Pieces[j] = g.piece(h)
		}
	}
	if h.NoResidual {
		return m
	}
	m.EnhancementMethod = dovi.EnhancementDeadzone
	g.pivots(h, m.EnhancementPivots[:])
	for i := range m.Enhancements {
		m.Enhancements[i] = dovi.Enhancement{
			Offset: g.number(0, 1<<h.EnhancementDepth-1), Most: g.coefficient(h, false),
			Slope: g.coefficient(h, false), Threshold: g.coefficient(h, false),
		}
	}
	return m
}

// piece makes one part of a curve.
//
// Parameters:
//   - h: the header.
func (g *Generator) piece(h *dovi.Header) (p dovi.Piece) {
	if g.isSmall() || g.flag() {
		p.Method, p.PolynomialOrder = dovi.MethodPolynomial, g.number(1, 2)
		for i := range p.PolynomialOrder + 1 {
			p.Polynomial[i] = g.coefficient(h, true)
		}
		return p
	}
	p.Method, p.RegressionOrder, p.Constant = dovi.MethodRegression, g.number(1, 3), g.coefficient(h, true)
	for i := range p.RegressionOrder {
		for j := range p.Regression[i] {
			p.Regression[i][j] = g.coefficient(h, true)
		}
	}
	return p
}

// color makes a description of the colors.
func (g *Generator) color() dovi.Color {
	offsets := 1 << 28
	if g.config.Profile == 4 {
		offsets = 1 << 30
	}
	c := dovi.Color{
		ID: g.number(0, 15), SceneRefresh: g.number(0, 1), Transfer: g.number(0, math.MaxUint16),
		TransferParameters: [3]int{g.number(0, math.MaxUint16), g.number(0, math.MaxUint16), g.number(0, math.MaxUint32)},
		Depth:              g.number(8, 16), Space: g.number(0, 3), ChromaFormat: g.number(0, 3), Range: g.number(0, 3),
		MinPQ: g.number(0, 4095), MaxPQ: g.number(0, 4095), Diagonal: g.number(0, 1023),
	}
	for i := range c.ToRGB {
		c.ToRGB[i] = avutil.Rational{Num: g.number(math.MinInt16, math.MaxInt16), Den: 1 << 13}
		c.ToLMS[i] = avutil.Rational{Num: g.number(math.MinInt16, math.MaxInt16), Den: 1 << 14}
	}
	for i := range c.Offset {
		c.Offset[i] = avutil.Rational{Num: g.number(0, math.MaxInt32), Den: offsets}
	}
	return c
}

// These are the types of blocks.
var (
	staticLevels  = []int{6, 10, 254, 255}
	dynamicLevels = []int{1, 2, 3, 4, 5, 8, 9, 11}
)

// isDynamic tells if a block can be different in each picture.
//
// Parameters:
//   - b: the block.
func isDynamic(b dovi.Block) bool { return slices.Contains(dynamicLevels, b.Number()) }

// blocks makes some blocks.
//
// Parameters:
//   - levels: the possible types.
func (g *Generator) blocks(levels []int) (list []dovi.Block) {
	most := 6
	if g.isSmall() {
		most = 3
	}
	for range g.number(0, most) {
		list = append(list, g.block(levels[g.random.IntN(len(levels))]))
	}
	return list
}

// block makes a block.
//
// Parameters:
//   - level: the type.
func (g *Generator) block(level int) dovi.Block {
	n := func(bits int) int { return g.random.IntN(1 << bits) }
	var colors dovi.Primaries
	if g.flag() {
		for i := range colors {
			colors[i].X, colors[i].Y = g.number(math.MinInt16, math.MaxInt16), g.number(1, math.MaxInt16)
		}
	}
	switch level {
	case 1:
		return &dovi.Level1{Min: n(12), Max: n(12), Average: n(12)}
	case 2:
		return &dovi.Level2{
			TargetMax: n(12), Slope: n(12), Offset: n(12), Power: n(12), ChromaWeight: n(12), Saturation: n(12), Weight: n(12) - 1,
		}
	case 3:
		return &dovi.Level3{Min: n(12), Max: n(12), Average: n(12)}
	case 4:
		return &dovi.Level4{Anchor: n(12), Power: n(12)}
	case 5:
		return &dovi.Level5{Left: n(13), Right: n(13), Top: n(13), Bottom: n(13)}
	case 6:
		return &dovi.Level6{Max: n(16), Min: n(16), MaxContentLight: n(16), MaxAverageLight: n(16)}
	case 8:
		b := &dovi.Level8{Display: n(8), Slope: n(12), Offset: n(12), Power: n(12), ChromaWeight: n(12), Saturation: n(12), Weight: n(12)}
		parts := g.number(0, 4)
		if parts > 0 {
			b.Contrast = n(12)
		}
		if parts > 1 {
			b.Clip = n(12)
		}
		for i := range b.HueVector {
			if parts > 2 {
				b.SaturationVector[i] = n(8)
			}
			if parts > 3 {
				b.HueVector[i] = n(8)
			}
		}
		return b
	case 9:
		return &dovi.Level9{Index: n(8), Colors: colors}
	case 10:
		return &dovi.Level10{Display: n(8), Max: n(12), Min: n(12), Index: n(8), Colors: colors}
	case 11:
		return &dovi.Level11{Content: n(8), WhitePoint: n(4), IsReference: g.flag()}
	case 254:
		return &dovi.Level254{Mode: n(8), Version: n(8)}
	}
	return &dovi.Level255{Mode: n(8), Version: n(8), Debug: [4]int{n(8), n(8), n(8), n(8)}}
}

// IsKey tells if a picture of the stream is a key frame.
//
// Parameters:
//   - number: the number of the picture.
func IsKey(number int) bool { return number%12 == 0 }

// Stream makes the RPUs of the pictures of a stream. They have the form that the codec needs.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - seed, config: refer to [NewGenerator].
//   - count: the number of pictures.
func Stream(tb testing.TB, seed uint64, config avcodec.DolbyVision, count int) (list [][]byte) {
	tb.Helper()
	g, w := NewGenerator(seed, config), dovi.NewWriter(config)
	for i := range count {
		rpu, err := w.Write(g.Next(), !IsKey(i))
		if err != nil {
			tb.Fatal(err)
		}
		list = append(list, dovi.Pack(rpu, config.Profile))
	}
	return list
}

// File makes a Matroska file with a stream. The stream has the metadata and no pictures. A stream of the profile 7 also has units of an
// enhancement layer.
//
// Parameters:
//   - tb, seed, config, count: refer to [Stream].
func File(tb testing.TB, seed uint64, config avcodec.DolbyVision, count int) []byte {
	tb.Helper()
	list := Stream(tb, seed, config, count)
	isAV1 := config.Profile == 10
	return formattest.Write(tb, "matroska", formattest.File{
		Setup: func(out *avformat.Output) {
			p := avcodec.Parameters{Type: avcodec.Video, ID: avcodec.HEVC, Width: 3840, Height: 2160}
			record := make([]byte, 23) // It has no parameter sets, and each unit has a size of 4 bytes.
			record[0], record[21] = 1, 3
			p.Extradata = record
			if isAV1 {
				p.ID, p.Extradata = avcodec.AV1, []byte{0x81, 0, 0x0C, 0}
			}
			p.SideData.Set(avcodec.SideDolbyVision, avcodec.PackSideData(config))
			out.AddStream(p, avutil.Rational{Num: 1, Den: 25})
		},
		Packets: formattest.Packets(0, count, 1, func(i int) ([]byte, bool) {
			if isAV1 {
				return metadataOBU(list[i]), IsKey(i)
			}
			var data []byte
			add := func(kind byte, payload []byte) {
				unit := nal.AppendPayload([]byte{kind << 1, 1}, payload)
				data = append(binary.BigEndian.AppendUint32(data, uint32(len(unit))), unit...)
			}
			const delimiter, metadata, enhancement = 35, 62, 63
			add(delimiter, []byte{0x50})
			if config.HasEnhancement != 0 {
				add(enhancement, []byte{delimiter << 1, 1, 0x50})
				add(enhancement, []byte{0x02, 1, byte(i), 0, 0, 1, 0x80})
			}
			add(metadata, list[i])
			return data, IsKey(i)
		}),
	})
}

// metadataOBU makes a unit of AV1 that contains an RPU.
//
// Parameters:
//   - rpu: the RPU.
func metadataOBU(rpu []byte) []byte {
	const (
		header       = 5<<3 | 2 // Metadata, with the size of the unit.
		kindT35, end = 4, 0x80
	)
	payload := append([]byte{kindT35, dovi.CountryUSA}, dovi.ProviderCode...)
	payload = append(append(payload, rpu...), end)
	return append(binary.AppendUvarint([]byte{header}, uint64(len(payload))), payload...)
}
