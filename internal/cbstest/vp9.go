// Random headers of VP9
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

package cbstest

import (
	"encoding/binary"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/vpx"
)

// VP9 makes packets with random headers. Some packets have more than one frame.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - seed: a number that selects the stream. The low bits select the profile.
//   - count: the number of packets.
func VP9(tb testing.TB, seed uint64, count int) (packets [][]cbs.Unit) {
	const (
		mostWidth   = 1 << 10 // FFmpeg makes memory for the pictures, because it reads the start of each file.
		allFrames   = 0xFF
		mostInOne   = 8
		headerBytes = 100
	)
	g := NewGenerator(tb, avcodec.VP9, seed)
	profile := int(seed) & 3
	frame := func(isKey bool) cbs.Unit {
		tb.Helper()
		begin := func() ([]byte, int) {
			return g.start(nil, func(w *cbs.Coder) {
				w.WriteBits(2, 2) // The marker.
				w.WriteBits(1, uint32(profile&1))
				w.WriteBits(1, uint32(profile>>1))
				if profile == 3 {
					w.WriteBits(1, 0)
				}
				if isKey {
					w.WriteBits(2, 0)
				}
			}), headerBytes
		}
		return g.AnyUnit(tb, 0, begin, func(u *cbs.Unit) bool {
			h := u.Content.(*vpx.RawVP9Frame)
			if isKey && (h.IsInter || h.ShowExistingFrame) || h.FrameWidthMinus1 >= mostWidth || h.FrameHeightMinus1 >= mostWidth {
				return false
			}
			h.Data = append(h.Data[:min(len(h.Data), 20)], 0) // The last byte must not be the same as that of an index.
			if h.ShowExistingFrame {
				h.Data = nil
			}
			return true
		})
	}
	packets = append(packets, []cbs.Unit{frame(true)})
	for range count - 1 {
		units := []cbs.Unit{}
		for range 1 + max(0, g.Random.IntN(2*mostInOne)-mostInOne) {
			units = append(units, frame(g.Random.IntN(4) == 0))
		}
		packets = append(packets, units)
	}
	return packets
}

// VP9File returns an IVF file with the packets of [VP9].
//
// Parameters:
//   - tb, seed, count: refer to [VP9].
func VP9File(tb testing.TB, seed uint64, count int) []byte {
	tb.Helper()
	var packets [][]byte
	for _, units := range VP9(tb, seed, count) {
		packets = append(packets, Join(tb, avcodec.VP9, [][]cbs.Unit{units}))
	}
	return IVF("VP90", packets)
}

// IVF returns an IVF file with packets.
//
// Parameters:
//   - tag: the four characters for the codec.
//   - packets: the data of the packets.
func IVF(tag string, packets [][]byte) (file []byte) {
	order := binary.LittleEndian
	file = append(file, "DKIF\x00\x00\x20\x00"+tag...)
	file = order.AppendUint32(file, 640|480<<16)
	file = order.AppendUint32(file, 25)
	file = order.AppendUint32(file, 1)
	file = order.AppendUint64(file, uint64(len(packets)))
	for i, data := range packets {
		file = order.AppendUint32(file, uint32(len(data)))
		file = order.AppendUint64(file, uint64(i))
		file = append(file, data...)
	}
	return file
}
