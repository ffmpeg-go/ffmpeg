// The filter qp.
// Copyright (c) 2004 Michael Niedermayer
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

// Ported to Go from libavfilter/vf_qp.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "qp", Description: "Change video quantization parameters.", Options: []string{"qp"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			q := &quantizerChanger{context: c}
			text := o.String("qp", "")
			if text == "" {
				return q, nil
			}
			q.position = strings.ContainsAny(text, "xy")
			var err error
			q.expression, err = eval.Parse(text, []string{"known", "qp", "x", "y", "w", "h"})
			return q, err
		},
	})
}

// quantizerChanger changes the quantizers in the information of the frames. A filter that removes the noise of a codec can use them.
type quantizerChanger struct {
	context       *avfilter.Context
	expression    *eval.Expression // It is nil if the filter does nothing.
	position      bool             // The expression has the letters of the variables x and y.
	eachBlock     bool             // The result is different for each block.
	columns, rows int              // The number of blocks with 16x16 pixels.
	unknown       int              // The result if the frame has no quantizer.
	results       [256]int         // The result for each quantizer. The first one is for -128.
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (q *quantizerChanger) ConfigureOutput(*avfilter.Link) error {
	if q.expression == nil {
		return nil
	}
	in := q.context.Inputs[0]
	q.columns, q.rows = (in.Width+15)/16, (in.Height+15)/16
	const withoutQuantizer = -129
	for i := withoutQuantizer; i < 128; i++ {
		v := q.evaluate(i != withoutQuantizer, float64(i), math.NaN(), math.NaN())
		if math.IsNaN(v) {
			if !q.position {
				return errors.New("the result of the expression is not a number")
			}
			q.eachBlock = true
		}
		if i == withoutQuantizer {
			q.unknown = int(int8(roundToInt32(float32(v))))
		} else {
			q.results[i+128] = int(int8(roundToInt32(float32(v))))
		}
	}
	return nil
}

// evaluate returns the result of the expression.
//
// Parameters:
//   - known: the frame has quantizers.
//   - quantizer: the quantizer of the block.
//   - x, y: the indexes of the block.
func (q *quantizerChanger) evaluate(known bool, quantizer, x, y float64) float64 {
	flag := 0.0
	if known {
		flag = 1
	}
	return q.expression.Eval([]float64{flag, quantizer, x, y, float64(q.columns), float64(q.rows)})
}

// FilterFrame implements [avfilter.FrameFilter].
func (q *quantizerChanger) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if q.expression != nil && !q.context.Disabled {
		old, known := avutil.FindFrameData[*avutil.EncodingParameters](frame.SideData)
		frame.SideData = avutil.SetFrameData(frame.SideData, q.change(old, known))
	}
	return q.context.Outputs[0].Push(frame)
}

// change returns the new quantizers.
//
// Parameters:
//   - old: the information about the frame.
//   - known: the frame has this information.
func (q *quantizerChanger) change(old *avutil.EncodingParameters, known bool) *avutil.EncodingParameters {
	result := &avutil.EncodingParameters{Type: avutil.QuantizerMPEG2}
	if !known && !q.eachBlock {
		result.Quantizer = q.unknown
		return result
	}
	count := q.columns * q.rows
	quantizers := make([]int8, count)
	if known && old.Type == avutil.QuantizerMPEG2 && (len(old.Blocks) == 0 || len(old.Blocks) == count) {
		quantizers, _ = old.Quantizers(16*q.columns, 16*q.rows)
	}
	result.Blocks = make([]avutil.BlockParameters, count)
	for i := range result.Blocks {
		if !q.eachBlock {
			result.Blocks[i].Offset = q.results[int(quantizers[i])+128]
			continue
		}
		quantizer := math.NaN()
		if known {
			quantizer = float64(quantizers[i])
		}
		result.Blocks[i].Offset = int(roundToInt32(float32(q.evaluate(known, quantizer, float64(i%q.columns), float64(i/q.columns)))))
	}
	return result
}
