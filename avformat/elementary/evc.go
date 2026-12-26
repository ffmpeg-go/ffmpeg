// Demuxer for EVC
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

// Ported to Go from libavformat/evcdec.c and libavformat/evc.h in FFmpeg 9.1.

package elementary

import (
	"encoding/binary"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/evc"
	"github.com/avsuite-go/ffmpeg/avformat"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "evc", LongName: "EVC Annex B", Extensions: []string{"evc"}, Options: []string{"framerate"},
		},
		Probe: probeEVC, GenericIndex: true, NoTimestamps: true,
		Open: openUnits(avcodec.EVC, "evc_frame_merge", func(r *avformat.Reader) unitReader { return evcReader{r} }),
	})
}

// evcReader reads a file that contains units with their sizes.
type evcReader struct{ reader *avformat.Reader }

// readUnit implements [unitReader].
func (e evcReader) readUnit(p *avcodec.Packet) error {
	prefix := e.reader.Peek(evc.SizeBytes)
	if len(prefix) == 0 {
		if err := e.reader.Err(); err != nil {
			return err
		}
		return io.EOF
	}
	if len(prefix) < evc.SizeBytes {
		return unexpected(io.EOF)
	}
	size := binary.BigEndian.Uint32(prefix)
	if size == 0 || size > math.MaxInt32-evc.SizeBytes {
		return unexpected(io.EOF)
	}
	if err := e.reader.ReadPacket(p, evc.SizeBytes+int(size)); err != nil {
		return err
	}
	if p.Corrupt {
		return unexpected(io.EOF)
	}
	return nil
}

// reset implements [unitReader].
func (evcReader) reset() {}

// probeEVC is the Probe function for EVC.
//
// Parameters:
//   - data: the start of the file.
func probeEVC(data []byte) int {
	counts := map[int]int{}
	for len(data) > evc.SizeBytes {
		size := int64(binary.BigEndian.Uint32(data))
		if data = data[evc.SizeBytes:]; size == 0 || size > int64(len(data)) {
			break
		}
		if kind, ok := evc.UnitType(data); ok {
			counts[kind]++
		}
		data = data[size:]
	}
	if counts[evc.UnitSPS] > 0 && counts[evc.UnitPPS] > 0 && (counts[evc.UnitKeySlice] > 0 || counts[evc.UnitSlice] > 3) {
		return aboveExtension
	}
	return 0
}
