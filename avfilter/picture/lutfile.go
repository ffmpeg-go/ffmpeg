// readers for files with lookup tables for colors
// Copyright (c) 2013 Clément Bœsch
// Copyright (c) 2018 Paul B Mahol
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

// Ported to Go from libavfilter/vf_lut3d.c in FFmpeg 9.1.

package picture

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
)

// colorTable has the output colors for the input colors at the points of a grid. The number of dimensions is 1 or 3. A
// table with one dimension has a different curve for each channel.
type colorTable struct {
	size   int            // The number of points in one dimension.
	points [][4]float32   // The colors in RGB, and a zero. With three dimensions, the index is (r*size+g)*size + b.
	scale  [3]float32     // The factor for the input color.
	curves *[3]inputCurve // The curves for the input color before the table. It is nil if there are none.
}

const (
	maxCubeSize  = 256     // The largest size of a table with three dimensions.
	maxCurveSize = 1 << 16 // The largest size of a table with one dimension, and of the curves for the input.
)

// newColorTable makes a table without colors.
//
// Parameters:
//   - size: the number of points in one dimension.
//   - dimensions: 1 or 3.
func newColorTable(size, dimensions int) (*colorTable, error) {
	limit, points := maxCurveSize, size
	if dimensions == 3 {
		limit, points = maxCubeSize, size*size*size
	}
	if size < 2 || size > limit {
		return nil, fmt.Errorf("the size of the table is %d, but it must be from 2 to %d", size, limit)
	}
	return &colorTable{size: size, points: make([][4]float32, points), scale: [3]float32{1, 1, 1}}, nil
}

// identityTable makes a table that does not change the colors.
//
// Parameters:
//   - dimensions: 1 or 3.
func identityTable(dimensions int) *colorTable {
	const size = 32
	const step = float32(1. / (size - 1))
	t, _ := newColorTable(size, dimensions)
	for i := range t.points {
		v := [3]int{i, i, i}
		if dimensions == 3 {
			v = [3]int{i / (size * size), i / size % size, i % size}
		}
		for j, n := range v {
			t.points[i][j] = float32(n) * step
		}
	}
	return t
}

// tableFormats has the function that reads each type of file, for tables with one and with three dimensions.
var tableFormats = map[int]map[string]func(r tableReader) (*colorTable, error){
	1: {
		".cube":  func(r tableReader) (*colorTable, error) { return r.cube(1) },
		".1dlut": func(r tableReader) (*colorTable, error) { return r.cube(1) },
		".csp":   func(r tableReader) (*colorTable, error) { return r.cineSpace(1) },
	},
	3: {
		".dat":  tableReader.daVinci,
		".3dl":  tableReader.lustre,
		".cube": func(r tableReader) (*colorTable, error) { return r.cube(3) },
		".m3d":  tableReader.pandora,
		".csp":  func(r tableReader) (*colorTable, error) { return r.cineSpace(3) },
	},
}

// readColorTable reads a file. The extension of the name selects the format.
//
// Parameters:
//   - name: the name of the file. If it is empty, the table does not change the colors.
//   - dimensions: 1 or 3.
func readColorTable(name string, dimensions int) (*colorTable, error) {
	if name == "" {
		return identityTable(dimensions), nil
	}
	file, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	extension := filepath.Ext(name)
	read := tableFormats[dimensions][strings.ToLower(extension)]
	if read == nil {
		return nil, fmt.Errorf("%s: the file type %q is unknown", name, extension)
	}
	t, err := read(tableReader{bufio.NewReader(file)})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return t, nil
}

// tableReader reads the lines of a file.
type tableReader struct{ *bufio.Reader }

// line returns the next line.
func (r tableReader) line() (string, error) {
	line, err := r.ReadString('\n')
	if err == io.EOF {
		if line != "" {
			return line, nil
		}
		err = io.ErrUnexpectedEOF
	}
	return line, err
}

// content returns the next line that is not empty and that is not a comment.
func (r tableReader) content() (string, error) {
	for {
		line, err := r.line()
		if line = strings.TrimSpace(line); err != nil || line != "" && line[0] != '#' {
			return line, err
		}
	}
}

// word returns the next number or word. It can be in a line that the caller already read a part of.
func (r tableReader) word() (string, error) {
	var word strings.Builder
	for {
		c, err := r.ReadByte()
		switch {
		case err == io.EOF && word.Len() > 0:
			return word.String(), nil
		case err == io.EOF:
			return "", io.ErrUnexpectedEOF
		case err != nil:
			return "", err
		case !unicode.IsSpace(rune(c)):
			word.WriteByte(c)
		case word.Len() > 0:
			return word.String(), nil
		}
	}
}

// leadingInteger returns the integer at the start of a text, or zero.
//
// Parameters:
//   - s: the text.
func leadingInteger(s string) int {
	n := 0
	fmt.Sscan(s, &n) // If there is an error, the number stays zero, as in the C version.
	return n
}

// leadingNumbers reads the numbers at the start of a text.
//
// Parameters:
//   - s: the text.
//   - values: receives the numbers.
func leadingNumbers(s string, values ...*float32) error {
	for _, v := range values {
		s = strings.TrimSpace(s)
		word := s
		if i := strings.IndexFunc(s, unicode.IsSpace); i >= 0 {
			word = s[:i]
		}
		s = s[len(word):]
		n, err := strconv.ParseFloat(word, 32)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return fmt.Errorf("%q is not a number", word)
		}
		*v = float32(n)
	}
	return nil
}

// colors reads one color from each line, and writes it to the points of a table.
//
// Parameters:
//   - t: the table.
//   - next: returns the next line.
//   - redFirst: the red value changes from each line to the next one. If it is false, the blue value changes.
func (r tableReader) colors(t *colorTable, next func() (string, error), redFirst bool) error {
	for i := range t.points {
		line, err := next()
		if err != nil {
			return err
		}
		if redFirst {
			i = (i%t.size*t.size+i/t.size%t.size)*t.size + i/t.size/t.size
		}
		p := &t.points[i]
		if err := leadingNumbers(line, &p[0], &p[1], &p[2]); err != nil {
			return err
		}
	}
	return nil
}

// daVinci reads the format of DaVinci. It has one color on each line, and sometimes a line with the size.
func (r tableReader) daVinci() (*colorTable, error) {
	size := 33
	line, err := r.content()
	if err != nil {
		return nil, err
	}
	text, found := strings.CutPrefix(line, "3DLUTSIZE ")
	if found {
		size = leadingInteger(text)
	}
	t, err := newColorTable(size, 3)
	if err != nil {
		return nil, err
	}
	return t, r.colors(t, func() (string, error) {
		if !found {
			found = true
			return line, nil // The first line already has a color.
		}
		return r.content()
	}, false)
}

// lustre reads the format of Autodesk Lustre with 17 points in each dimension and values with 12 bits.
func (r tableReader) lustre() (*colorTable, error) {
	t, _ := newColorTable(17, 3)
	if _, err := r.content(); err != nil { // The positions of the points.
		return nil, err
	}
	err := r.colors(t, r.content, false)
	for i := range t.points {
		for j := range t.points[i] {
			t.points[i][j] /= 1 << 12
		}
	}
	return t, err
}

// cube reads the format of Iridas and Adobe.
//
// Parameters:
//   - dimensions: 1 or 3.
func (r tableReader) cube(dimensions int) (*colorTable, error) {
	keyword := fmt.Sprintf("LUT_%dD_SIZE", dimensions)
	size := 0
	for {
		line, err := r.line()
		if err != nil {
			return nil, fmt.Errorf("the file has no line %s: %w", keyword, err)
		}
		if text, found := strings.CutPrefix(line, keyword); found {
			size = leadingInteger(text)
			break
		}
	}
	t, err := newColorTable(size, dimensions)
	if err != nil {
		return nil, err
	}
	low, high := [3]float32{}, [3]float32{1, 1, 1}
	next := func() (string, error) {
		for {
			line, err := r.content()
			if err != nil {
				return "", err
			}
			keyword, text, _ := strings.Cut(line, " ")
			switch {
			case strings.HasPrefix(line, "TITLE"):
			case keyword == "DOMAIN_MIN":
				err = leadingNumbers(text, &low[0], &low[1], &low[2])
			case keyword == "DOMAIN_MAX":
				err = leadingNumbers(text, &high[0], &high[1], &high[2])
			case keyword == "LUT_1D_INPUT_RANGE" && dimensions == 1:
				err = leadingNumbers(text, &low[0], &high[0])
				low, high = [3]float32{low[0], low[0], low[0]}, [3]float32{high[0], high[0], high[0]}
			default:
				return line, nil
			}
			if err != nil {
				return "", err
			}
		}
	}
	if err := r.colors(t, next, dimensions == 3); err != nil {
		return nil, err
	}
	t.setDomain(low, high)
	return t, nil
}

// setDomain calculates the factors for the input color.
//
// Parameters:
//   - low, high: the range of the input for each channel.
func (t *colorTable) setDomain(low, high [3]float32) {
	for i := range t.scale {
		t.scale[i] = clipUnit(float32(1 / float64(high[i]-low[i])))
	}
}

// pandora reads the format of Pandora.
func (r tableReader) pandora() (*colorTable, error) {
	in, out := -1, -1
	channels := [3]int{0, 1, 2} // The column of each channel.
	for {
		line, err := r.line()
		if err != nil {
			break
		}
		if text, found := strings.CutPrefix(line, "in"); found {
			in = leadingInteger(text)
		} else if text, found := strings.CutPrefix(line, "out"); found {
			out = leadingInteger(text)
		} else if text, found := strings.CutPrefix(line, "values"); found {
			for i, name := range strings.Fields(text) {
				if j := strings.IndexByte("rgb", name[0]); j >= 0 && i < len(channels) {
					channels[i] = j
				}
			}
			break
		}
	}
	const limit = maxCubeSize * maxCubeSize * maxCubeSize
	if in < 2 || out < 2 || in > limit || out > limit {
		return nil, fmt.Errorf("the values of in (%d) and out (%d) must be from 2 to %d", in, out, limit)
	}
	size := 1
	for size*size*size < in {
		size++
	}
	t, err := newColorTable(size, 3)
	if err != nil {
		return nil, err
	}
	err = r.colors(t, r.line, false)
	scale := float32(1 / float64(out-1))
	for i, p := range t.points {
		for j, channel := range channels {
			t.points[i][j] = p[channel] * scale
		}
	}
	return t, err
}

// inputCurve is a curve that changes one channel before the lookup in a table.
type inputCurve struct {
	low, scale float32 // The offset and the factor to get an index from a value.
	values     []float32
}

// at returns the value of the curve. It interpolates between two points.
//
// Parameters:
//   - v: the input value.
func (c *inputCurve) at(v float32) float32 {
	last := len(c.values) - 1
	x := min(max((float32(v)-c.low)*c.scale, 0), float32(last))
	i := int(x)
	return mix(c.values[i], c.values[min(i+1, last)], x-float32(i))
}

// cineSpace reads the format of cineSpace. Its curves for the input can have different numbers of points.
//
// Parameters:
//   - dimensions: 1 or 3.
func (r tableReader) cineSpace(dimensions int) (*colorTable, error) {
	for _, want := range []string{"CSPLUTV100", fmt.Sprintf("%dD", dimensions)} {
		line, err := r.content()
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(line, want) {
			return nil, fmt.Errorf("the line %q does not start with %s", line, want)
		}
	}
	line, err := r.afterMetadata()
	if err != nil {
		return nil, err
	}

	var in, out [3][]float32 // The points of the curves.
	curves := true
	for i := range in {
		count := leadingInteger(line)
		if in[i], out[i], err = r.inputPoints(count, dimensions); err != nil {
			return nil, err
		}
		curves = curves && count > 2
		if line, err = r.content(); err != nil {
			return nil, err
		}
	}
	size := leadingInteger(line)
	if dimensions == 3 {
		var sizes [3]int
		if _, err := fmt.Sscan(line, &sizes[0], &sizes[1], &sizes[2]); err != nil {
			return nil, err
		}
		if sizes[0] != sizes[1] || sizes[0] != sizes[2] {
			return nil, fmt.Errorf("the dimensions have different sizes: %v", sizes)
		}
	}
	t, err := newColorTable(size, dimensions)
	if err != nil {
		return nil, err
	}
	if err := r.colors(t, r.content, dimensions == 3); err != nil {
		return nil, err
	}

	var low, high, factor [3]float32
	for i := range in {
		outLow, outHigh := pointRange(out[i])
		low[i], high[i] = pointRange(in[i])
		factor[i] = outHigh - outLow
	}
	for i := range t.points {
		for j := range factor {
			t.points[i][j] *= factor[j]
		}
	}
	if !curves {
		t.setDomain(low, high)
		return t, nil
	}
	t.curves = &[3]inputCurve{}
	for i := range t.curves {
		t.curves[i] = newInputCurve(in[i], out[i])
	}
	return t, nil
}

// afterMetadata returns the first line that is not a part of the metadata.
func (r tableReader) afterMetadata() (string, error) {
	inside := false
	for {
		line, err := r.content()
		switch {
		case err != nil:
			return "", err
		case strings.HasPrefix(line, "BEGIN METADATA"):
			inside = true
		case strings.HasPrefix(line, "END METADATA"):
			inside = false
		case !inside:
			return line, nil
		}
	}
}

// inputPoints reads the points of a curve for the input. The input values are first, and then the output values.
//
// Parameters:
//   - count: the number of points.
//   - dimensions: the number of dimensions of the table. Only a table with three dimensions can have more than two points.
func (r tableReader) inputPoints(count, dimensions int) (in, out []float32, err error) {
	if count < 2 || count > maxCurveSize || count > 2 && dimensions == 1 {
		return nil, nil, fmt.Errorf("a curve for the input with %d points is not possible", count)
	}
	in, out = make([]float32, count), make([]float32, count)
	for _, values := range [][]float32{in, out} {
		for i := range values {
			word, err := r.word()
			if err != nil {
				return nil, nil, err
			}
			if err := leadingNumbers(word, &values[i]); err != nil {
				return nil, nil, err
			}
			if count > 2 && i > 0 && &values[0] == &in[0] && values[i] < values[i-1] {
				return nil, nil, errors.New("the input values of a curve must increase")
			}
		}
	}
	return in, out, nil
}

// pointRange returns the range of the values in a curve. With only two points, the range can go down.
//
// Parameters:
//   - values: the values.
func pointRange(values []float32) (low, high float32) {
	if len(values) == 2 {
		return values[0], values[1]
	}
	low, high = values[0], values[0]
	for _, v := range values {
		low, high = min(low, v), max(high, v)
	}
	return low, high
}

// newInputCurve calculates a curve that has points at equal distances.
//
// Parameters:
//   - in: the input values of the points. They increase.
//   - out: the output value of each point.
func newInputCurve(in, out []float32) inputCurve {
	low, high := pointRange(in)
	const last = maxCurveSize - 1
	c := inputCurve{low, 1 / (high - low) * last, make([]float32, maxCurveSize)}
	index := 0
	for i := range c.values {
		x := mix(low, high, float32(i)/last)
		for index+2 < len(in) && x >= in[index+1] {
			index++
		}
		// As in FFmpeg, the part of the second point is the distance, and not the relative distance.
		c.values[i] = finite(mix(out[index], out[index+1], x-in[index]))
	}
	return c
}
