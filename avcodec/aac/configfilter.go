// Conversion from ADTS to MPEG-4 audio
// Copyright (c) 2009 Alex Converse <alex.converse@gmail.com>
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

// Ported to Go from libavcodec/bsf/aac_adtstoasc.c in FFmpeg 9.1.

package aac

import (
	"fmt"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "aac_adtstoasc", Codecs: []avcodec.ID{avcodec.AAC}, New: newConfigFilter,
	})
}

// configFilter removes the ADTS headers. The first packet gets a configuration of MPEG-4 audio as side data.
type configFilter struct {
	hasConfig bool // The stream had a configuration before the filter. Then the packets can be without a header.
	isStarted bool // The first packet with a header is complete.
}

// newConfigFilter makes the filter.
//
// Parameters:
//   - format: refer to [avcodec.BitstreamFilterDescriptor].
func newConfigFilter(format *avcodec.BitstreamFormat, _ *avutil.Options) (avcodec.BitstreamFilter, error) {
	f := &configFilter{hasConfig: len(format.Extradata) > 0}
	if f.hasConfig {
		if _, err := mpeg4audio.Parse(format.Extradata, true); err != nil {
			return nil, err
		}
	}
	return avcodec.PacketFilter(f.convert), nil
}

// convert removes the header of a packet.
//
// Parameters:
//   - p: the packet.
func (f *configFilter) convert(p *avcodec.Packet) error {
	if f.hasConfig && len(p.Data) >= 2 && (p.Data[0] != 0xFF || p.Data[1]>>4 != 0xF) {
		return nil
	}
	h, err := ParseADTSHeader(p.Data)
	if err != nil {
		return err
	}
	size := ADTSHeaderSize
	if h.HasChecksum {
		if h.Blocks > 1 {
			return fmt.Errorf("more than one block in a frame with a checksum: %w", avutil.ErrUnsupported)
		}
		size += 2
	}
	if len(p.Data) <= size {
		return fmt.Errorf("the packet has only %d bytes: %w", len(p.Data), avutil.ErrInvalidData)
	}
	p.Data = p.Data[size:]
	if f.isStarted {
		return nil
	}
	config := bitio.NewWriter(make([]byte, 0, 32))
	config.Bits(5, uint32(h.Object))
	config.Bits(4, uint32(h.RateIndex))
	config.Bits(4, uint32(h.ChannelConfig))
	config.Bits(3, 0) // Frames with 1024 samples, no core codec and no extension.
	if h.ChannelConfig == 0 {
		r := bitio.NewReader(p.Data)
		if r.Bits(3) != programElement {
			return fmt.Errorf("the layout of the channels is not at the start of the frame: %w", avutil.ErrUnsupported)
		}
		mpeg4audio.CopyProgramConfig(&config, &r)
		p.Data = r.Rest()
	}
	p.SideData.Set(avcodec.SideNewExtradata, config.Bytes())
	f.isStarted = true
	return nil
}

// programElement is the number of the element that contains a program configuration.
const programElement = 5
