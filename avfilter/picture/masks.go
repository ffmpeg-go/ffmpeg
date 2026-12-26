// filters that combine the planes of several pictures
// Copyright (c) 2016 Paul B Mahol
// Copyright (c) 2019 Paul B Mahol
// Copyright (c) 2020 Paul B Mahol
// Copyright (c) 2021 Paul B Mahol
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

// Ported to Go from libavfilter/vf_maskedmerge.c, libavfilter/vf_maskedclamp.c, libavfilter/vf_maskedminmax.c, libavfilter/vf_maskedthreshold.c, libavfilter/vf_threshold.c and libavfilter/vf_limitdiff.c in FFmpeg 9.1.

package picture

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	register := func(name, description string, inputs []string, options []string, read func(o *avutil.Options, p *planeCombiner) error) {
		pads := make([]avfilter.Pad, len(inputs))
		for i, input := range inputs {
			pads[i] = avfilter.Pad{Name: input, Type: avutil.MediaVideo}
		}
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: description, Timeline: avfilter.InternalTimeline, Options: options, Inputs: pads, Outputs: avfilter.VideoPads,
			Commands: avfilter.Except("mode"),
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				p := &planeCombiner{
					FormatFilter: pixels.NewFormatFilter(c, blurFormats), planes: o.Int("planes", 15, 0, 15), after: avfilter.ExtensionInfinity,
					options: avfilter.SyncOptions{RepeatLast: true},
				}
				return p, read(o, p)
			},
		})
	}
	const floats = " grayf32 gbrpf32 gbrapf32"

	register("maskedmerge", "Merge first stream with second stream using third stream as mask.", []string{"base", "overlay", "mask"},
		[]string{"planes"}, func(_ *avutil.Options, p *planeCombiner) error {
			p.Formats += floats
			p.combine = func(depth int) rowCombiner {
				return forDepth(depth, mergeMaskedBytes.Best, mergeMasked[uint16], mergeMaskedFloats)
			}
			return nil
		})
	register("maskedclamp", "Clamp first stream with second stream and third stream.", []string{"base", "dark", "bright"},
		[]string{"undershoot", "overshoot", "planes"}, func(o *avutil.Options, p *planeCombiner) error {
			below, above := o.Int("undershoot", 0, 0, math.MaxUint16), o.Int("overshoot", 0, 0, math.MaxUint16)
			p.combine = func(depth int) rowCombiner {
				limit := 1<<depth - 1
				below, above := min(below, limit), min(above, limit)
				return forDepth(depth, clampMasked[uint8](below, above), clampMasked[uint16](below, above), nil)
			}
			return nil
		})
	for name, description := range map[string]string{
		"maskedmin": "Apply filtering with minimum difference of two streams.",
		"maskedmax": "Apply filtering with maximum difference of two streams.",
	} {
		register(name, description, []string{"source", "filter1", "filter2"}, []string{"planes"}, func(_ *avutil.Options, p *planeCombiner) error {
			far := name == "maskedmax"
			p.Formats += floats
			p.combine = func(depth int) rowCombiner {
				return forDepth(depth, selectNear[uint8](far), selectNear[uint16](far), selectNear[float32](far))
			}
			return nil
		})
	}
	register("maskedthreshold", "Pick pixels comparing absolute difference of two streams with threshold.", []string{"source", "reference"},
		[]string{"threshold", "planes", "mode"}, func(o *avutil.Options, p *planeCombiner) error {
			threshold := o.Int("threshold", 1, 0, math.MaxUint16)
			mode := o.NamedInt("mode", 0, 0, 1, map[string]int{"abs": 0, "diff": 1})
			p.unchanged = 1
			p.combine = func(depth int) rowCombiner {
				if mode == 1 {
					return forDepth(depth, limitDecrease[uint8](threshold), limitDecrease[uint16](threshold), nil)
				}
				return forDepth(depth, limitDifference[uint8](threshold), limitDifference[uint16](threshold), nil)
			}
			return nil
		})
	register("threshold", "Threshold first video stream using other video streams.", []string{"default", "threshold", "min", "max"},
		[]string{"planes"}, func(_ *avutil.Options, p *planeCombiner) error {
			p.after = avfilter.ExtensionStop
			p.combine = func(depth int) rowCombiner {
				return forDepth(depth, selectBytes.Best, selectByThreshold[uint16], nil)
			}
			return nil
		})
	register("limitdiff", "Apply filtering with limiting difference.", []string{"filtered", "source"},
		[]string{"threshold", "elasticity", "reference", "planes"}, func(o *avutil.Options, p *planeCombiner) error {
			threshold, elasticity := float32(o.Float("threshold", float64(float32(1)/255), 0, 1)), float32(o.Float("elasticity", 2, 0, 10))
			if o.Bool("reference", false) {
				p.Context.SetInputs([]avfilter.Pad{
					{Name: "filtered", Type: avutil.MediaVideo}, {Name: "source", Type: avutil.MediaVideo}, {Name: "reference", Type: avutil.MediaVideo},
				})
			}
			p.combine = func(depth int) rowCombiner {
				low := int32(threshold * float32(int(1)<<depth-1))
				high := int32(float32(low) * elasticity)
				return forDepth(depth, limitChange[uint8](low, high), limitChange[uint16](low, high), nil)
			}
			return nil
		})
}

// rowCombiner calculates a row from the rows of the inputs.
//
// Parameters:
//   - dst: receives the row.
//   - inputs: the row of each input.
type rowCombiner func(dst []byte, inputs [][]byte)

// forDepth returns the function for a depth.
//
// Parameters:
//   - depth: the number of bits in a value.
//   - bytes, words, floats: the functions for the three types of values. A function that the formats do not need can be nil.
func forDepth(depth int, bytes func(dst []uint8, inputs [][]uint8, depth int), words func(dst []uint16, inputs [][]uint16, depth int),
	floats func(dst []float32, inputs [][]float32, depth int)) rowCombiner {
	switch {
	case depth <= 8:
		return func(dst []byte, inputs [][]byte) { bytes(dst, inputs, depth) }
	case depth <= 16:
		return viewRows(words, depth)
	}
	return viewRows(floats, depth)
}

// viewRows makes a [rowCombiner] from a function for one type of values.
//
// Parameters:
//   - f: the function.
//   - depth: the number of bits in a value.
func viewRows[T pixels.Value](f func(dst []T, inputs [][]T, depth int), depth int) rowCombiner {
	var views [][]T
	return func(dst []byte, inputs [][]byte) {
		views = views[:0]
		for _, row := range inputs {
			views = append(views, avutil.View[T](row))
		}
		f(avutil.View[T](dst), views, depth)
	}
}

// planeCombiner makes each value from the values at the same position in several pictures.
type planeCombiner struct {
	pixels.FormatFilter
	avfilter.Synchronizer
	planes    int                // The planes to change. Each plane has one bit.
	unchanged int                // The input that supplies the other planes.
	after     avfilter.Extension // Tells what to do after the end of an input.
	options   avfilter.SyncOptions
	combine   func(depth int) rowCombiner
	row       rowCombiner

	// A filter that cannot calculate each row alone has this function instead of combine. It gets a plane of the output and of each input.
	whole func(dst pixels.RowSet, inputs []pixels.RowSet, depth int)
	// anySize permits inputs with different sizes. It is only for the function whole.
	anySize bool
	// sync replaces the usual properties of the inputs. After the start, an input other than the first one can then have no picture.
	// In this case, the filter does not change the first picture.
	sync []avfilter.SyncInput
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (p *planeCombiner) ConfigureOutput(out *avfilter.Link) error {
	if err := checkSizes(p.Context); err != nil && !p.anySize {
		return err
	}
	inputs := make([]avfilter.SyncInput, len(p.Context.Inputs))
	for i := range inputs {
		inputs[i] = avfilter.SyncInput{Level: 1, Before: avfilter.ExtensionStop, After: p.after}
	}
	if p.sync != nil {
		copy(inputs, p.sync)
	}
	if p.combine != nil {
		p.row = p.combine(out.PixelFormat.Descriptor().Component[0].Depth)
	}
	err := p.Start(p.Context, p.options, p.makeFrame, inputs...)
	out.TimeBase = p.TimeBase
	return err
}

// checkSizes returns an error if an input does not have the size of the first input.
//
// Parameters:
//   - c: the filter.
func checkSizes(c *avfilter.Context) error {
	first := c.Inputs[0]
	for _, in := range c.Inputs[1:] {
		if in.Width != first.Width || in.Height != first.Height {
			return fmt.Errorf("the pictures have different sizes: %dx%d and %dx%d", first.Width, first.Height, in.Width, in.Height)
		}
	}
	return nil
}

// makeFrame sends one picture to the output.
func (p *planeCombiner) makeFrame() error {
	link := p.Context.Outputs[0]
	pts := avutil.RescaleTime(p.PTS, p.TimeBase, link.TimeBase)
	if p.Context.Disabled || p.Current(len(p.Inputs)-1) == nil {
		out := p.Take(0)
		out.PTS = pts
		return link.Push(out)
	}
	out, err := link.NewVideoFrame()
	if err != nil {
		return err
	}
	out.CopyProperties(p.Current(0))
	out.PTS = pts
	planes := make([][]pixels.RowSet, len(p.Inputs))
	for i := range planes {
		planes[i] = pixels.PlaneRows(p.Current(i))
	}
	rows := make([][]byte, len(p.Inputs))
	for plane, dst := range pixels.PlaneRows(out) {
		if p.planes>>plane&1 == 0 {
			dst.CopyFrom(planes[p.unchanged][plane])
			continue
		}
		if p.whole != nil {
			inputs := make([]pixels.RowSet, len(planes))
			for i := range inputs {
				inputs[i] = planes[i][plane]
			}
			p.whole(dst, inputs, out.PixelFormat.Descriptor().Component[0].Depth)
			continue
		}
		for y := range dst.Height {
			for i := range rows {
				rows[i] = planes[i][plane].Row(y)
			}
			p.row(dst.Row(y), rows)
		}
	}
	return link.Push(out)
}

// threeRows returns the rows of three inputs. All rows have the same length as the destination.
//
// Parameters:
//   - dst: the destination.
//   - inputs: the rows.
func threeRows[T pixels.Value](dst []T, inputs [][]T) (a, b, c []T) {
	return inputs[0][:len(dst)], inputs[1][:len(dst)], inputs[2][:len(dst)]
}

// mergeMasked mixes two pictures. The third picture is the opacity of the second one.
//
// Parameters:
//   - dst: receives the row.
//   - inputs: the rows of the three pictures.
//   - depth: the number of bits in a value.
func mergeMasked[T uint8 | uint16](dst []T, inputs [][]T, depth int) {
	base, overlay, mask := threeRows(dst, inputs)
	limit := uint32(1)<<depth - 1
	half := limit / 2
	for x := range dst {
		m := uint32(mask[x])
		dst[x] = T((uint32(base[x])*(limit-m) + m*uint32(overlay[x]) + half) / limit)
	}
}

// These functions have versions with vectors for bytes.
var (
	mergeMaskedBytes = kernel.New(mergeMasked[uint8])
	selectBytes      = kernel.New(selectByThreshold[uint8])
)

// mergeMaskedFloats is [mergeMasked] for floating-point values.
//
// Parameters: refer to mergeMasked.
func mergeMaskedFloats(dst []float32, inputs [][]float32, _ int) {
	base, overlay, mask := threeRows(dst, inputs)
	for x := range dst {
		dst[x] = float32(base[x]*(1-mask[x])) + float32(mask[x]*overlay[x])
	}
}

// clampMasked returns a function that puts the values of the first picture between the values of the second one and of the third one.
//
// Parameters:
//   - below, above: how much a value can be smaller or larger than the limits.
func clampMasked[T uint8 | uint16](below, above int) func(dst []T, inputs [][]T, depth int) {
	return func(dst []T, inputs [][]T, _ int) {
		base, dark, bright := threeRows(dst, inputs)
		for x := range dst {
			dst[x] = T(min(max(int(base[x]), int(dark[x])-below), int(bright[x])+above))
		}
	}
}

// selectNear returns a function that selects the value of the second picture or of the third one. The selected value has the smallest
// difference to the first picture.
//
// Parameters:
//   - far: selects the value with the largest difference.
func selectNear[T pixels.Value](far bool) func(dst []T, inputs [][]T, depth int) {
	return func(dst []T, inputs [][]T, _ int) {
		source, first, second := threeRows(dst, inputs)
		for x, v := range source {
			a, b := first[x], second[x]
			differenceA, differenceB := max(v, a)-min(v, a), max(v, b)-min(v, b)
			if !far && differenceB < differenceA || far && differenceB > differenceA {
				a = b
			}
			dst[x] = a
		}
	}
}

// limitDifference returns a function that uses the value of the second picture if the difference is too large.
//
// Parameters:
//   - threshold: the largest permitted difference.
func limitDifference[T uint8 | uint16](threshold int) func(dst []T, inputs [][]T, depth int) {
	return func(dst []T, inputs [][]T, _ int) {
		source, reference := inputs[0][:len(dst)], inputs[1][:len(dst)]
		for x, v := range source {
			if r := reference[x]; int(max(v, r)-min(v, r)) > threshold {
				v = r
			}
			dst[x] = v
		}
	}
}

// limitDecrease returns a function that decreases the values of the second picture. The result is not smaller than the first picture.
//
// Parameters:
//   - threshold: the largest decrease.
func limitDecrease[T uint8 | uint16](threshold int) func(dst []T, inputs [][]T, depth int) {
	return func(dst []T, inputs [][]T, _ int) {
		source, reference := inputs[0][:len(dst)], inputs[1][:len(dst)]
		for x, v := range source {
			if r := int(reference[x]); r-int(v) <= threshold {
				v = T(max(r-threshold, 0))
			}
			dst[x] = v
		}
	}
}

// selectByThreshold selects the value of the third picture if the first picture is not larger than the second one. If it is larger, the
// function selects the value of the fourth picture.
//
// Parameters:
//   - dst: receives the row.
//   - inputs: the rows of the four pictures.
func selectByThreshold[T uint8 | uint16](dst []T, inputs [][]T, _ int) {
	source, threshold, low := threeRows(dst, inputs)
	high := inputs[3][:len(dst)]
	for x, v := range source {
		result := high[x]
		if v <= threshold[x] {
			result = low[x]
		}
		dst[x] = result
	}
}

// limitChange returns the function for the filter limitdiff. It keeps the small changes of a filter and removes the large changes.
//
// Parameters:
//   - low: the largest change that stays the same.
//   - high: the smallest change that the function removes fully.
func limitChange[T uint8 | uint16](low, high int32) func(dst []T, inputs [][]T, depth int) {
	return func(dst []T, inputs [][]T, depth int) {
		limit := int32(1)<<depth - 1
		filtered, source, reference := inputs[0], inputs[1], inputs[len(inputs)-1]
		for x, v := range filtered[:len(dst)] {
			old := int32(source[x])
			switch change := distance(int32(v), int32(reference[x])); {
			case change <= low:
				dst[x] = v
			case change >= high:
				dst[x] = source[x]
			default:
				result := old + (int32(v)-old)*(high-change)/(high-low)
				dst[x] = T(min(max(result, 0), limit))
			}
		}
	}
}
