// Universal labels of MXF files
// Copyright (c) 2006 SmartJog S.A., Baptiste Coudurier <baptiste dot coudurier at smartjog dot com>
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

// Ported to Go from libavformat/mxf.c and libavformat/mxfdec.c in FFmpeg 9.1.

package mxf

import (
	"encoding/hex"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// ul is a universal label: the name of a key, of a codec or of another property. MXF also uses numbers with this size to
// connect the parts of the header.
type ul [16]byte

// name reads a universal label from a text. It panics if the text is not correct, because only the tables of this package
// use it.
//
// Parameters:
//   - text: 32 hexadecimal digits, with a space after each 8 digits.
func name(text string) (u ul) {
	if n, err := hex.Decode(u[:], []byte(strings.ReplaceAll(text, " ", ""))); err != nil || n != len(u) {
		panic("incorrect universal label " + text)
	}
	return u
}

// matches compares the start of two labels. It ignores the version of the register, which is the byte 7.
//
// Parameters:
//   - other: the other label.
//   - length: the number of bytes to compare.
func (u *ul) matches(other *ul, length int) bool {
	for i := range length {
		if i != 7 && u[i] != other[i] {
			return false
		}
	}
	return true
}

// hasPrefix tells if a label starts with some bytes. It also compares the version.
//
// Parameters:
//   - prefix: a label with these bytes at the start.
//   - length: the number of bytes.
func (u *ul) hasPrefix(prefix *ul, length int) bool {
	return string(u[:length]) == string(prefix[:length])
}

// wrapKind tells how the wrapping byte of a label shows the size of the parts of the essence. Essence is the name of the
// media data in this format.
type wrapKind int

// These are the values of [wrapKind].
const (
	wrapNormal wrapKind = iota
	wrapD10
	wrapRawAudio
	wrapRawVideo
	wrapJPEG2000
)

// label gives the meaning of a universal label.
type label[T any] struct {
	ul       ul
	match    int // The number of bytes to compare.
	value    T
	wrapAt   int // The position of the wrapping byte in the label, or zero.
	wrapKind wrapKind
	name     string // The name of the type of the data, or empty.
}

// find returns the first entry for a label, or nil.
//
// Parameters:
//   - table: the entries.
//   - key: the label.
func find[T any](table []label[T], key *ul) *label[T] {
	for i := range table {
		if table[i].ul.matches(key, table[i].match) {
			return &table[i]
		}
	}
	return nil
}

// lookup returns the value for a label.
//
// Parameters:
//   - table: the entries.
//   - key: the label.
//   - other: the result if the table does not contain the label.
func lookup[T any](table []label[T], key *ul, other T) T {
	if entry := find(table, key); entry != nil {
		return entry.value
	}
	return other
}

// ancillaryData is the codec for the data that is between the pictures of a video signal, such as captions.
const ancillaryData avcodec.ID = "smpte_436m_anc"

// speaker is the meaning of the label of an audio channel.
type speaker struct {
	channel string
	service avcodec.AudioService
}

// These are the keys of the parts of a file. Some names have only a part of the key.
var (
	keyHeaderPartition   = name("060e2b34 02050101 0d010201 01020000") // 14 bytes.
	keyPrimer            = name("060e2b34 02050101 0d010201 01050100")
	keyRandomIndex       = name("060e2b34 02050101 0d010201 01110100")
	keyEssence           = name("060e2b34 01020101 0d010301 00000000") // 12 bytes.
	keyAvidEssence       = name("060e2b34 01020101 0e040301 00000000") // 12 bytes.
	keyCanopusEssence    = name("060e2b34 0102010a 0e0f0301 00000000") // 12 bytes.
	keySystemItemContent = name("060e2b34 02050101 0d010301 04000000") // 13 bytes.
	keySystemItemGeneric = name("060e2b34 02530101 0d010301 14000000") // 13 bytes.
	keyEncrypted         = name("060e2b34 02040107 0d010301 027e0100")
	keyPreface           = structural(0x2F)
	keyIdentification    = structural(0x30)
	keyStorage           = structural(0x18) // The lists of the packages and of the essence containers.
	keyIndexSegment      = name("060e2b34 02530101 0d010201 01100100")
	keyCryptographic     = name("060e2b34 02530101 0d010401 02020000")
	keyFFV1Descriptor    = name("060e2b34 02530101 0d010101 01018103")
	encryptedEssence     = name("060e2b34 04010107 0d010301 020b0100") // The value of a descriptor for encrypted essence.
	intraOnlyContainer   = name("060e2b34 04010101 0d010301 02010000") // 14 bytes, D-10.
	jpeg2000Container    = name("060e2b34 04010107 0d010301 020c0000") // 14 bytes.
	intraOnlyH264        = name("060e2b34 0401010a 04010202 01320000") // 14 bytes.
	intraOnlyJPEG2000    = name("060e2b34 04010107 04010202 03010100") // 14 bytes.
	narrowAVCIntra       = name("060e2b34 0401010a 04010202 01322100") // 15 bytes. The last byte is from 1 to 4.
	uncompressedAvid     = name("060e2b34 04010101 0e040301 01030100") // 15 bytes.
)

// These are the names of properties that do not have a constant local tag.
var (
	propertySourceContainer = name("060e2b34 01010109 06010102 02000000")
	propertySonyExtradata   = name("060e2b34 04010101 0e060602 02010000")
	propertyFFV1Extradata   = name("060e2b34 0101010e 0401060c 01000000")
	propertyAvidProject     = name("a5fb7b25 f61594b9 62fc3717 492d42bf")
	propertyJPEG2000Size    = name("060e2b34 0101010a 04010603 01000000")
	propertyMostLight       = name("060e2b34 0101010e 0e200401 05030101")
	propertyMostMeanLight   = name("060e2b34 0101010e 0e200401 05030102")
	propertyPrimaries       = name("060e2b34 0101010e 04200401 01010000")
	propertyWhitePoint      = name("060e2b34 0101010e 04200401 01020000")
	propertyMostLuminance   = name("060e2b34 0101010e 04200401 01030000")
	propertyLeastLuminance  = name("060e2b34 0101010e 04200401 01040000")
	propertySubDescriptors  = name("060e2b34 01010109 06010104 06100000")
	propertyLabelDictionary = name("060e2b34 0101010e 01030701 01000000")
	propertyGroupsLinks     = name("060e2b34 0101010e 01030701 04000000")
	propertyLabelLink       = name("060e2b34 0101010e 01030701 05000000")
	propertyGroupLink       = name("060e2b34 0101010e 01030701 06000000")
	propertyChannelNumber   = name("060e2b34 0101010e 0103040a 00000000")
	propertySpokenLanguage  = name("060e2b34 0101010d 03010102 03150000")
)

// These are the types of the texts in a tagged value.
const (
	indirectLittleEndian = "\x4c\x00\x02\x10\x01\x00\x00\x00\x00\x06\x0e\x2b\x34\x01\x04\x01\x01"
	indirectBigEndian    = "\x42\x01\x10\x02\x00\x00\x00\x00\x00\x06\x0e\x2b\x34\x01\x04\x01\x01"
)

// pixelLayouts gives the pixel formats for the texts that describe the components of a pixel. Each component has a letter and
// a number of bits.
var pixelLayouts = map[string]avutil.PixelFormat{
	"A\x08B\x08G\x08R\x08": avutil.PixelFormatABGR, "A\x08R\x08G\x08B\x08": avutil.PixelFormatARGB,
	"B\x08G\x08R\x08": avutil.PixelFormatBGR24, "B\x08G\x08R\x08A\x08": avutil.PixelFormatBGRA,
	"R\x08G\x08B\x08": avutil.PixelFormatRGB24, "R\x08G\x08B\x08A\x08": avutil.PixelFormatRGBA,
	"F\x04R\x04G\x04B\x04": avutil.PixelFormatRGB444BE, "F\x01R\x05G\x05B\x05": avutil.PixelFormatRGB555BE,
	"R\x05G\x06B\x05": avutil.PixelFormatRGB565BE, "R\x08r\x08G\x08g\x08B\x08b\x08": avutil.PixelFormatRGB48BE,
	"R\x10G\x10B\x10": avutil.PixelFormatRGB48BE, "r\x08R\x08g\x08G\x08b\x08B\x08": avutil.PixelFormatRGB48LE,
	"P\x08": avutil.PixelFormatPAL8, "A\x08": avutil.PixelFormatGRAY8,
}

// trackTypes gives the types of the tracks.
var trackTypes = []label[avcodec.MediaType]{
	{ul: name("060e2b34 04010101 01030202 01000000"), match: 13, value: avcodec.Video},
	{ul: name("060e2b34 04010101 01030202 02000000"), match: 13, value: avcodec.Audio},
	{ul: name("060e2b34 04010101 01030202 03000000"), match: 13, value: avcodec.Data},
	{ul: name("807d0060 08143e6f 6f3c8ce1 6cef11d2"), match: 16, value: avcodec.Video}, // LegacyPicture Avid Media Composer MXF
	{ul: name("807d0060 08143e6f 78e1ebe1 6cef11d2"), match: 16, value: avcodec.Audio}, // LegacySound Avid Media Composer MXF
}

// codecs gives the codecs of the descriptors.
var codecs = []label[avcodec.ID]{
	{ul: name("060e2b34 04010103 04010202 01011100"), match: 14, value: avcodec.MPEG2Video}, // MP@ML Long GoP
	{ul: name("060e2b34 04010101 04010202 01020101"), match: 14, value: avcodec.MPEG2Video}, // D-10 50Mbps PAL
	{ul: name("060e2b34 04010103 04010202 01030300"), match: 14, value: avcodec.MPEG2Video}, // MP@HL Long GoP
	{ul: name("060e2b34 04010103 04010202 01040200"), match: 14, value: avcodec.MPEG2Video}, // 422P@HL I-Frame
	{ul: name("060e2b34 04010103 04010202 01200203"), match: 14, value: avcodec.MPEG4},      // XDCAM proxy_pal030926.mxf
	{ul: name("060e2b34 04010101 04010202 02010200"), match: 13, value: "dvvideo"},          // DV25 IEC PAL
	{ul: name("060e2b34 04010107 04010202 03010100"), match: 14, value: avcodec.JPEG2000},   // JPEG 2000 code stream
	{ul: name("060e2b34 0401010a 04010202 04010000"), match: 14, value: avcodec.VC1},        // VC1 SP@LL
	{ul: name("060e2b34 0401010a 04010202 04020000"), match: 14, value: avcodec.VC1},        // VC1 SP@ML
	{ul: name("060e2b34 0401010a 04010202 04030000"), match: 14, value: avcodec.VC1},        // VC1 MP@LL
	{ul: name("060e2b34 0401010a 04010202 04040000"), match: 14, value: avcodec.VC1},        // VC1 MP@ML
	{ul: name("060e2b34 0401010a 04010202 04050000"), match: 14, value: avcodec.VC1},        // VC1 MP@HL
	{ul: name("060e2b34 0401010a 04010202 04060000"), match: 14, value: avcodec.VC1},        // VC1 AP@L0
	{ul: name("060e2b34 0401010a 04010202 04070000"), match: 14, value: avcodec.VC1},        // VC1 AP@L1
	{ul: name("060e2b34 0401010a 04010202 04080000"), match: 14, value: avcodec.VC1},        // VC1 AP@L2
	{ul: name("060e2b34 0401010a 04010202 04090000"), match: 14, value: avcodec.VC1},        // VC1 AP@L3
	{ul: name("060e2b34 0401010a 04010202 040a0000"), match: 14, value: avcodec.VC1},        // VC1 AP@L4
	{ul: name("060e2b34 04010101 04010201 7f000000"), match: 13, value: avcodec.RawVideo},   // uncompressed
	{ul: name("060e2b34 0401010a 04010201 01020100"), match: 15, value: avcodec.RawVideo},   // uncompressed 422 8-bit
	{ul: name("060e2b34 04010101 04010202 71000000"), match: 13, value: "dnxhd"},            // SMPTE VC-3/DNxHD
	{ul: name("060e2b34 04010101 04010202 03020000"), match: 14, value: "dnxhd"},            // SMPTE VC-3/DNxHD
	{ul: name("060e2b34 04010101 0e040201 02040100"), match: 16, value: "dnxhd"},            // SMPTE VC-3/DNxHD Legacy Avid Media Composer MXF
	{ul: name("060e2b34 0401010d 04010202 03070100"), match: 14, value: "dnxuc"},            // DNxUncompressed/SMPTE RDD 50
	{ul: name("060e2b34 0401010a 04010202 01320000"), match: 14, value: avcodec.H264},       // H.264/MPEG-4 AVC Intra
	{ul: name("060e2b34 0401010a 04010202 01311101"), match: 14, value: avcodec.H264},       // H.264/MPEG-4 AVC SPS/PPS in-band
	{ul: name("060e2b34 0401010a 04010201 01020201"), match: 16, value: "v210"},             // V210
	{ul: name("060e2b34 04010101 0e040201 02110000"), match: 14, value: avcodec.ProRes},     // Avid MC7 ProRes
	{ul: name("060e2b34 0401010d 04010202 03060000"), match: 14, value: avcodec.ProRes},     // Apple ProRes
	{ul: name("060e2b34 0401010d 04010202 03090100"), match: 15, value: "ffv1"},             // FFV1 V0
	{ul: name("060e2b34 0401010d 04010202 03090200"), match: 15, value: "ffv1"},             // FFV1 V1
	{ul: name("060e2b34 0401010d 04010202 03090400"), match: 15, value: "ffv1"},             // FFV1 V3
	{ul: name("060e2b34 04010103 04020202 03030100"), match: 14, value: avcodec.AAC},        // MPEG-2 AAC ADTS (legacy)
	{ul: name("060e2b34 04010101 04020201 00000000"), match: 13, value: avcodec.PCMS16LE},   // uncompressed
	{ul: name("060e2b34 04010101 04020201 7f000000"), match: 13, value: avcodec.PCMS16LE},
	{ul: name("060e2b34 04010107 04020201 7e000000"), match: 13, value: "pcm_s16be"},     // From Omneon MXF file
	{ul: name("060e2b34 04010104 04020202 03010100"), match: 15, value: avcodec.PCMAlaw}, // XDCAM Proxy C0023S01.mxf
	{ul: name("060e2b34 04010101 04020202 03020100"), match: 15, value: avcodec.AC3},
	{ul: name("060e2b34 04010101 04020202 03020500"), match: 15, value: avcodec.MP2}, // MP2 or MP3
	{ul: name("060e2b34 0401010d 04020202 04030000"), match: 14, value: avcodec.AAC}, // MPEG-2 AAC SMPTE 381-4
	{ul: name("060e2b34 0401010d 04020202 04040000"), match: 14, value: avcodec.AAC}, // MPEG-4 AAC SMPTE 381-4
}

// pixelFormats gives the pixel formats for the codec of raw video.
var pixelFormats = []label[avutil.PixelFormat]{
	{ul: name("060e2b34 0401010a 04010201 01020101"), match: 16, value: avutil.PixelFormatUYVY422},
	{ul: name("060e2b34 0401010a 04010201 01020102"), match: 16, value: avutil.PixelFormatYUYV422},
}

// primaries gives the color primaries.
var primaries = []label[avutil.ColorPrimaries]{
	{ul: name("060e2b34 04010106 04010101 03010000"), match: 14, value: avutil.PrimariesSMPTE170M}, // SMPTE 170M
	{ul: name("060e2b34 04010106 04010101 03020000"), match: 14, value: avutil.PrimariesBT470BG},   // ITU-R BT.470 PAL
	{ul: name("060e2b34 04010106 04010101 03030000"), match: 14, value: avutil.PrimariesBT709},     // ITU-R BT.709
	{ul: name("060e2b34 0401010d 04010101 03040000"), match: 14, value: avutil.PrimariesBT2020},    // ITU-R BT.2020
	{ul: name("060e2b34 0401010d 04010101 03050000"), match: 14, value: avutil.PrimariesSMPTE428},  // SMPTE-DC28 DCDM
	{ul: name("060e2b34 0401010d 04010101 03060000"), match: 14, value: avutil.PrimariesSMPTE432},  // P3D65
	{ul: name("060e2b34 0401010d 04010101 03080000"), match: 14, value: avutil.PrimariesSMPTE428},  // Cinema Mezzanine
	{ul: name("060e2b34 0401010d 04010101 030a0000"), match: 14, value: avutil.PrimariesSMPTE431},  // P3DCI
	// These entries are only for writing.
	{ul: name("060e2b34 04010106 04010101 03010000"), match: 14, value: avutil.PrimariesSMPTE240M}, // = AVCOL_PRI_SMPTE170M
}

// transfers gives the transfer functions of the colors.
var transfers = []label[avutil.ColorTransfer]{
	{ul: name("060e2b34 04010101 04010101 01010000"), match: 14, value: avutil.TransferGamma22},    // ITU-R BT.470
	{ul: name("060e2b34 04010101 04010101 01020000"), match: 14, value: avutil.TransferBT709},      // ITU-R BT.709
	{ul: name("060e2b34 04010101 04010101 01030000"), match: 14, value: avutil.TransferSMPTE240M},  // SMPTE 240M
	{ul: name("060e2b34 04010101 04010101 01040000"), match: 14, value: avutil.TransferBT709},      // SMPTE 274/296M (must appear after ITU-R BT.709)
	{ul: name("060e2b34 04010106 04010101 01050000"), match: 14, value: avutil.TransferBT1361ECG},  // ITU-R BT.1361
	{ul: name("060e2b34 04010106 04010101 01060000"), match: 14, value: avutil.TransferLinear},     // Linear
	{ul: name("060e2b34 04010108 04010101 01070000"), match: 14, value: avutil.TransferSMPTE428},   // SMPTE-DC28 DCDM
	{ul: name("060e2b34 0401010d 04010101 01080000"), match: 14, value: avutil.TransferIEC6196624}, // IEC 61966-2-4 xvYCC
	{ul: name("060e2b34 0401010e 04010101 01090000"), match: 14, value: avutil.TransferBT202010},   // ITU-R BT.2020
	{ul: name("060e2b34 0401010d 04010101 010a0000"), match: 14, value: avutil.TransferSMPTE2084},  // SMPTE ST 2084
	{ul: name("060e2b34 0401010d 04010101 010b0000"), match: 14, value: avutil.TransferAribStdB67}, // Hybrid Log-Gamma OETF
	// These entries are only for writing.
	{ul: name("060e2b34 04010101 04010101 01010000"), match: 14, value: avutil.TransferGamma28},   // = AVCOL_TRC_GAMMA22
	{ul: name("060e2b34 04010101 04010101 01020000"), match: 14, value: avutil.TransferSMPTE170M}, // = AVCOL_TRC_BT709
	{ul: name("060e2b34 0401010e 04010101 01090000"), match: 14, value: avutil.TransferBT202012},  // = AVCOL_TRC_BT2020_10
}

// spaces gives the equations of the colors.
var spaces = []label[avutil.ColorSpace]{
	{ul: name("060e2b34 04010101 04010101 02010000"), match: 14, value: avutil.SpaceBT470BG},   // ITU-R BT.601
	{ul: name("060e2b34 04010101 04010101 02020000"), match: 14, value: avutil.SpaceBT709},     // ITU-R BT.709
	{ul: name("060e2b34 04010106 04010101 02030000"), match: 14, value: avutil.SpaceSMPTE240M}, // SMPTE 240M
	{ul: name("060e2b34 0401010d 04010101 02040000"), match: 14, value: avutil.SpaceYCgCo},     // YCgCo
	{ul: name("060e2b34 0401010d 04010101 02050000"), match: 14, value: avutil.SpaceRGB},       // GBR
	{ul: name("060e2b34 0401010d 04010101 02060000"), match: 14, value: avutil.SpaceBT2020NCL}, // ITU-R BT.2020 Non-Constant Luminance
	// These entries are only for writing.
	{ul: name("060e2b34 04010101 04010101 02010000"), match: 14, value: avutil.SpaceSMPTE170M}, // = AVCOL_SPC_BT470BG
}

// pictureContainers gives the methods to put video into the file.
var pictureContainers = []label[avcodec.ID]{
	{ul: name("060e2b34 04010107 0d010301 020c0100"), match: 14, value: avcodec.JPEG2000, wrapAt: 14, wrapKind: wrapJPEG2000},
	{ul: name("060e2b34 04010102 0d010301 02106001"), match: 14, value: avcodec.H264, wrapAt: 15},                          // H.264
	{ul: name("060e2b34 04010102 0d010301 02110100"), match: 14, value: "dnxhd", wrapAt: 14},                               // VC-3
	{ul: name("060e2b34 0401010d 0d010301 021e0100"), match: 14, value: "dnxuc", wrapAt: 14},                               // DNxUncompressed / SMPTE RDD 50
	{ul: name("060e2b34 04010102 0d010301 02120100"), match: 14, value: avcodec.VC1, wrapAt: 14},                           // VC-1
	{ul: name("060e2b34 04010102 0d010301 02140100"), match: 14, value: "tiff", wrapAt: 14},                                // TIFF
	{ul: name("060e2b34 04010102 0d010301 02150100"), match: 14, value: "dirac", wrapAt: 14},                               // VC-2
	{ul: name("060e2b34 04010102 0d010301 021b0100"), match: 14, value: "cfhd", wrapAt: 14},                                // VC-5
	{ul: name("060e2b34 04010102 0d010301 021c0100"), match: 14, value: avcodec.ProRes, wrapAt: 14},                        // ProRes
	{ul: name("060e2b34 04010102 0d010301 02046001"), match: 14, value: avcodec.MPEG2Video, wrapAt: 15},                    // MPEG-ES
	{ul: name("060e2b34 04010101 0d010301 02010401"), match: 14, value: avcodec.MPEG2Video, wrapAt: 15, wrapKind: wrapD10}, // SMPTE D-10 mapping
	{ul: name("060e2b34 0401010d 0d010301 02230100"), match: 14, value: "ffv1", wrapAt: 14},
	{ul: name("060e2b34 04010101 0d010301 02024101"), match: 14, value: "dvvideo", wrapAt: 15}, // DV 625 25mbps
	{ul: name("060e2b34 04010101 0d010301 02050000"), match: 14, value: avcodec.RawVideo, wrapAt: 15, wrapKind: wrapRawVideo},
	{ul: name("060e2b34 0401010a 0e0f0301 02200101"), match: 15, value: "hq_hqa"},
	{ul: name("060e2b34 0401010a 0e0f0301 02200201"), match: 15, value: "hqx"},
	{ul: name("060e2b34 0401010a 0e150004 02100001"), match: 16, value: avcodec.HEVC, wrapAt: 15}, // Canon XF-HEVC
	{ul: name("060e2b34 010101ff 4b464141 000d4d4f"), match: 14, value: avcodec.RawVideo},         // Legacy ?? Uncompressed Picture
}

// soundContainers gives the methods to put audio into the file.
var soundContainers = []label[avcodec.ID]{
	{ul: name("060e2b34 04010101 0d010301 02060100"), match: 14, value: avcodec.PCMS16LE, wrapAt: 14, wrapKind: wrapRawAudio}, // BWF
	{ul: name("060e2b34 04010102 0d010301 02044001"), match: 14, value: avcodec.MP2, wrapAt: 15},                              // MPEG-ES
	{ul: name("060e2b34 04010101 0d010301 02010101"), match: 14, value: avcodec.PCMS16LE, wrapAt: 13},                         // D-10 Mapping 50Mbps PAL Extended Template
	{ul: name("060e2b34 010101ff 4b464141 000d4d4f"), match: 14, value: avcodec.PCMS16LE},                                     // 0001GL00.MXF.A1.mxf_opatom.mxf
	{ul: name("060e2b34 04010103 04020202 03030100"), match: 14, value: avcodec.AAC},                                          // MPEG-2 AAC ADTS (legacy)
	{ul: name("060e2b34 0401010d 0d010301 02160000"), match: 14, value: avcodec.AAC, wrapAt: 14},                              // AAC ADIF (SMPTE 381-4)
	{ul: name("060e2b34 0401010d 0d010301 02170000"), match: 14, value: avcodec.AAC, wrapAt: 14},                              // AAC ADTS (SMPTE 381-4)
	{ul: name("060e2b34 0401010d 0d010301 02180000"), match: 14, value: avcodec.AAC, wrapAt: 14},                              // AAC LATM/LOAS (SMPTE 381-4)
}

// dataContainers gives the methods to put other data into the file.
var dataContainers = []label[avcodec.ID]{
	{ul: name("060e2b34 04010109 0d010301 020d0000"), match: 16, value: avcodec.None, wrapAt: 11, name: "vbi_smpte_436M"},
	{ul: name("060e2b34 04010109 0d010301 020e0000"), match: 16, value: ancillaryData, wrapAt: 11, name: "vbi_vanc_smpte_436M"},
	{ul: name("060e2b34 04010109 0d010301 02130101"), match: 16, value: "ttml"},
}

// speakers gives the channels for the labels of an audio descriptor.
var speakers = map[ul]speaker{
	name("060e2b34 0401010d 03020101 00000000"): {channel: "FL"},                                           // Left
	name("060e2b34 0401010d 03020102 00000000"): {channel: "FR"},                                           // Right
	name("060e2b34 0401010d 03020103 00000000"): {channel: "FC"},                                           // Center
	name("060e2b34 0401010d 03020104 00000000"): {channel: "LFE"},                                          // Low Frequency Effects
	name("060e2b34 0401010d 03020105 00000000"): {channel: "SL"},                                           // Left Surround
	name("060e2b34 0401010d 03020106 00000000"): {channel: "SR"},                                           // Right Surround
	name("060e2b34 0401010d 03020107 00000000"): {channel: "SSL"},                                          // Left Side Surround
	name("060e2b34 0401010d 03020108 00000000"): {channel: "SSR"},                                          // Right Side Surround
	name("060e2b34 0401010d 03020109 00000000"): {channel: "BL"},                                           // Left Rear Surround
	name("060e2b34 0401010d 0302010a 00000000"): {channel: "BR"},                                           // Right Rear Surround
	name("060e2b34 0401010d 0302010b 00000000"): {channel: "FLC"},                                          // Left Center
	name("060e2b34 0401010d 0302010c 00000000"): {channel: "FRC"},                                          // Right Center
	name("060e2b34 0401010d 0302010d 00000000"): {channel: "BC"},                                           // Center Surround
	name("060e2b34 0401010d 0302010e 00000000"): {channel: "FC", service: avcodec.ServiceVisuallyImpaired}, // Hearing impaired audio channel
	name("060e2b34 0401010d 0302010f 00000000"): {channel: "FC", service: avcodec.ServiceHearingImpaired},  // Visually impaired narrative audio channel
	name("060e2b34 0401010d 03020120 03000000"): {channel: "DL"},                                           // Left Total
	name("060e2b34 0401010d 03020120 04000000"): {channel: "DR"},                                           // Right Total
	name("060e2b34 0401010d 03020130 01010000"): {channel: "TFL"},                                          // Left Height
	name("060e2b34 0401010d 03020130 01020000"): {channel: "TFR"},                                          // Right Height
	name("060e2b34 0401010d 03020130 01030000"): {channel: "TFC"},                                          // Center Height
	name("060e2b34 0401010d 03020130 01040000"): {channel: "TTL"},                                          // Left Surround Height
	name("060e2b34 0401010d 03020130 01050000"): {channel: "TTR"},                                          // Right Surround Height
	name("060e2b34 0401010d 03020130 01060000"): {channel: "TSL"},                                          // Left Side Surround Height
	name("060e2b34 0401010d 03020130 01070000"): {channel: "TSR"},                                          // Right Side Surround Height
	name("060e2b34 0401010d 03020130 01080000"): {channel: "TBL"},                                          // Left Rear Surround Height
	name("060e2b34 0401010d 03020130 01090000"): {channel: "TBR"},                                          // Right Rear Surround Height
	name("060e2b34 0401010d 03020130 010a0000"): {channel: "TSL"},                                          // Left Top Surround
	name("060e2b34 0401010d 03020130 010b0000"): {channel: "TSR"},                                          // Right Top Surround
	name("060e2b34 0401010d 03020130 010c0000"): {channel: "TC"},                                           // Top Surround
	name("060e2b34 0401010d 03020130 010d0000"): {channel: "LFE"},                                          // Left Front Subwoofer
	name("060e2b34 0401010d 03020130 010e0000"): {channel: "LFE2"},                                         // Right Front Subwoofer
	name("060e2b34 0401010d 03020130 010f0000"): {channel: "TBC"},                                          // Center Rear Height
	name("060e2b34 0401010d 03020130 01100000"): {channel: "BC"},                                           // Center Rear
	name("060e2b34 0401010d 03020130 01110000"): {channel: "BFL"},                                          // Left Below
	name("060e2b34 0401010d 03020130 01120000"): {channel: "BFR"},                                          // Right Below
	name("060e2b34 0401010d 03020130 01130000"): {channel: "BFC"},                                          // Center Below
}
