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

package vp9_test

import (
	"encoding/binary"
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// size is the size of a frame.
type size struct{ width, height int }

// frameWriter writes frames with correct headers and random data. Almost all sequences of bits are correct data for the
// arithmetic decoder. Thus the blocks use all modes and all transforms, and encoders rarely do that.
type frameWriter struct {
	bitio.Writer
	random  *rand.Rand
	profile int
	twelve  bool // The samples have 12 bits, not 10.
	smallX  bool // The chroma planes have half the width.
	smallY  bool
	stored  [8]size
	largest int
}

// randomStream makes an IVF file with random frames.
//
// Parameters:
//   - seed: the start of the random numbers. It also selects the pixel format.
//   - frames: the number of frames.
//   - largest: the largest width and height.
func randomStream(seed uint64, frames, largest int) (file []byte) {
	w := &frameWriter{random: rand.New(rand.NewPCG(seed, 9)), profile: int(seed % 4), largest: largest}
	w.twelve, w.smallX, w.smallY = seed&4 != 0, seed&8 != 0, seed&16 != 0
	if w.profile&1 == 0 {
		w.smallX, w.smallY = true, true
	} else if w.smallX && w.smallY {
		w.smallX = false // These profiles do not permit 4:2:0.
	}
	for i := range frames {
		file = codectest.AppendIVF(file, "VP90", w.frame(i == 0 || w.chance(12)))
	}
	return file
}

// chance is true one time in n.
//
// Parameters:
//   - n: the number.
func (w *frameWriter) chance(n int) bool { return w.random.IntN(n) == 0 }

// flag writes a random bit and returns it.
//
// Parameters:
//   - n: the bit is true one time in n.
func (w *frameWriter) flag(n int) bool {
	v := w.chance(n)
	w.Flag(v)
	return v
}

// any writes random bits.
//
// Parameters:
//   - n: the number of bits.
func (w *frameWriter) any(n int) { w.Bits(n, w.random.Uint32()>>uint(32-n)) }

// colors writes the start code and the pixel format.
//
// Parameters:
//   - withFormat: false if the header has no format.
func (w *frameWriter) colors(withFormat bool) {
	w.Bits(24, 0x498342)
	if !withFormat {
		return
	}
	if w.profile >= 2 {
		w.Flag(w.twelve)
	}
	w.Bits(4, 1<<1) // Frames without a format have this color space. A change would start a color conversion in FFmpeg.
	if w.profile&1 != 0 {
		w.Flag(w.smallX)
		w.Flag(w.smallY)
		w.Flag(false)
	}
}

// size writes a size.
//
// Parameters:
//   - s: the size.
func (w *frameWriter) size(s size) {
	w.Bits(16, uint32(s.width-1))
	w.Bits(16, uint32(s.height-1))
}

// frame writes one frame.
//
// Parameters:
//   - key: true for a key frame.
func (w *frameWriter) frame(key bool) []byte {
	w.Writer = bitio.Writer{}
	w.Bits(2, 2)
	w.Bits(1, uint32(w.profile&1))
	w.Bits(1, uint32(w.profile>>1))
	if w.profile == 3 {
		w.Flag(false)
	}
	if !key && w.chance(15) {
		w.Flag(true) // Show a frame again.
		w.any(3)
		return w.Bytes()
	}
	w.Flag(false)
	w.Flag(!key)
	shown := !w.chance(5)
	w.Flag(shown)
	resilient := w.flag(6)
	now := size{1 + w.random.IntN(w.largest), 1 + w.random.IntN(w.largest)}
	refresh := 0xff
	if key {
		w.colors(true)
		w.size(now)
		w.Flag(false)
	} else {
		withoutMotion := !shown && w.flag(3)
		if !resilient {
			w.any(2)
		}
		refresh = w.random.IntN(256)
		if withoutMotion {
			// Profile 0 has no format in such a frame.
			w.colors(w.profile > 0)
			w.Bits(8, uint32(refresh))
			w.size(now)
			w.Flag(false)
		} else {
			w.Bits(8, uint32(refresh))
			now = w.references(now)
			w.flag(2)
			if !w.flag(2) {
				w.any(2)
			}
		}
	}
	for i := range w.stored {
		if refresh>>uint(i)&1 != 0 {
			w.stored[i] = now
		}
	}
	if !resilient {
		w.any(2)
	}
	w.any(2)
	w.coding()

	tiles := w.tiles(now.width)
	const modelSize = 500
	w.Bits(16, modelSize)
	data := w.noise(w.Bytes(), modelSize)
	for i := range tiles {
		n := now.width*now.height*2/tiles + 2000
		if w.chance(40) {
			n = 1 + w.random.IntN(200) // The data end before the last block.
		}
		if i < tiles-1 {
			data = binary.BigEndian.AppendUint32(data, uint32(n))
		}
		data = w.noise(data, n)
	}
	data[len(data)-1] = 0 // Some values show that the packet has more than one frame.
	return data
}

// noise adds random data for one arithmetic decoder.
//
// Parameters:
//   - data: the memory that the function extends.
//   - n: the number of bytes.
func (w *frameWriter) noise(data []byte, n int) []byte {
	data = append(data, byte(w.random.IntN(128))) // The first bit must be zero.
	for range n - 1 {
		data = append(data, byte(w.random.Uint32()))
	}
	return data
}

// references writes the references and the size of a frame with motion. All references have a permitted scale.
//
// Parameters:
//   - now: the size that the function uses if it agrees with the references.
//
// The result is the size of the frame.
func (w *frameWriter) references(now size) size {
	var (
		indexes [3]int
		signs   [3]bool
	)
	permitted := func(s size) bool {
		for _, i := range indexes {
			r := w.stored[i]
			if 2*s.width < r.width || 2*s.height < r.height || s.width > 16*r.width || s.height > 16*r.height {
				return false
			}
		}
		return true
	}
	for i := range indexes {
		indexes[i], signs[i] = w.random.IntN(8), w.chance(2)
	}
	copied := -1
	if !permitted(now) || w.chance(2) {
		copied = 0
		if now = w.stored[indexes[0]]; !permitted(now) {
			indexes[1], indexes[2] = indexes[0], indexes[0]
		}
	}
	for i, index := range indexes {
		w.Bits(3, uint32(index))
		w.Flag(signs[i])
	}
	if copied == 0 {
		w.Flag(true)
	} else {
		w.Bits(3, 0)
		w.size(now)
	}
	w.Flag(false)
	return now
}

// signed writes a random number and its sign.
//
// Parameters:
//   - n: the number of bits without the sign.
func (w *frameWriter) signed(n int) { w.any(n + 1) }

// coding writes the elements for the loop filter, the quantizers and the segments.
func (w *frameWriter) coding() {
	w.any(6 + 3)
	if w.flag(2) && w.flag(2) {
		for range 6 {
			if w.flag(2) {
				w.signed(6)
			}
		}
	}

	if w.chance(8) {
		w.Bits(8, 0) // This is the start of a frame without losses.
	} else {
		w.any(8)
	}
	for range 3 {
		if w.flag(6) {
			w.signed(4)
		}
	}

	if !w.flag(2) {
		return
	}
	if w.flag(2) {
		for range 7 {
			if w.flag(2) {
				w.any(8)
			}
		}
		if w.flag(2) {
			for range 3 {
				if w.flag(2) {
					w.any(8)
				}
			}
		}
	}
	if w.flag(2) {
		w.any(1)
		for range 8 {
			for feature, n := range []int{8, 6, 2, 0} {
				if w.flag(4) && n > 0 {
					w.any(n)
					if feature < 2 {
						w.any(1)
					}
				}
			}
		}
	}
}

// tiles writes the division of the frame.
//
// Parameters:
//   - width: the width of the frame.
//
// The result is the number of tiles.
func (w *frameWriter) tiles(width int) int {
	squares, log2 := (width+63)/64, 0
	for squares>>uint(log2+1) >= 4 {
		if log2++; !w.flag(2) {
			log2--
			break
		}
	}
	if w.flag(3) {
		log2++
		if w.flag(2) {
			log2++
		}
	}
	return 1 << uint(log2)
}
