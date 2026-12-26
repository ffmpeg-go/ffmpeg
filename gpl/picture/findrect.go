// search for an object in the pictures
// Copyright (c) 2014-2015 Michael Niedermayer <michaelni@gmx.at>
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from libavfilter/vf_find_rect.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
	"github.com/avsuite-go/ffmpeg/internal/stillimage"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "find_rect", Description: "Find a user specified object.",
		Options: []string{"object", "threshold", "mipmaps", "xmin", "ymin", "xmax", "ymax", "discard"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, New: newObjectFinder,
	})
}

// objectMargin is the distance from the last position at which the filter find_rect starts the search.
const objectMargin = 8

// objectFinder finds the position at which the picture is most like the picture of an object.
type objectFinder struct {
	pixels.FormatFilter
	threshold float32 // The largest difference, from 0 to 1.
	limits    searchArea
	discard   bool       // Remove the frames without the object.
	object    []grayPart // The object. Each picture has half of the size of the picture before it.
	x, y      int        // The last position.
}

// newObjectFinder makes the filter.
func newObjectFinder(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	limit := func(name string, value int) int { return o.Int(name, value, 0, math.MaxInt32) }
	f := &objectFinder{
		FormatFilter: pixels.NewFormatFilter(c, "yuv420p yuvj420p"), threshold: float32(o.Float("threshold", 0.5, 0, 1)),
		limits:  searchArea{limit("xmin", 0), limit("xmax", math.MaxInt32), limit("ymin", 0), limit("ymax", math.MaxInt32)},
		discard: o.Bool("discard", false),
	}
	levels, name := o.Int("mipmaps", 3, 1, 5), o.String("object", "")
	if name == "" {
		return nil, errors.New("the option object is necessary")
	}
	picture, err := stillimage.Load(name)
	if err != nil {
		return nil, err
	}
	defer picture.Release()
	if picture.PixelFormat != avutil.PixelFormatGRAY8 {
		return nil, errors.New("the picture of the object must have the format gray")
	}
	object := newGrayPart(picture)
	object.pixels = append([]byte(nil), object.pixels...)
	f.object = object.levels(levels)
	return f, nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (f *objectFinder) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	picture := newGrayPart(frame)
	area := f.limits.intersection(searchArea{0, frame.Width - f.object[0].width, 0, frame.Height - f.object[0].height})
	if area.empty() {
		f.Context.Log("x/y min/max are invalid for the current frame")
	}
	best := objectMatch{score: 2}
	best.search([]grayPart{picture}, f.object[:1], area.intersection(searchArea{f.x - objectMargin, f.x + objectMargin, f.y - objectMargin, f.y + objectMargin}))
	best.search(picture.levels(len(f.object)), f.object, area)
	switch {
	case best.score <= f.threshold:
		f.x, f.y = best.x, best.y
		f.Context.Log("Found at n=%d pts_time=%f x=%d y=%d with score=%f", in.FramesOut, in.PTSSeconds(frame.PTS), best.x, best.y, best.score)
		for _, v := range []struct {
			name  string
			value int
		}{{"w", f.object[0].width}, {"h", f.object[0].height}, {"x", best.x}, {"y", best.y}} {
			frame.Metadata.Set("lavfi.rect."+v.name, strconv.Itoa(v.value))
		}
		frame.Metadata.Set("lavfi.rect.score", fmt.Sprintf("%f", best.score))
	case f.discard:
		frame.Release()
		return nil
	}
	return f.Context.Outputs[0].Push(frame)
}

// searchArea has the limits of the possible positions.
type searchArea struct{ left, right, top, bottom int }

// empty tells if the area has no position.
func (a searchArea) empty() bool { return a.left > a.right || a.top > a.bottom }

// intersection returns the positions that are in the two areas.
//
// Parameters:
//   - b: the second area.
func (a searchArea) intersection(b searchArea) searchArea {
	return searchArea{max(a.left, b.left), min(a.right, b.right), max(a.top, b.top), min(a.bottom, b.bottom)}
}

// objectMatch is a position and the difference between the object and the picture there.
type objectMatch struct {
	x, y  int
	score float32
}

// search looks for a position with a smaller difference. If the lists have more than one picture, it first looks for the position in
// the smaller pictures, and then examines only the positions near the result.
//
// Parameters:
//   - picture, object: the picture and the object. Each picture has half of the size of the picture before it.
//   - area: the permitted positions.
func (m *objectMatch) search(picture, object []grayPart, area searchArea) {
	const margin = 4
	if len(object) > 1 {
		rough := objectMatch{score: 2}
		rough.search(picture[1:], object[1:], searchArea{area.left >> 1, (area.right + 1) >> 1, area.top >> 1, (area.bottom + 1) >> 1})
		area = area.intersection(searchArea{2*rough.x - margin, 2*rough.x + margin, 2*rough.y - margin, 2*rough.y + margin})
	}
	// A small picture can be too small for the last position.
	area = area.intersection(searchArea{0, picture[0].width - object[0].width, 0, picture[0].height - object[0].height})
	for y := area.top; y <= area.bottom; y++ {
		for x := area.left; x <= area.right; x++ {
			if score := object[0].difference(&picture[0], x, y); score < m.score {
				*m = objectMatch{x, y, score}
			}
		}
	}
}

// grayPart is a picture with one plane of 8 bits.
type grayPart struct {
	pixels                []byte
	stride, width, height int
}

// newGrayPart returns the first plane of a frame.
//
// Parameters:
//   - frame: the frame.
func newGrayPart(frame *avutil.Frame) grayPart {
	return grayPart{frame.Data[0], frame.Linesize[0], frame.Width, frame.Height}
}

// levels returns the picture and smaller versions of it.
//
// Parameters:
//   - count: the number of pictures.
func (g grayPart) levels(count int) []grayPart {
	list := []grayPart{g}
	for len(list) < count {
		g = g.half()
		list = append(list, g)
	}
	return list
}

// half returns the picture with half of the size.
func (g *grayPart) half() grayPart {
	width, height := (g.width+1)/2, (g.height+1)/2
	dst := grayPart{make([]byte, width*height), width, width, height}
	middle := g.width / 2
	for y := range height {
		above := g.pixels[2*y*g.stride:][:g.width]
		below, full := above, 0
		if y < g.height/2 {
			below, full = g.pixels[(2*y+1)*g.stride:][:g.width], middle
		}
		row := dst.pixels[y*width:][:width]
		for x := range row {
			right := 2*x + 1
			if x >= full { // At the edges, FFmpeg does not use the pixel at the right side.
				right = min(right, middle)
			}
			row[x] = uint8((int(above[2*x]) + int(above[right]) + int(below[2*x]) + int(below[right]) + 2) >> 2)
		}
	}
	return dst
}

// difference compares the picture of the object with a part of a picture. The result is 0 if the correlation is perfect, and 1 if there
// is no correlation.
//
// Parameters:
//   - picture: the picture.
//   - x, y: the position of the part.
func (g *grayPart) difference(picture *grayPart, x, y int) float32 {
	var sumA, sumB, squaresA, squaresB, products int
	for row := range g.height {
		a := g.pixels[row*g.stride:][:g.width]
		b := picture.pixels[(y+row)*picture.stride+x:][:g.width]
		for i, v := range a {
			va, vb := int(v), int(b[i])
			sumA += va
			sumB += vb
			squaresA += va * va
			squaresB += vb * vb
			products += va * vb
		}
	}
	count := g.width * g.height
	varianceA, varianceB := count*squaresA-sumA*sumA, count*squaresB-sumB*sumB
	if varianceA == 0 || varianceB == 0 {
		return 1
	}
	correlation := float32(float64(count*products-sumA*sumB) / (math.Sqrt(float64(varianceA)) * math.Sqrt(float64(varianceB))))
	return float32(1 - math.Abs(float64(correlation)))
}
