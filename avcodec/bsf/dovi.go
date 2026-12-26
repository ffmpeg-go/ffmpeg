// Bitstream filter dovi_rpu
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

// Ported to Go from libavcodec/bsf/dovi_rpu.c in FFmpeg 9.1.

package bsf

import (
	"errors"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/av1"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/dovi"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	register("dovi_rpu", []string{"strip", "compression"}, newDolbyVision, avcodec.HEVC, avcodec.AV1)
}

// These are the types of the units that contain Dolby Vision in an HEVC stream.
const (
	unitRPU              = 62
	unitEnhancementLayer = 63
)

// dolbyVision writes the metadata of Dolby Vision again.
type dolbyVision struct {
	strip   bool // Remove the metadata.
	profile uint8
	in      *dovi.Reader
	out     *dovi.Writer
}

// newDolbyVision makes the filter dovi_rpu. It removes the metadata of Dolby Vision, or changes its packing.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newDolbyVision(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	strip := options.Bool("strip", false)
	packing := options.NamedInt("compression", dovi.PackingLimited, dovi.PackingNone, dovi.PackingExtended, map[string]int{
		"none": dovi.PackingNone, "limited": dovi.PackingLimited, "extended": dovi.PackingExtended,
	})
	if err := options.Err(); err != nil {
		return nil, err
	}
	if packing == dovi.PackingReserved {
		return nil, errors.New("the option compression cannot be 2")
	}
	f := &dolbyVision{strip: strip}
	if strip {
		format.SideData.Delete(avcodec.SideDolbyVision)
	} else if err := f.configure(format, packing); err != nil {
		return nil, err
	}
	if format.ID == avcodec.AV1 {
		return cbs.NewFilter(format, f.updateAV1)
	}
	return cbs.NewFilter(format, f.updateHEVC)
}

// configure finds the configurations of the input and of the output.
//
// Parameters:
//   - format: the format of the stream.
//   - packing: the packing for the output.
func (f *dolbyVision) configure(format *avcodec.BitstreamFormat, packing int) (err error) {
	input, isKnown := avcodec.UnpackSideData[avcodec.DolbyVision](format.SideData.Get(avcodec.SideDolbyVision))
	output := input
	if isKnown {
		err = dovi.SetPacking(&output, packing)
	} else {
		format.Warn("No Dolby Vision configuration record found? Generating one, but results may be invalid.")
		output, err = dovi.Configure(&format.Parameters, packing, format.Warn)
		input = output
	}
	if err != nil {
		return err
	}
	format.SideData.Set(avcodec.SideDolbyVision, avcodec.PackSideData(output))
	f.profile = output.Profile
	f.in, f.out = dovi.NewReader(input, format.Warn), dovi.NewWriter(output)
	return nil
}

// update writes an RPU again. The two RPUs have the form for [dovi.Reader.Read]. The result is nil if there is no metadata.
//
// Parameters:
//   - rpu: the RPU.
//   - p: the packet, or nil for the global header.
func (f *dolbyVision) update(rpu []byte, p *avcodec.Packet) ([]byte, error) {
	m, err := f.in.Read(rpu)
	if m == nil || err != nil {
		return nil, err
	}
	changed, err := f.out.Write(m, p != nil && !p.Key)
	if err != nil {
		return nil, err
	}
	return dovi.Pack(changed, f.profile), nil
}

// updateHEVC is a [cbs.Update]. The RPU is in the last unit of a packet.
func (f *dolbyVision) updateHEVC(units []cbs.Unit, p *avcodec.Packet) ([]cbs.Unit, error) {
	const header = 2
	if len(units) == 0 {
		return units, nil
	}
	last := &units[len(units)-1]
	switch {
	case last.Type != unitRPU && last.Type != unitEnhancementLayer:
		return units, nil
	case f.strip:
		return units[:len(units)-1], nil
	case last.Type == unitEnhancementLayer:
		return units, nil
	}
	rpu, err := f.update(last.Data[header:], p)
	if rpu != nil {
		last.Data = append(slices.Clone(last.Data[:header]), rpu...)
	}
	return units, err
}

// updateAV1 is a [cbs.Update]. The RPU is in a unit for metadata.
func (f *dolbyVision) updateAV1(units []cbs.Unit, p *avcodec.Packet) ([]cbs.Unit, error) {
	for i, u := range units {
		content, ok := u.Content.(*av1.OBU)
		if !ok || content.Metadata == nil || content.Metadata.ITUTT35 == nil {
			continue
		}
		metadata := content.Metadata.ITUTT35
		rpu, isRPU := strings.CutPrefix(string(metadata.Payload), dovi.ProviderCode)
		if metadata.CountryCode != dovi.CountryUSA || !isRPU {
			continue
		}
		if f.strip {
			return slices.Delete(units, i, i+1), nil
		}
		changed, err := f.update([]byte(rpu), p)
		if err != nil {
			return nil, err
		}
		if changed != nil {
			metadata.Payload = append([]byte(dovi.ProviderCode), changed...)
			break // Each packet has only one RPU.
		}
	}
	return units, nil
}
