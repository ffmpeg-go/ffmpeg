// Additional information about packets and streams
// Copyright (c) 2000, 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavcodec/packet.c and libavcodec/packet.h in FFmpeg 9.1.

package avcodec

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// SideDataType identifies additional information about a packet or a stream.
type SideDataType int

// These are the values of [SideDataType]. Their order is the same as in FFmpeg.
const (
	SidePalette SideDataType = iota
	SideNewExtradata
	SideParameterChange
	SideH263Macroblocks
	SideReplayGain
	SideDisplayMatrix
	SideStereo3D
	SideAudioService
	SideQualityStats
	SideFallbackTrack
	SideCPBProperties
	SideSkipSamples
	SideJapaneseDualMono
	SideStrings
	SideSubtitlePosition
	SideMatroskaBlockAdditional
	SideWebVTTIdentifier
	SideWebVTTSettings
	SideMetadataUpdate
	SideMPEGTSStreamID
	SideMasteringDisplay
	SideSpherical
	SideContentLightLevel
	SideClosedCaptions
	SideEncryptionInit
	SideEncryption
	SideActiveFormat
	SideProducerTime
	SideICCProfile
	SideDolbyVision
	SideTimecode
	SideHDR10Plus
	SideIAMFMixGain
	SideIAMFDemixing
	SideIAMFReconGain
	SideAmbientViewing
	SideFrameCropping
	SideLCEVC
	SideReferenceDisplays
	SideRTCPSenderReport
	SideEXIF
	SideHDR2094App5
	SideHEVCConfiguration
	SideGainMap
)

// sideDataNames contains the names that FFmpeg shows.
var sideDataNames = [...]string{
	SidePalette:                 "Palette",
	SideNewExtradata:            "New Extradata",
	SideParameterChange:         "Param Change",
	SideH263Macroblocks:         "H263 MB Info",
	SideReplayGain:              "Replay Gain",
	SideDisplayMatrix:           "Display Matrix",
	SideStereo3D:                "Stereo 3D",
	SideAudioService:            "Audio Service Type",
	SideQualityStats:            "Quality stats",
	SideFallbackTrack:           "Fallback track",
	SideCPBProperties:           "CPB properties",
	SideSkipSamples:             "Skip Samples",
	SideJapaneseDualMono:        "JP Dual Mono",
	SideStrings:                 "Strings Metadata",
	SideSubtitlePosition:        "Subtitle Position",
	SideMatroskaBlockAdditional: "Matroska BlockAdditional",
	SideWebVTTIdentifier:        "WebVTT ID",
	SideWebVTTSettings:          "WebVTT Settings",
	SideMetadataUpdate:          "Metadata Update",
	SideMPEGTSStreamID:          "MPEGTS Stream ID",
	SideMasteringDisplay:        "Mastering display metadata",
	SideSpherical:               "Spherical Mapping",
	SideContentLightLevel:       "Content light level metadata",
	SideClosedCaptions:          "A53 Closed Captions",
	SideEncryptionInit:          "Encryption initialization data",
	SideEncryption:              "Encryption info",
	SideActiveFormat:            "Active Format Description data",
	SideProducerTime:            "Producer Reference Time",
	SideICCProfile:              "ICC Profile",
	SideDolbyVision:             "DOVI configuration record",
	SideTimecode:                "SMPTE ST 12-1:2014 timecode",
	SideHDR10Plus:               "HDR10+ Dynamic Metadata (SMPTE 2094-40)",
	SideIAMFMixGain:             "IAMF Mix Gain Parameter Data",
	SideIAMFDemixing:            "IAMF Demixing Info Parameter Data",
	SideIAMFReconGain:           "IAMF Recon Gain Info Parameter Data",
	SideAmbientViewing:          "Ambient viewing environment",
	SideFrameCropping:           "Frame Cropping",
	SideLCEVC:                   "LCEVC NAL data",
	SideReferenceDisplays:       "3D Reference Displays Info",
	SideRTCPSenderReport:        "RTCP Sender Report",
	SideEXIF:                    "EXIF metadata",
	SideHDR2094App5:             "HDR Dynamic Metadata (SMPTE 2094-50)",
	SideHEVCConfiguration:       "HEVC enhancement-layer decoder configuration",
	SideGainMap:                 "Gain Map Parameters",
}

// String returns the name that FFmpeg shows.
func (t SideDataType) String() string { return sideDataNames[t] }

// SideData is additional information about a packet or a stream. Data has the same bytes as in FFmpeg on a little-endian
// computer, thus muxers can compare and copy it. Do not change the bytes, because several packets can share them.
type SideData struct {
	Type SideDataType
	Data []byte
}

// SideDataList is a list of [SideData]. Each type occurs a maximum of one time.
type SideDataList []SideData

// Get returns the data of a type. The result is nil if the list does not have it.
//
// Parameters:
//   - t: the type.
func (l SideDataList) Get(t SideDataType) []byte {
	for _, s := range l {
		if s.Type == t {
			return s.Data
		}
	}
	return nil
}

// Has tells if the list has a type. The data can be empty.
//
// Parameters:
//   - t: the type.
func (l SideDataList) Has(t SideDataType) bool {
	return slices.ContainsFunc(l, func(s SideData) bool { return s.Type == t })
}

// Set adds data. It replaces the data of the same type. Other lists that use the same memory do not change.
//
// Parameters:
//   - t: the type.
//   - data: the data.
func (l *SideDataList) Set(t SideDataType, data []byte) {
	list := slices.Clone(*l)
	for i := range list {
		if list[i].Type == t {
			list[i].Data = data
			*l = list
			return
		}
	}
	*l = append(list, SideData{t, data})
}

// Delete removes the data of a type. The last entry fills its position, as in FFmpeg.
//
// Parameters:
//   - t: the type.
func (l *SideDataList) Delete(t SideDataType) {
	i := slices.IndexFunc(*l, func(s SideData) bool { return s.Type == t })
	if i < 0 {
		return
	}
	list := slices.Clone(*l)
	last := len(list) - 1
	list[i] = list[last]
	*l = list[:last]
}

// AllSideData returns the side data of a packet and an entry for the samples to skip, if there are any. It is for formats
// that show or store the side data as it is in FFmpeg.
func (p *Packet) AllSideData() SideDataList {
	list := p.SideData
	if p.SkipStart > 0 || p.SkipEnd > 0 {
		data := binary.LittleEndian.AppendUint32(nil, uint32(p.SkipStart))
		data = binary.LittleEndian.AppendUint32(data, uint32(p.SkipEnd))
		list.Set(SideSkipSamples, append(data, 0, 0)) // The last bytes are the reasons, which are always zero here.
	}
	return list
}

// PackStrings returns the data for [SideStrings].
//
// Parameters:
//   - tags: the metadata.
func PackStrings(tags *avutil.Dict) []byte {
	data := []byte{}
	for key, value := range tags.All() {
		data = append(append(data, key...), 0)
		data = append(append(data, value...), 0)
	}
	return data
}

// UnpackStrings reads the data of [SideStrings].
//
// Parameters:
//   - data: the data.
func UnpackStrings(data []byte) (tags avutil.Dict, err error) {
	for len(data) > 0 {
		key, rest, hasValue := bytes.Cut(data, []byte{0})
		value, rest, hasEnd := bytes.Cut(rest, []byte{0})
		if !hasValue || !hasEnd {
			return tags, fmt.Errorf("the strings in the side data are damaged: %w", avutil.ErrInvalidData)
		}
		tags.Set(string(key), string(value))
		data = rest
	}
	return tags, nil
}
