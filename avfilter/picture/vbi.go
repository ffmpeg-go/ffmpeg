// filters that read data from the lines of an analog video signal
// Copyright (c) 2016 Tobias Rapp
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavfilter/vf_readeia608.c and libavfilter/vf_readvitc.c in FFmpeg 9.1.

package picture

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "readeia608", Description: "Read EIA-608 Closed Caption codes from input video and write them to frame metadata.",
		Options: []string{"scan_min", "scan_max", "spw", "chp", "lp"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &captionReader{
				FormatFilter: pixels.NewFormatFilter(c, pixels.GrayFormats+pixels.YUVFormats8+"yuvj411p "+pixels.YUVFormats16+pixels.YUVAlphaFormats16),
				first:        o.Int("scan_min", 0, 0, math.MaxInt32), last: o.Int("scan_max", 29, 0, math.MaxInt32),
				syncWidth: float32(o.Float("spw", 0.27, 0.1, 0.7)), checksParity: o.Bool("chp", false), smooths: o.Bool("lp", true),
			}, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "readvitc", Description: "Read vertical interval timecode and write it to frame metadata.",
		Options: []string{"scan_max", "thr_b", "thr_w"}, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			low, high := o.Float("thr_b", 0.2, 0, 1), o.Float("thr_w", 0.6, 0, 1)
			t := &timecodeReader{
				FormatFilter: pixels.NewFormatFilter(c, "gray nv12 nv16 nv21 yuv410p yuv411p yuv420p yuv422p yuv440p yuv444p "+
					"yuva420p yuva422p yuva444p yuvj411p yuvj420p yuvj422p yuvj440p yuvj444p"),
				lines: o.Int("scan_max", 45, -1, math.MaxInt32), black: int(low * 255), white: int(high * 255),
			}
			if t.black > t.white {
				return nil, fmt.Errorf("the black threshold %g is higher than the white threshold %g", low, high)
			}
			t.gray = t.white - (t.white-t.black)/2
			return t, nil
		},
	})
}

const (
	captionLag  = 25 // The number of pixels before a pixel that set its threshold.
	captionBits = 19 // The number of bits in a line after the clock: a start code with 3 bits, and 2 bytes.
	clockRuns   = 14 // The number of runs of equal pixels before the start code. They are the clock.
)

// captionReader finds the caption codes in the lines of the picture. An NTSC signal has them in line 21 of each field.
type captionReader struct {
	pixels.FormatFilter
	first, last           int     // The range of the lines.
	syncWidth             float32 // The part of the width that has the clock.
	checksParity, smooths bool

	histogram []uint64
	input     []int     // The pixels of the line, after the low-pass filter.
	filtered  []float32 // The values that set the threshold, with [captionLag] values before the line.
	runs      []pixelRun
}

// pixelRun is a group of pixels in sequence that are all black or all white.
type pixelRun struct {
	white bool
	size  int
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (r *captionReader) ConfigureInput(in *avfilter.Link) error {
	if r.last >= in.Height {
		r.Context.Log("Last line to scan too large, clipping.")
		r.last = in.Height - 1
	}
	if r.first > r.last {
		return fmt.Errorf("the first line %d is after the last line %d", r.first, r.last)
	}
	r.histogram = make([]uint64, 1<<in.PixelFormat.Descriptor().Component[0].Depth)
	r.input = make([]int, in.Width)
	r.filtered = make([]float32, in.Width+captionLag)
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (r *captionReader) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	found := 0
	for y := r.first; y <= r.last; y++ {
		if len(r.histogram) > 256 {
			readLine(r.input, pixels.PlaneRow[uint16](frame, 0, y, in.Width), r.smooths)
		} else {
			readLine(r.input, pixels.PlaneRow[uint8](frame, 0, y, in.Width), r.smooths)
		}
		if code, ok := r.findCode(); ok {
			name := fmt.Sprintf("lavfi.readeia608.%d.", found)
			frame.Metadata.Set(name+"cc", fmt.Sprintf("0x%02X%02X", code[0], code[1]))
			frame.Metadata.Set(name+"line", fmt.Sprint(y))
			found++
		}
	}
	return r.Context.Outputs[0].Push(frame)
}

// readLine copies a line.
//
// Parameters:
//   - dst: receives the pixels.
//   - src: the line. It has the same length.
//   - smooth: replace each pixel with the mean of the 7 pixels around it.
func readLine[T uint8 | uint16](dst []int, src []T, smooth bool) {
	if !smooth {
		for i, v := range src {
			dst[i] = int(v)
		}
		return
	}
	last := len(src) - 1
	for i := range src {
		sum := 6 // The result is rounded up.
		for x := i - 3; x <= i+3; x++ {
			sum += int(src[min(max(x, 0), last)])
		}
		dst[i] = sum / 7
	}
}

// findCode reads the two bytes in the current line. The result is false if the line has no captions.
func (r *captionReader) findCode() (code [2]byte, ok bool) {
	black, white := r.findLevels()
	if white-black < 5 {
		return code, false
	}
	r.findRuns(black, white)
	if len(r.runs) <= clockRuns || r.runs[clockRuns].white {
		return code, false
	}
	if part := float32(len(r.input)) / float32(r.runs[clockRuns].size); part < 12 || part > 15 {
		return code, false
	}
	// The mean size of a bit comes from all pixels after the clock.
	var bitSize float32
	for _, run := range r.runs[clockRuns:] {
		bitSize += float32(run.size)
	}
	bitSize /= captionBits
	for _, run := range r.runs[1:clockRuns] {
		if size := float32(run.size) / bitSize; size > 1.5 || size < 0.2 {
			return code, false
		}
	}
	if len(r.runs) == clockRuns+1 || float32(r.runs[clockRuns+1].size)/bitSize < 0.45 {
		return code, false
	}
	var bits [captionBits]byte
	n := 0
	for _, run := range r.runs[clockRuns:] {
		for range int(math.RoundToEven(float64(float32(run.size) / bitSize))) {
			if n < captionBits && run.white {
				bits[n] = 1
			}
			n++
		}
	}
	for i := range code {
		var parity byte
		for k, bit := range bits[3+8*i:][:8] {
			code[i] |= bit << k
			parity ^= bit
		}
		if r.checksParity && parity == 0 {
			code[i] = 0x7F
		}
	}
	return code, true
}

// findLevels returns the most frequent dark value and the most frequent bright value of the line.
func (r *captionReader) findLevels() (black, white int) {
	clear(r.histogram)
	limit := len(r.histogram) - 1
	start, end := limit, 0
	for _, v := range r.input {
		v = min(v, limit)
		r.histogram[v]++
		start, end = min(start, v), max(end, v)
	}
	middle := start + (end-start)/2
	var count uint64
	for v := start; v <= middle; v++ {
		if r.histogram[v] > count {
			count, black = r.histogram[v], v
		}
	}
	count = 0
	for v := end; v >= middle; v-- {
		if r.histogram[v] > count {
			count, white = r.histogram[v], v
		}
	}
	return black, white
}

// findRuns divides the line into black and white runs. A pixel that is far from the mean of the pixels before it changes the
// level. For other pixels, the nearest level applies.
//
// Parameters:
//   - black, white: the levels of the line.
func (r *captionReader) findRuns(black, white int) {
	line := r.filtered[captionLag:]
	for i, v := range r.input {
		line[i] = float32(v) / 255
	}
	clear(r.filtered[:captionLag])
	for i := range captionLag {
		r.filtered[i] = lineMean(r.filtered[:int(float32(len(r.input))*r.syncWidth)])
	}
	r.runs = r.runs[:0]
	mean, deviation := lineSpread(r.filtered[:captionLag])
	for i, v := range r.input {
		value, isWhite := float32(v)/255, false
		if distance := value - mean; float32(math.Abs(float64(distance))) > deviation {
			isWhite = distance > 0
			line[i] = r.filtered[captionLag+i-1]
		} else {
			isWhite = max(v-black, black-v) > max(v-white, white-v)
		}
		mean, deviation = lineSpread(r.filtered[i:][:captionLag])
		if last := len(r.runs) - 1; last >= 0 && r.runs[last].white == isWhite {
			r.runs[last].size++
		} else {
			r.runs = append(r.runs, pixelRun{isWhite, 1})
		}
	}
}

// lineMean returns the mean of values.
//
// Parameters:
//   - values: the values.
func lineMean(values []float32) float32 {
	var sum float32
	for _, v := range values {
		sum += v
	}
	return sum / float32(len(values))
}

// lineSpread returns the mean and the standard deviation of values.
//
// Parameters:
//   - values: the values.
func lineSpread(values []float32) (mean, deviation float32) {
	mean = lineMean(values)
	var sum float32
	for _, v := range values {
		sum += float32((v - mean) * (v - mean))
	}
	return mean, float32(math.Sqrt(float64(sum / float32(len(values)-1))))
}

// timecodeReader finds the timecode in the lines of the picture. A line has 9 groups with 2 synchronization bits and 8 data bits.
type timecodeReader struct {
	pixels.FormatFilter
	lines              int // The number of lines to examine. A negative value is all lines.
	black, gray, white int // The thresholds.
}

// FilterFrame implements [avfilter.FrameFilter].
func (t *timecodeReader) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	height := in.Height
	if t.lines >= 0 {
		height = min(height, t.lines)
	}
	frame.Metadata.Set("lavfi.readvitc.found", "0")
	for y := range height {
		if data, ok := t.readGroups(pixels.PlaneRow[uint8](frame, 0, y, in.Width)); ok {
			frame.Metadata.Set("lavfi.readvitc.found", "1")
			frame.Metadata.Set("lavfi.readvitc.tc_str", timecodeText(data))
			break
		}
	}
	return t.Context.Outputs[0].Push(frame)
}

// readGroups reads the data of a line. The result is false if the line has no timecode or if its checksum is wrong.
//
// Parameters:
//   - line: the pixels.
func (t *timecodeReader) readGroups(line []uint8) (data [9]byte, ok bool) {
	size := len(line) * 5 / 48 // The number of pixels in a group.
	// near returns the mean of three pixels.
	near := func(x int) int {
		if x+1 >= len(line) {
			return 0
		}
		return (int(line[x-1]) + int(line[x]) + int(line[x+1])) / 3
	}
	x := 0
	for group := range data {
		// A group starts with a white bit and a black bit.
		for x < len(line) && int(line[x]) < t.white {
			x++
		}
		for x < len(line) && int(line[x]) > t.black {
			x++
		}
		start := max(x-(size+10)/20, 1)
		if start+size > len(line) || near(start) < t.white || near(start+size/10) > t.black {
			return data, false
		}
		for bit := range 8 {
			x = start + (bit+2)*size/10
			if near(x) > t.gray {
				data[group] |= 1 << bit
			}
		}
	}
	return data, timecodeChecksum(data) == data[8]
}

// timecodeChecksum returns the checksum of a timecode, with the synchronization bits.
//
// Parameters:
//   - data: the groups of the line.
func timecodeChecksum(data [9]byte) byte {
	sum := byte(1)
	for i := 0; i < 8; i += 4 {
		sum ^= 1 | data[i]<<2
		sum ^= data[i]>>6 | 0x04 | data[i+1]<<4
		sum ^= data[i+1]>>4 | 0x10 | data[i+2]<<6
		sum ^= data[i+2]>>2 | 0x40
		sum ^= data[i+3]
	}
	return sum>>2 | sum<<6
}

// timecodeText returns a timecode as text.
//
// Parameters:
//   - data: the groups of the line. Each group has a decimal digit in its low 4 bits.
func timecodeText(data [9]byte) string {
	number := func(high, low byte) int {
		if low > 9 {
			return 0
		}
		return 10*int(high) + int(low)
	}
	separator := ':'
	if data[1]&4 != 0 {
		separator = ';' // The timecode drops frame numbers.
	}
	return fmt.Sprintf("%02d:%02d:%02d%c%02d", number(data[7]&3, data[6]&15), number(data[5]&7, data[4]&15),
		number(data[3]&7, data[2]&15), separator, number(data[1]&3, data[0]&15))
}
