// pictures of the filter xfade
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

// Ported to Go from libavfilter/vf_xfade.c in FFmpeg 9.1.

package picture

import (
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// transitionNames lists the transitions. The index is the number of the transition.
var transitionNames = strings.Fields(`fade wipeleft wiperight wipeup wipedown slideleft slideright slideup slidedown
	circlecrop rectcrop distance fadeblack fadewhite radial smoothleft smoothright smoothup smoothdown circleopen circleclose
	vertopen vertclose horzopen horzclose dissolve pixelize diagtl diagtr diagbl diagbr hlslice hrslice vuslice vdslice
	hblur fadegrays wipetl wipetr wipebl wipebr squeezeh squeezev zoomin fadefast fadeslow hlwind hrwind vuwind vdwind
	coverleft coverright coverup coverdown revealleft revealright revealup revealdown`)

// These are the indexes of the pictures in a scene.
const (
	firstPicture = iota
	secondPicture
	blackPicture
	whitePicture
)

// scene has the data for one picture of a transition.
type scene struct {
	progress      float32 // It decreases from 1 to 0.
	width, height int
	limit         int // The largest value of the format.
	rgb           bool
	pictures      [4]*avutil.Frame
	out           *avutil.Frame
	weights       []float32        // The factors for one row.
	expression    *eval.Expression // The custom transition.
}

// newScene makes a scene without the two pictures from the inputs.
//
// Parameters:
//   - in: a link with the size and the format.
func newScene(in *avfilter.Link) scene {
	d := in.PixelFormat.Descriptor()
	s := scene{
		width: in.Width, height: in.Height, rgb: d.Flags&avutil.PixelRGB != 0,
		limit: 1<<d.Component[0].Depth - 1, weights: make([]float32, in.Width),
	}
	black, white := [4]int{3: s.limit}, [4]int{s.limit, s.limit, s.limit, s.limit}
	if !s.rgb {
		black[1], black[2], white[1], white[2] = s.limit/2, s.limit/2, s.limit/2, s.limit/2
	}
	s.pictures[blackPicture], s.pictures[whitePicture] = s.plain(in.PixelFormat, black), s.plain(in.PixelFormat, white)
	return s
}

// plain makes a picture with only one color. All rows use the same memory.
//
// Parameters:
//   - format: the pixel format.
//   - values: the value for each plane.
func (s *scene) plain(format avutil.PixelFormat, values [4]int) *avutil.Frame {
	f := &avutil.Frame{PixelFormat: format, Width: s.width, Height: s.height}
	for plane := range format.Descriptor().Planes() {
		row, value := make([]byte, 2*s.width), values[plane]
		if s.limit < 256 {
			value *= 0x101 // Then the two bytes have the same value.
		}
		for x, words := 0, avutil.View[uint16](row); x < len(words); x++ {
			words[x] = uint16(value)
		}
		f.Data = append(f.Data, row)
	}
	return f
}

// eachRow calls a function for each row of each plane of the output.
//
// Parameters:
//   - s: the scene.
//   - f: the function. It gets the row of the output and the rows of the two pictures.
func eachRow[T uint8 | uint16](s *scene, f func(plane, y int, dst, a, b []T)) {
	for plane := range s.out.Data {
		for y := range s.height {
			f(plane, y, pixels.PlaneRow[T](s.out, plane, y, s.width), sceneRow[T](s, firstPicture, plane, y),
				sceneRow[T](s, secondPicture, plane, y))
		}
	}
}

// sceneRow returns a row of a picture.
//
// Parameters:
//   - s: the scene.
//   - picture: the index of the picture.
//   - plane, y: the position of the row.
func sceneRow[T uint8 | uint16](s *scene, picture, plane, y int) []T {
	return pixels.PlaneRow[T](s.pictures[picture], plane, y, s.width)
}

// findTransition returns the function for a transition.
//
// Parameters:
//   - name: the name of the transition. If it is empty, the transition is an expression.
func findTransition[T uint8 | uint16](name string) func(s *scene) {
	if prepare, ok := mixtures[name]; ok {
		return func(s *scene) { paintMixture[T](s, prepare(s)) }
	}
	if arrange, ok := layouts[name]; ok {
		return func(s *scene) { paintLayout[T](s, arrange(s)) }
	}
	return map[string]func(s *scene){
		"":     paintExpression[T],
		"fade": paintFade[T], "distance": paintDistance[T], "pixelize": paintPixels[T], "hblur": paintBlur[T],
		"fadeblack": func(s *scene) { paintThrough[T](s, blackPicture) },
		"fadewhite": func(s *scene) { paintThrough[T](s, whitePicture) },
		"fadegrays": paintGrays[T],
		"squeezeh":  paintSqueezedRows[T], "squeezev": paintSqueezedColumns[T], "zoomin": paintZoom[T],
		"fadefast": func(s *scene) {
			paintContrast[T](s, func(difference float32) float32 { return 1 + difference })
		},
		"fadeslow": func(s *scene) {
			paintContrast[T](s, func(difference float32) float32 { return 2 - difference })
		},
	}[name]
}

// mixed returns a part of a value and a part of a different value.
//
// Parameters:
//   - a, b: the values.
//   - weight: the part of a.
func mixed(a, b, weight float32) float32 { return float32(a*weight) + float32(b*(1-weight)) }

// smooth returns a value that increases smoothly from 0 to 1.
//
// Parameters:
//   - from, to: the positions of the results 0 and 1.
//   - v: the position.
func smooth(from, to, v float32) float32 {
	t := min(max((v-from)/(to-from), 0), 1)
	return float32(float32(t*t) * (3 - (t + t)))
}

// fraction returns the part of a number after the decimal point.
func fraction(v float32) float32 { return v - float32(math.Floor(float64(v))) }

// noise returns a number from 0 to 1. The same position always has the same number.
//
// Parameters:
//   - x, y: the position.
func noise(x, y int) float32 {
	return fraction(float32(libm.Sin32(float32(float32(x)*12.9898)+float32(float32(y)*78.233)) * 43758.545))
}

// size32 returns the length of a vector.
//
// Parameters:
//   - x, y: the vector.
func size32(x, y int) float32 { return float32(math.Sqrt(float64(x*x + y*y))) }

// mixture is a transition that mixes two pictures. The factor depends only on the position.
type mixture struct {
	a, b   int                    // The indexes of the pictures.
	weight func(x, y int) float32 // Returns the part of the picture a.
}

// fadeOver makes a mixture of the two videos. The first video goes away smoothly.
//
// Parameters:
//   - f: returns the position for the function smooth. If the position is 1 or more, only the second video is visible.
func fadeOver(f func(x, y int) float32) mixture {
	return mixture{secondPicture, firstPicture, func(x, y int) float32 { return smooth(0, 1, f(x, y)) }}
}

// ramp makes a transition that moves along a line.
//
// Parameters:
//   - f: returns the position of a pixel on the line, from 0 to 1. Its parameters are the relative position of the pixel
//     from the left and the top, and from the right and the bottom.
func ramp(f func(left, top, right, bottom float32) float32) func(s *scene) mixture {
	return func(s *scene) mixture {
		w, h := float32(s.width), float32(s.height)
		return fadeOver(func(x, y int) float32 {
			return 1 + f(float32(x)/w, float32(y)/h, (w-1-float32(x))/w, (h-1-float32(y))/h) - (s.progress + s.progress)
		})
	}
}

// diagonal makes a transition that starts in a corner.
//
// Parameters:
//   - right, bottom: the corner.
func diagonal(right, bottom bool) func(s *scene) mixture {
	return func(s *scene) mixture {
		w, h := float32(s.width), float32(s.height)
		return fadeOver(func(x, y int) float32 {
			fx, fy := float32(x), float32(y)
			if right {
				fx = w - 1 - fx
			}
			if bottom {
				fy = h - 1 - fy
			}
			return 1 + fx/w*fy/h - (s.progress + s.progress)
		})
	}
}

// curtain makes a transition that starts at the center or at the edges.
//
// Parameters:
//   - vertical: move up and down.
//   - open: start at the center.
func curtain(vertical, open bool) func(s *scene) mixture {
	return func(s *scene) mixture {
		half := float32(s.width) / 2
		if vertical {
			half = float32(s.height) / 2
		}
		return fadeOver(func(x, y int) float32 {
			if vertical {
				x = y
			}
			distance := max((float32(x)-half)/half, -(float32(x)-half)/half)
			if open {
				return 2 - distance - (s.progress + s.progress)
			}
			return 1 + distance - (s.progress + s.progress)
		})
	}
}

// strips makes a transition with ten strips.
//
// Parameters:
//   - f: returns the position of a pixel, and ten times this position.
func strips(f func(s *scene, x, y int) (position, strip float32)) func(s *scene) mixture {
	return func(s *scene) mixture {
		return mixture{secondPicture, firstPicture, func(x, y int) float32 {
			position, strip := f(s, x, y)
			if smooth(-0.5, 0, position-float32(s.progress*1.5)) <= fraction(strip) {
				return 0
			}
			return 1
		}}
	}
}

// wind makes a transition with an irregular edge.
//
// Parameters:
//   - f: returns the position of a pixel from 0 to 1, and a random number for its row or column.
func wind(f func(s *scene, x, y int) (position, random float32)) func(s *scene) mixture {
	const width = float32(0.2)
	wide, narrow := 1+width, 1-width
	return func(s *scene) mixture {
		return mixture{secondPicture, firstPicture, func(x, y int) float32 {
			position, random := f(s, x, y)
			return smooth(0, -width, float32(position*narrow)+float32(width*random)-float32((1-s.progress)*wide))
		}}
	}
}

// circle makes a transition with a circle that becomes larger or smaller.
//
// Parameters:
//   - open: the circle becomes larger.
func circle(open bool) func(s *scene) mixture {
	return func(s *scene) mixture {
		centerX, centerY := s.width/2, s.height/2
		radius := size32(centerX, centerY)
		m, progress := mixture{a: firstPicture, b: secondPicture}, s.progress
		if !open {
			m, progress = mixture{a: secondPicture, b: firstPicture}, 1-progress
		}
		offset := float32((progress - 0.5) * 3)
		m.weight = func(x, y int) float32 { return smooth(0, 1, size32(x-centerX, y-centerY)/radius+offset) }
		return m
	}
}

// mixtures has the transitions that mix two pictures.
var mixtures = map[string]func(s *scene) mixture{
	"smoothleft":  ramp(func(left, _, _, _ float32) float32 { return left }),
	"smoothright": ramp(func(_, _, right, _ float32) float32 { return right }),
	"smoothup":    ramp(func(_, top, _, _ float32) float32 { return top }),
	"smoothdown":  ramp(func(_, _, _, bottom float32) float32 { return bottom }),
	"diagtl":      diagonal(false, false),
	"diagtr":      diagonal(true, false),
	"diagbl":      diagonal(false, true),
	"diagbr":      diagonal(true, true),
	"vertopen":    curtain(false, true),
	"vertclose":   curtain(false, false),
	"horzopen":    curtain(true, true),
	"horzclose":   curtain(true, false),
	"circleopen":  circle(true),
	"circleclose": circle(false),
	"hlslice": strips(func(s *scene, x, _ int) (position, strip float32) {
		return float32(x) / float32(s.width), 10 * float32(x) / float32(s.width)
	}),
	"hrslice": strips(func(s *scene, x, _ int) (position, strip float32) {
		position = float32(s.width-1-x) / float32(s.width)
		return position, 10 * position
	}),
	"vuslice": strips(func(s *scene, _, y int) (position, strip float32) {
		return float32(y) / float32(s.height), 10 * float32(y) / float32(s.height)
	}),
	"vdslice": strips(func(s *scene, _, y int) (position, strip float32) {
		position = float32(s.height-1-y) / float32(s.height)
		return position, 10 * position
	}),
	"hlwind": wind(func(s *scene, x, y int) (position, random float32) {
		return 1 - float32(x)/float32(s.width), noise(0, y)
	}),
	"hrwind": wind(func(s *scene, x, y int) (position, random float32) { return float32(x) / float32(s.width), noise(0, y) }),
	"vuwind": wind(func(s *scene, x, y int) (position, random float32) {
		return 1 - float32(y)/float32(s.height), noise(x, 0)
	}),
	"vdwind": wind(func(s *scene, x, y int) (position, random float32) {
		return float32(y) / float32(s.height), noise(x, 0)
	}),
	"radial": func(s *scene) mixture {
		turn := float64(s.progress-0.5) * (math.Pi * 2.5)
		return fadeOver(func(x, y int) float32 {
			return float32(float64(libm.Atan232(float32(x-s.width/2), float32(y-s.height/2))) - turn)
		})
	},
	"dissolve": func(s *scene) mixture {
		return mixture{firstPicture, secondPicture, func(x, y int) float32 {
			random := noise(x, y)
			if random+random+(s.progress+s.progress)-1.5 >= 0.5 {
				return 1
			}
			return 0
		}}
	},
	"circlecrop": func(s *scene) mixture {
		centerX, centerY := s.width/2, s.height/2
		opening := 2 * max(s.progress-0.5, 0.5-s.progress)
		radius := libm.Pow32(opening, 3) * size32(centerX, centerY)
		return mixture{s.larger(), blackPicture, func(x, y int) float32 {
			if radius < size32(x-centerX, y-centerY) {
				return 0
			}
			return 1
		}}
	},
}

// larger returns the index of the video with the larger part in the current picture.
func (s *scene) larger() int {
	if s.progress < 0.5 {
		return secondPicture
	}
	return firstPicture
}

// paintMixture draws a mixture.
//
// Parameters:
//   - s: the scene.
//   - m: the mixture.
func paintMixture[T uint8 | uint16](s *scene, m mixture) {
	for y := range s.height {
		for x := range s.weights {
			s.weights[x] = m.weight(x, y)
		}
		for plane := range s.out.Data {
			dst := pixels.PlaneRow[T](s.out, plane, y, s.width)
			a, b := sceneRow[T](s, m.a, plane, y)[:len(dst)], sceneRow[T](s, m.b, plane, y)[:len(dst)]
			for x, weight := range s.weights[:len(dst)] {
				dst[x] = T(mixed(float32(a[x]), float32(b[x]), weight))
			}
		}
	}
}

// layout is a transition with a rectangle. It shows one picture in the rectangle and one picture around it.
type layout struct {
	inside, outside          int // The indexes of the pictures.
	left, top, right, bottom int // The rectangle. It can be partially or fully out of the picture.
	// The filter adds these distances to a position to get the position in the source picture. If the result is out of the
	// picture, it continues on the opposite side.
	insideShift, outsideShift [2]int
}

// move makes a transition where a picture moves.
//
// Parameters:
//   - x, y: the direction. The values are -1, 0 or 1.
//   - first, second: tell which videos move.
func move(x, y int, first, second bool) func(s *scene) layout {
	return func(s *scene) layout {
		dx, dy := x*int(s.progress*float32(s.width)), y*int(s.progress*float32(s.height))
		l := layout{
			inside: secondPicture, outside: firstPicture, left: -dx, top: -dy, right: s.width - dx, bottom: s.height - dy,
		}
		if first {
			l.outsideShift = [2]int{dx, dy}
		}
		if second {
			l.insideShift = [2]int{dx, dy}
		}
		return l
	}
}

// wipe makes a transition where the first video becomes smaller and does not move.
//
// Parameters:
//   - x, y: the direction. The first video stays at the left or at the top if the value is -1, and at the opposite side if
//     the value is 1. If the value is 0, the video keeps its full size in this direction.
func wipe(x, y int) func(s *scene) layout {
	edges := func(direction, size int, progress float32) (from, to int) {
		switch direction {
		case -1:
			return 0, int(float32(size)*progress) + 1
		case 1:
			return int(float32(size)*(1-progress)) + 1, size
		}
		return 0, size
	}
	return func(s *scene) layout {
		l := layout{inside: firstPicture, outside: secondPicture}
		l.left, l.right = edges(x, s.width, s.progress)
		l.top, l.bottom = edges(y, s.height, s.progress)
		return l
	}
}

// layouts has the transitions with a rectangle.
var layouts = map[string]func(s *scene) layout{
	"wipeleft":    wipe(-1, 0),
	"wiperight":   wipe(1, 0),
	"wipeup":      wipe(0, -1),
	"wipedown":    wipe(0, 1),
	"wipetl":      wipe(-1, -1),
	"wipetr":      wipe(1, -1),
	"wipebl":      wipe(-1, 1),
	"wipebr":      wipe(1, 1),
	"slideleft":   move(-1, 0, true, true),
	"slideright":  move(1, 0, true, true),
	"slideup":     move(0, -1, true, true),
	"slidedown":   move(0, 1, true, true),
	"coverleft":   move(-1, 0, false, true),
	"coverright":  move(1, 0, false, true),
	"coverup":     move(0, -1, false, true),
	"coverdown":   move(0, 1, false, true),
	"revealleft":  move(-1, 0, true, false),
	"revealright": move(1, 0, true, false),
	"revealup":    move(0, -1, true, false),
	"revealdown":  move(0, 1, true, false),
	"rectcrop": func(s *scene) layout {
		opening := max(s.progress-0.5, 0.5-s.progress)
		w, h := int(opening*float32(s.width)), int(opening*float32(s.height))
		return layout{
			inside: s.larger(), outside: blackPicture,
			left: s.width/2 - w + 1, right: s.width/2 + w, top: s.height/2 - h + 1, bottom: s.height/2 + h,
		}
	},
}

// paintLayout draws a layout.
//
// Parameters:
//   - s: the scene.
//   - l: the layout.
func paintLayout[T uint8 | uint16](s *scene, l layout) {
	wrap := func(position, size int) int { return ((position % size) + size) % size }
	left := min(max(l.left, 0), s.width)
	right := min(max(l.right, left), s.width)
	for plane := range s.out.Data {
		for y := range s.height {
			dst := pixels.PlaneRow[T](s.out, plane, y, s.width)
			// All positions in one part of the row continue on the opposite side, or none of them.
			show := func(picture int, shift [2]int, from, to int) {
				if from < to {
					src := sceneRow[T](s, picture, plane, wrap(y+shift[1], s.height))
					copy(dst[from:to], src[wrap(from+shift[0], s.width):])
				}
			}
			if y < l.top || y >= l.bottom {
				show(l.outside, l.outsideShift, 0, s.width)
				continue
			}
			show(l.outside, l.outsideShift, 0, left)
			show(l.inside, l.insideShift, left, right)
			show(l.outside, l.outsideShift, right, s.width)
		}
	}
}

// paintFade mixes the two videos with the same factor for all pixels.
//
// Parameters:
//   - s: the scene.
func paintFade[T uint8 | uint16](s *scene) {
	eachRow(s, func(_, _ int, dst, a, b []T) {
		if dst, ok := any(dst).([]uint8); ok {
			fadeBytes.Best(dst, any(a).([]uint8), any(b).([]uint8), s.progress)
			return
		}
		fadeRow(dst, a, b, s.progress)
	})
}

// fadeBytes is [fadeRow] for 8-bit values.
var fadeBytes = kernel.New(fadeRow[uint8])

// fadeRow mixes two rows with the same factor for all pixels.
//
// Parameters:
//   - dst: receives the values.
//   - a, b: the rows. They have the length of dst.
//   - weight: the part of a.
func fadeRow[T uint8 | uint16](dst, a, b []T, weight float32) {
	a, b = a[:len(dst)], b[:len(dst)]
	for x := range dst {
		dst[x] = T(mixed(float32(a[x]), float32(b[x]), weight))
	}
}

// paintDistance first replaces the pixels that are almost equal in the two videos.
//
// Parameters:
//   - s: the scene.
func paintDistance[T uint8 | uint16](s *scene) {
	limit := float32(s.limit)
	for y := range s.height {
		clear(s.weights)
		for plane := range s.out.Data {
			a, b := sceneRow[T](s, firstPicture, plane, y), sceneRow[T](s, secondPicture, plane, y)
			for x := range s.weights {
				d := float32(a[x])/limit - float32(b[x])/limit
				s.weights[x] += float32(d * d)
			}
		}
		for plane := range s.out.Data {
			dst := pixels.PlaneRow[T](s.out, plane, y, s.width)
			a, b := sceneRow[T](s, firstPicture, plane, y), sceneRow[T](s, secondPicture, plane, y)
			for x := range dst {
				v := float32(b[x])
				if float32(math.Sqrt(float64(s.weights[x]))) <= s.progress {
					v = float32(a[x])
				}
				dst[x] = T(mixed(v, float32(b[x]), s.progress))
			}
		}
	}
}

// through mixes four rows. The first video changes to a background, and the background changes to the second video.
//
// Parameters:
//   - progress: refer to [scene].
//   - dst: receives the values.
//   - a, b: the two videos.
//   - backgroundA, backgroundB: the background for each video.
func through[T uint8 | uint16](progress float32, dst, a, b, backgroundA, backgroundB []T) {
	const phase = float32(0.2)
	start := 1 - phase
	weightA, weightB := smooth(start, 1, progress), smooth(phase, 1, progress)
	for x := range dst {
		first := mixed(float32(a[x]), float32(backgroundA[x]), weightA)
		second := mixed(float32(backgroundB[x]), float32(b[x]), weightB)
		dst[x] = T(mixed(first, second, progress))
	}
}

// paintThrough changes the picture to one color and then to the second video.
//
// Parameters:
//   - s: the scene.
//   - picture: the index of the picture with the color.
func paintThrough[T uint8 | uint16](s *scene, picture int) {
	eachRow(s, func(plane, y int, dst, a, b []T) {
		background := sceneRow[T](s, picture, plane, y)
		through(s.progress, dst, a, b, background, background)
	})
}

// paintGrays removes the color of the first video and then adds the color of the second video.
//
// Parameters:
//   - s: the scene.
func paintGrays[T uint8 | uint16](s *scene) {
	var gray [2][]T
	for i := range gray {
		gray[i] = make([]T, s.width)
		for x := range gray[i] {
			gray[i][x] = T((s.limit + 1) / 2)
		}
	}
	eachRow(s, func(plane, y int, dst, a, b []T) {
		if plane == 3 || plane == 0 && !s.rgb {
			through(s.progress, dst, a, b, a, b)
			return
		}
		if s.rgb {
			for i := range gray {
				first, second, third := sceneRow[T](s, i, 0, y), sceneRow[T](s, i, 1, y), sceneRow[T](s, i, 2, y)
				for x := range gray[i] {
					gray[i][x] = T((int(first[x]) + int(second[x]) + int(third[x])) / 3)
				}
			}
		}
		through(s.progress, dst, a, b, gray[0], gray[1])
	})
}

// paintPixels shows the pictures with large pixels during the transition.
//
// Parameters:
//   - s: the scene.
func paintPixels[T uint8 | uint16](s *scene) {
	part := float32(math.Ceil(float64(min(s.progress, 1-s.progress)*50))) / 50
	size := (part + part) * float32(min(s.width, s.height)) / 20
	source := func(position, end int) int {
		if part <= 0 {
			return position
		}
		center := (float32(math.Floor(float64(float32(position)/size))) + 0.5) * size
		return int(min(center, float32(end-1)))
	}
	columns := make([]int, s.width)
	for x := range columns {
		columns[x] = source(x, s.width)
	}
	eachRow(s, func(plane, y int, dst, _, _ []T) {
		y = source(y, s.height)
		a, b := sceneRow[T](s, firstPicture, plane, y), sceneRow[T](s, secondPicture, plane, y)
		for x, column := range columns {
			dst[x] = T(mixed(float32(a[column]), float32(b[column]), s.progress))
		}
	})
}

// paintBlur blurs the pictures horizontally during the transition.
//
// Parameters:
//   - s: the scene.
func paintBlur[T uint8 | uint16](s *scene) {
	part := s.progress + s.progress
	if s.progress > 0.5 {
		part = 1 - s.progress + (1 - s.progress)
	}
	size := 1 + int(float32(s.width/2)*part)
	eachRow(s, func(_, _ int, dst, a, b []T) {
		var sumA, sumB float32
		for x := range size {
			sumA += float32(a[x])
			sumB += float32(b[x])
		}
		count := float32(size)
		for x := range dst {
			dst[x] = T(mixed(sumA/count, sumB/count, s.progress))
			if x+size < len(dst) {
				sumA += float32(int(a[x+size]) - int(a[x]))
				sumB += float32(int(b[x+size]) - int(b[x]))
			} else {
				sumA -= float32(a[x])
				sumB -= float32(b[x])
				count--
			}
		}
	})
}

// squeezed finds a position in a picture that becomes smaller. The result is negative if the picture does not have this
// position.
//
// Parameters:
//   - progress: refer to [scene].
//   - position: the position in the output.
//   - size: the size of the output.
func squeezed(progress float32, position, size int) int {
	if progress <= 0 {
		return -1
	}
	v := 0.5 + (float32(position)/float32(size)-0.5)/progress
	if v < 0 || v > 1 {
		return -1
	}
	return int(math.RoundToEven(float64(v * (float32(size) - 1))))
}

// paintSqueezedRows decreases the height of the first video.
//
// Parameters:
//   - s: the scene.
func paintSqueezedRows[T uint8 | uint16](s *scene) {
	eachRow(s, func(plane, y int, dst, _, b []T) {
		if y = squeezed(s.progress, y, s.height); y < 0 {
			copy(dst, b)
		} else {
			copy(dst, sceneRow[T](s, firstPicture, plane, y))
		}
	})
}

// paintSqueezedColumns decreases the width of the first video.
//
// Parameters:
//   - s: the scene.
func paintSqueezedColumns[T uint8 | uint16](s *scene) {
	columns := make([]int, s.width)
	for x := range columns {
		columns[x] = squeezed(s.progress, x, s.width)
	}
	eachRow(s, func(_, _ int, dst, a, b []T) {
		for x, column := range columns {
			if column < 0 {
				dst[x] = b[x]
			} else {
				dst[x] = a[column]
			}
		}
	})
}

// paintZoom increases the size of the first video and then fades to the second video.
//
// Parameters:
//   - s: the scene.
func paintZoom[T uint8 | uint16](s *scene) {
	zoom, weight := smooth(0.5, 1, s.progress), smooth(0, 0.5, s.progress)
	source := func(position, size int) int {
		v := 0.5 + float32((float32(position)/float32(size)-0.5)*zoom)
		return int(math.Ceil(float64(v * float32(size-1))))
	}
	columns := make([]int, s.width)
	for x := range columns {
		columns[x] = source(x, s.width)
	}
	eachRow(s, func(plane, y int, dst, _, b []T) {
		a := sceneRow[T](s, firstPicture, plane, source(y, s.height))
		for x, column := range columns {
			dst[x] = T(mixed(float32(a[column]), float32(b[x]), weight))
		}
	})
}

// paintContrast mixes the two videos with a factor that depends on their difference.
//
// Parameters:
//   - s: the scene.
//   - speed: returns the argument of a logarithm. Its parameter is the difference, from 0 to 1.
func paintContrast[T uint8 | uint16](s *scene, speed func(difference float32) float32) {
	unit := 1 / float32(s.limit)
	weights := make([]float32, s.limit+1)
	for i := range weights {
		weights[i] = libm.Pow32(s.progress, 1+libm.Log32(speed(float32(float32(i)*unit))))
	}
	eachRow(s, func(_, _ int, dst, a, b []T) {
		for x := range dst {
			difference := max(a[x], b[x]) - min(a[x], b[x])
			dst[x] = T(mixed(float32(a[x]), float32(b[x]), weights[difference]))
		}
	})
}

// customVariables are the names of the values in the expression for a transition.
var customVariables = []string{"X", "Y", "W", "H", "A", "B", "PLANE", "P"}

// customFunctions returns the functions that read a value of a picture: a0 to a3 and b0 to b3. The digit is the plane.
func customFunctions() []eval.Function {
	var functions []eval.Function
	for picture, name := range []string{"a", "b"} {
		for plane, digit := range []string{"0", "1", "2", "3"} {
			functions = append(functions, eval.Function{Name: name + digit, Parameters: 2, Call: func(c any, x, y float64) float64 {
				s := c.(*scene)
				column, row := int(min(max(x, 0), float64(s.width-1))), int(min(max(y, 0), float64(s.height-1)))
				plane := min(plane, len(s.out.Data)-1)
				if s.limit > 255 {
					return float64(sceneRow[uint16](s, picture, plane, row)[column])
				}
				return float64(sceneRow[uint8](s, picture, plane, row)[column])
			}})
		}
	}
	return functions
}

// paintExpression draws a custom transition.
//
// Parameters:
//   - s: the scene.
func paintExpression[T uint8 | uint16](s *scene) {
	values := []float64{0, 0, float64(s.width), float64(s.height), 0, 0, 0, float64(s.progress)}
	eachRow(s, func(plane, y int, dst, a, b []T) {
		values[1], values[6] = float64(y), float64(plane)
		for x := range dst {
			values[0], values[4], values[5] = float64(x), float64(a[x]), float64(b[x])
			dst[x] = T(int64(s.expression.EvalWith(values, s)))
		}
	})
}
