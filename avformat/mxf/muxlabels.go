// Labels for the MXF muxers
// Copyright (c) 2008 GUCAS, Zhentan Feng <spyfeng at gmail dot com>
// Copyright (c) 2008 Baptiste Coudurier <baptiste dot coudurier at gmail dot com>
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

// Ported to Go from libavformat/mxfenc.c in FFmpeg 9.1.

package mxf

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// with returns a copy of a label with one different byte.
//
// Parameters:
//   - position: the position of the byte.
//   - value: its value.
func (u ul) with(position int, value byte) ul {
	u[position] = value
	return u
}

// findLabel returns the first label in a table for a value. The result is not correct if there is no label.
//
// Parameters:
//   - table: the entries.
//   - value: the value.
func findLabel[T comparable](table []label[T], value T) (u ul, found bool) {
	for i := range table {
		if table[i].value == value {
			return table[i].ul, true
		}
	}
	return ul{}, false
}

// These are the keys of the parts of a file. The byte 14 of a partition key tells if the partition is closed and complete.
var (
	keyOpenHeader    = keyHeaderPartition.with(14, 1)
	keyClosedHeader  = keyHeaderPartition.with(14, 4)
	keyBody          = keyClosedHeader.with(13, byte(partitionBody))
	keyFooter        = keyClosedHeader.with(13, byte(partitionFooter))
	keyFill          = name("060e2b34 01010102 03010210 01000000")
	keySystemPack    = name("060e2b34 02050101 0d010301 04010100")
	keySystemPackage = name("060e2b34 02430101 0d010301 04010201")
)

// These are the keys of the metadata sets that only the muxer uses.
var (
	keyMaterialPackage    = structural(0x36)
	keySourcePackage      = structural(0x37)
	keyTrack              = structural(0x3B)
	keySequence           = structural(0x0F)
	keyTimecode           = structural(0x14)
	keySourceClip         = structural(0x11)
	keyContainerData      = structural(0x23)
	keyTaggedValue        = structural(0x3F)
	keyTape               = structural(0x2E)
	keyDescriptorGroup    = structural(0x44)
	keyRGBDescriptor      = structural(0x29)
	keyPictureDescriptor  = structural(0x28) // A picture with luma and chroma.
	keyMPEGDescriptor     = structural(0x51)
	keyDataDescriptor     = structural(0x5C)
	keySoundDescriptor    = structural(0x42)
	keyWaveDescriptor     = structural(0x48)
	keyAES3Descriptor     = structural(0x47)
	keyH264Descriptor     = structural(0x6E)
	keyJPEG2000Descriptor = structural(0x5A)
)

// These are the values of properties.
var (
	patternOP1a      = name("060e2b34 04010101 0d010201 01010900") // One clip with all streams.
	patternAtom      = name("060e2b34 04010102 0d010201 10030000") // One stream.
	severalEssences  = name("060e2b34 04010103 0d010301 027f0100") // The file has more than one type of essence container.
	timecodeData     = name("060e2b34 04010101 01030201 01000000")
	programID        = name("adab4424 2f254dc7 92ff29bd 000c0002")
	d10Codec         = name("060e2b34 04010101 04010202 01020100") // The last byte is the type. Refer to d10Type.
	d10Container     = name("060e2b34 04010101 0d010301 02010001") // The byte 14 is the type.
	proResCodec      = name("060e2b34 0401010d 04010202 03060000") // The byte 14 is the profile, plus 1.
	ffv1Codec        = name("060e2b34 0401010d 04010202 03090000") // The byte 14 is the version, plus 1.
	dnxhdCodec       = name("060e2b34 0401010a 04010202 71000000") // The byte 13 is the number of the compression, minus 1234.
	mpeg2Codec       = name("060e2b34 04010103 04010202 01000000") // The bytes 13 and 14 are the profile and the level.
	packageIDStart   = "\x06\x0a\x2b\x34\x01\x01\x01\x05\x01\x01\x0d\x00\x13"
	identifierPrefix = "\xad\xab\x44\x24\x2f\x25\x4d\xc7\x92\xff"
)

// essence tells how the file contains the data of a codec.
type essence struct {
	container, element, codec ul
	describe                  func(m *muxer, t *outputTrack) []byte                                 // It returns the descriptor of a track.
	examine                   func(m *muxer, t *outputTrack, p *avcodec.Packet, e *indexUnit) error // It reads the header of a packet. It can be nil.
}

// These are the types of essence.
var (
	essenceMPEG2 = &essence{
		name("060e2b34 04010102 0d010301 02046001"), name("060e2b34 01020101 0d010301 15010500"), name("060e2b34 04010103 04010202 01000000"),
		(*muxer).describePicture, (*muxer).examineMPEG2,
	}
	essenceAES3 = &essence{
		name("060e2b34 04010101 0d010301 02060300"), name("060e2b34 01020101 0d010301 16010300"), name("060e2b34 04010101 04020201 00000000"),
		(*muxer).describeAES3, nil,
	}
	essenceWave = &essence{
		name("060e2b34 04010101 0d010301 02060100"), name("060e2b34 01020101 0d010301 16010100"), name("060e2b34 04010101 04020201 00000000"),
		(*muxer).describeWave, nil,
	}
	essenceD10Video = &essence{
		name("060e2b34 04010101 0d010301 02010101"), name("060e2b34 01020101 0d010301 05010100"), name("060e2b34 04010101 04010202 01020101"),
		(*muxer).describePicture, (*muxer).examineMPEG2,
	}
	essenceD10Audio = &essence{
		name("060e2b34 04010101 0d010301 02010101"), name("060e2b34 01020101 0d010301 06011000"), name("060e2b34 04010101 04020201 00000000"),
		(*muxer).describeSound, nil,
	}
	essenceDV = &essence{
		name("060e2b34 04010101 0d010301 02027f01"), name("060e2b34 01020101 0d010301 18010100"), name("060e2b34 04010101 04010202 02000000"),
		(*muxer).describePicture, (*muxer).examineDV,
	}
	essenceDNxHD = &essence{
		name("060e2b34 0401010a 0d010301 02110100"), name("060e2b34 01020101 0d010301 15010c00"), name("060e2b34 0401010a 04010202 71010000"),
		(*muxer).describePicture, (*muxer).examineDNxHD,
	}
	essenceJPEG2000 = &essence{
		name("060e2b34 04010107 0d010301 020c0100"), name("060e2b34 01020101 0d010301 15010800"), name("060e2b34 04010107 04010202 03010100"),
		(*muxer).describePicture, (*muxer).examineJPEG2000,
	}
	essenceH264 = &essence{
		name("060e2b34 0401010a 0d010301 02106001"), name("060e2b34 01020101 0d010301 15010500"), name("060e2b34 0401010a 04010202 01000000"),
		(*muxer).describePicture, (*muxer).examineH264,
	}
	essenceData = &essence{
		name("060e2b34 0401010a 0d010301 020e0000"), name("060e2b34 01020101 0d010301 17010200"), name("060e2b34 0401010a 04010202 01015c00"),
		(*muxer).describeData, nil,
	}
	essenceProRes = &essence{
		name("060e2b34 0401010d 0d010301 021c0100"), name("060e2b34 01020101 0d010301 15011700"), name("060e2b34 0401010d 04010202 03060300"),
		(*muxer).describePicture, (*muxer).examineProRes,
	}
	essenceFFV1 = &essence{
		name("060e2b34 0401010d 0d010301 02230100"), name("060e2b34 01020101 0d010301 15011d00"), name("060e2b34 0401010d 04010202 03090000"),
		(*muxer).describePicture, (*muxer).examineFFV1,
	}
)

// essences gives the usual type of essence for each codec.
var essences = map[avcodec.ID]*essence{
	avcodec.MPEG2Video: essenceMPEG2, "pcm_s24le": essenceAES3, avcodec.PCMS16LE: essenceAES3, "dvvideo": essenceDV, "dnxhd": essenceDNxHD,
	avcodec.JPEG2000: essenceJPEG2000, avcodec.H264: essenceH264, avcodec.ProRes: essenceProRes, "ffv1": essenceFFV1,
}

// mpeg2Grades gives the bytes 13 and 14 of the codec label for a profile and a level of MPEG-2 video.
var mpeg2Grades = map[[2]int][2]byte{
	{4, 8}: {0x01, 0x11}, // Main profile, main level.
	{4, 4}: {0x03, 0x03}, // Main profile, high level.
	{4, 6}: {0x05, 0x03}, // Main profile, level high 1440.
	{0, 5}: {0x02, 0x03}, // 4:2:2 profile, main level.
	{0, 2}: {0x04, 0x03}, // 4:2:2 profile, high level.
}

// packageRates gives the number of a frame rate in the system item.
var packageRates = map[avutil.Rational]byte{
	{Num: 24, Den: 1}: 2, {Num: 24000, Den: 1001}: 3, {Num: 25, Den: 1}: 4, {Num: 30, Den: 1}: 6, {Num: 30000, Den: 1001}: 7,
	{Num: 48, Den: 1}: 8, {Num: 48000, Den: 1001}: 9, {Num: 50, Den: 1}: 10, {Num: 60, Den: 1}: 12, {Num: 60000, Den: 1001}: 13,
	{Num: 72, Den: 1}: 14, {Num: 72000, Den: 1001}: 15, {Num: 75, Den: 1}: 16, {Num: 90, Den: 1}: 18, {Num: 90000, Den: 1001}: 19,
	{Num: 96, Den: 1}: 20, {Num: 96000, Den: 1001}: 21, {Num: 100, Den: 1}: 22, {Num: 120, Den: 1}: 24, {Num: 120000, Den: 1001}: 25,
}

// dvLabels gives the labels for the types of DV video.
var dvLabels = [...]struct{ container, codec ul }{
	{name("060e2b34 04010101 0d010301 02020101"), name("060e2b34 04010101 04010202 02010100")}, // IEC DV25 525/60.
	{name("060e2b34 04010101 0d010301 02020201"), name("060e2b34 04010101 04010202 02010200")}, // IEC DV25 625/50.
	{name("060e2b34 04010101 0d010301 02024001"), name("060e2b34 04010101 04010202 02020100")}, // DV25 525/60.
	{name("060e2b34 04010101 0d010301 02024101"), name("060e2b34 04010101 04010202 02020200")}, // DV25 625/50.
	{name("060e2b34 04010101 0d010301 02025001"), name("060e2b34 04010101 04010202 02020300")}, // DV50 525/60.
	{name("060e2b34 04010101 0d010301 02025101"), name("060e2b34 04010101 04010202 02020400")}, // DV50 625/50.
	{name("060e2b34 04010101 0d010301 02026001"), name("060e2b34 04010101 04010202 02020500")}, // DV100 1080/60.
	{name("060e2b34 04010101 0d010301 02026101"), name("060e2b34 04010101 04010202 02020600")}, // DV100 1080/50.
	{name("060e2b34 04010101 0d010301 02026201"), name("060e2b34 04010101 04010202 02020700")}, // DV100 720/60.
	{name("060e2b34 04010101 0d010301 02026301"), name("060e2b34 04010101 04010202 02020800")}, // DV100 720/50.
}

// distance tells which pictures of H.264 video a label permits.
type distance int

// These are the values of [distance].
const (
	anyDistance distance = iota
	longGroups           // Pictures can use other pictures.
	intraOnly
)

// h264Labels gives the labels for the types of H.264 video. The packets of AVC-Intra video have a constant size.
var h264Labels = [...]struct {
	codec      ul
	size       int
	profile    uint8
	interlaced bool
	distance   distance
}{
	{name("060e2b34 0401010a 04010202 01311101"), 0, 66, false, anyDistance},     // Baseline.
	{name("060e2b34 0401010a 04010202 01312001"), 0, 77, false, anyDistance},     // Main.
	{name("060e2b34 0401010a 04010202 01313001"), 0, 88, false, anyDistance},     // Extended.
	{name("060e2b34 0401010a 04010202 01314001"), 0, 100, false, anyDistance},    // High.
	{name("060e2b34 0401010a 04010202 01315001"), 0, 110, false, longGroups},     // High 10.
	{name("060e2b34 0401010a 04010202 01316001"), 0, 122, false, longGroups},     // High 422.
	{name("060e2b34 0401010a 04010202 01317001"), 0, 244, false, longGroups},     // High 444.
	{name("060e2b34 0401010a 04010202 01322001"), 0, 110, false, intraOnly},      // High 10 Intra.
	{name("060e2b34 0401010a 04010202 01322101"), 232960, 110, true, intraOnly},  // High 10 Intra RP2027 Class 50 1080/59.94i.
	{name("060e2b34 0401010a 04010202 01322102"), 281088, 110, true, intraOnly},  // High 10 Intra RP2027 Class 50 1080/50i.
	{name("060e2b34 0401010a 04010202 01322103"), 232960, 110, false, intraOnly}, // High 10 Intra RP2027 Class 50 1080/29.97p.
	{name("060e2b34 0401010a 04010202 01322104"), 281088, 110, false, intraOnly}, // High 10 Intra RP2027 Class 50 1080/25p.
	{name("060e2b34 0401010a 04010202 01322108"), 116736, 110, false, intraOnly}, // High 10 Intra RP2027 Class 50 720/59.94p.
	{name("060e2b34 0401010a 04010202 01322109"), 140800, 110, false, intraOnly}, // High 10 Intra RP2027 Class 50 720/50p.
	{name("060e2b34 0401010a 04010202 01323001"), 0, 122, false, intraOnly},      // High 422 Intra.
	{name("060e2b34 0401010a 04010202 01323101"), 472576, 122, true, intraOnly},  // High 422 Intra RP2027 Class 100 1080/59.94i.
	{name("060e2b34 0401010a 04010202 01323102"), 568832, 122, true, intraOnly},  // High 422 Intra RP2027 Class 100 1080/50i.
	{name("060e2b34 0401010a 04010202 01323103"), 472576, 122, false, intraOnly}, // High 422 Intra RP2027 Class 100 1080/29.97p.
	{name("060e2b34 0401010a 04010202 01323104"), 568832, 122, false, intraOnly}, // High 422 Intra RP2027 Class 100 1080/25p.
	{name("060e2b34 0401010a 04010202 01323108"), 236544, 122, false, intraOnly}, // High 422 Intra RP2027 Class 100 720/59.94p.
	{name("060e2b34 0401010a 04010202 01323109"), 284672, 122, false, intraOnly}, // High 422 Intra RP2027 Class 100 720/50p.
	{name("060e2b34 0401010d 04010202 01324001"), 0, 244, false, intraOnly},      // High 444 Intra.
	{name("060e2b34 0401010d 04010202 01325001"), 0, 44, false, anyDistance},     // CAVLC 444.
}

// tagUse tells which files have a property.
type tagUse int

// These are the values of [tagUse].
const (
	always tagUse = iota
	onlyComments
	onlySubsets // Files with a descriptor that has more information in a different set.
	onlyRGB
	onlyH264
	onlyDisplay
	onlyFFV1
	onlyJPEG2000
	tagUses // The number of values.
)

// localTags gives the names of the properties. Each file has a list with these names. The properties in the file have only the tag.
var localTags = [...]struct {
	tag  uint16
	name ul
	use  tagUse
}{
	{0x3C0A, name("060e2b34 01010101 01011502 00000000"), always},       // Instance UID.
	{0x3B02, name("060e2b34 01010102 07020110 02040000"), always},       // Last Modified Date.
	{0x3B05, name("060e2b34 01010102 03010201 05000000"), always},       // Version.
	{0x3B07, name("060e2b34 01010102 03010201 04000000"), always},       // Object Model Version.
	{0x3B06, name("060e2b34 01010102 06010104 06040000"), always},       // Identifications reference.
	{0x3B03, name("060e2b34 01010102 06010104 02010000"), always},       // Content Storage reference.
	{0x3B09, name("060e2b34 01010105 01020203 00000000"), always},       // Operational Pattern UL.
	{0x3B0A, name("060e2b34 01010105 01020210 02010000"), always},       // Essence Containers UL batch.
	{0x3B0B, name("060e2b34 01010105 01020210 02020000"), always},       // DM Schemes UL batch.
	{0x3C09, name("060e2b34 01010102 05200701 01000000"), always},       // This Generation UID.
	{0x3C01, name("060e2b34 01010102 05200701 02010000"), always},       // Company Name.
	{0x3C02, name("060e2b34 01010102 05200701 03010000"), always},       // Product Name.
	{0x3C03, name("060e2b34 01010102 05200701 04000000"), always},       // Product Version.
	{0x3C04, name("060e2b34 01010102 05200701 05010000"), always},       // Version String.
	{0x3C05, name("060e2b34 01010102 05200701 07000000"), always},       // Product ID.
	{0x3C06, name("060e2b34 01010102 07020110 02030000"), always},       // Modification Date.
	{0x3C07, name("060e2b34 01010102 05200701 0a000000"), always},       // Toolkit Version.
	{0x3C08, name("060e2b34 01010102 05200701 06010000"), always},       // Platform.
	{0x1901, name("060e2b34 01010102 06010104 05010000"), always},       // Package strong reference batch.
	{0x1902, name("060e2b34 01010102 06010104 05020000"), always},       // Package strong reference batch.
	{0x2701, name("060e2b34 01010102 06010106 01000000"), always},       // Linked Package UID.
	{0x3F07, name("060e2b34 01010104 01030404 00000000"), always},       // BodySID.
	{0x4401, name("060e2b34 01010101 01011510 00000000"), always},       // Package UID.
	{0x4405, name("060e2b34 01010102 07020110 01030000"), always},       // Package Creation Date.
	{0x4404, name("060e2b34 01010102 07020110 02050000"), always},       // Package Modified Date.
	{0x4402, name("060e2b34 01010101 01030302 01000000"), always},       // Package Name.
	{0x4403, name("060e2b34 01010102 06010104 06050000"), always},       // Tracks Strong reference array.
	{0x4701, name("060e2b34 01010102 06010104 02030000"), always},       // Descriptor.
	{0x4801, name("060e2b34 01010102 01070101 00000000"), always},       // Track ID.
	{0x4804, name("060e2b34 01010102 01040103 00000000"), always},       // Track Number.
	{0x4B01, name("060e2b34 01010102 05300405 00000000"), always},       // Edit Rate.
	{0x4B02, name("060e2b34 01010102 07020103 01030000"), always},       // Origin.
	{0x4803, name("060e2b34 01010102 06010104 02040000"), always},       // Sequence reference.
	{0x0201, name("060e2b34 01010102 04070100 00000000"), always},       // Data Definition UL.
	{0x0202, name("060e2b34 01010102 07020201 01030000"), always},       // Duration.
	{0x1001, name("060e2b34 01010102 06010104 06090000"), always},       // Structural Components reference array.
	{0x1201, name("060e2b34 01010102 07020103 01040000"), always},       // Start position.
	{0x1101, name("060e2b34 01010102 06010103 01000000"), always},       // SourcePackageID.
	{0x1102, name("060e2b34 01010102 06010103 02000000"), always},       // SourceTrackID.
	{0x1501, name("060e2b34 01010102 07020103 01050000"), always},       // Start Time Code.
	{0x1502, name("060e2b34 01010102 04040101 02060000"), always},       // Rounded Time Code Base.
	{0x1503, name("060e2b34 01010101 04040101 05000000"), always},       // Drop Frame.
	{0x3F01, name("060e2b34 01010104 06010104 060b0000"), always},       // Sub Descriptors reference array.
	{0x3006, name("060e2b34 01010105 06010103 05000000"), always},       // Linked Track ID.
	{0x3001, name("060e2b34 01010101 04060101 00000000"), always},       // SampleRate.
	{0x3002, name("060e2b34 01010101 04060102 00000000"), always},       // ContainerDuration.
	{0x3004, name("060e2b34 01010102 06010104 01020000"), always},       // Essence Container.
	{0x320C, name("060e2b34 01010101 04010301 04000000"), always},       // Frame Layout.
	{0x320D, name("060e2b34 01010102 04010302 05000000"), always},       // Video Line Map.
	{0x3203, name("060e2b34 01010101 04010502 02000000"), always},       // Stored Width.
	{0x3202, name("060e2b34 01010101 04010502 01000000"), always},       // Stored Height.
	{0x3216, name("060e2b34 01010105 04010302 08000000"), always},       // Stored F2 Offset.
	{0x3205, name("060e2b34 01010101 04010501 08000000"), always},       // Sampled Width.
	{0x3204, name("060e2b34 01010101 04010501 07000000"), always},       // Sampled Height.
	{0x3206, name("060e2b34 01010101 04010501 09000000"), always},       // Sampled X Offset.
	{0x3207, name("060e2b34 01010101 04010501 0a000000"), always},       // Sampled Y Offset.
	{0x3209, name("060e2b34 01010101 04010501 0c000000"), always},       // Display Width.
	{0x3208, name("060e2b34 01010101 04010501 0b000000"), always},       // Display Height.
	{0x320A, name("060e2b34 01010101 04010501 0d000000"), always},       // Display X offset.
	{0x320B, name("060e2b34 01010101 04010501 0e000000"), always},       // Presentation Y offset.
	{0x3217, name("060e2b34 01010105 04010302 07000000"), always},       // Display F2 offset.
	{0x320E, name("060e2b34 01010101 04010101 01000000"), always},       // Aspect Ratio.
	{0x3210, name("060e2b34 01010102 04010201 01010200"), always},       // Transfer characteristic.
	{0x321A, name("060e2b34 01010102 04010201 01030100"), always},       // Coding Equations (color space).
	{0x3219, name("060e2b34 01010109 04010201 01060100"), always},       // Color Primaries.
	{0x3213, name("060e2b34 01010102 04180102 00000000"), always},       // Image Start Offset.
	{0x3214, name("060e2b34 01010102 04180103 00000000"), always},       // Image End Offset.
	{0x3201, name("060e2b34 01010102 04010601 00000000"), always},       // Picture Essence Coding.
	{0x3212, name("060e2b34 01010102 04010301 06000000"), always},       // Field Dominance (Opt).
	{0x3215, name("060e2b34 01010105 04050113 00000000"), always},       // Signal Standard.
	{0x3301, name("060e2b34 01010102 04010503 0a000000"), always},       // Component Depth.
	{0x3302, name("060e2b34 01010101 04010501 05000000"), always},       // Horizontal Subsampling.
	{0x3308, name("060e2b34 01010102 04010501 10000000"), always},       // Vertical Subsampling.
	{0x3303, name("060e2b34 01010101 04010501 06000000"), always},       // Color Siting.
	{0x3307, name("060e2b34 01010102 04180104 00000000"), always},       // Padding Bits.
	{0x3304, name("060e2b34 01010101 04010503 03000000"), always},       // Black Ref level.
	{0x3305, name("060e2b34 01010101 04010503 04000000"), always},       // White Ref level.
	{0x3306, name("060e2b34 01010102 04010503 05000000"), always},       // Color Range.
	{0x3401, name("060e2b34 01010105 04010503 06000000"), onlyRGB},      // Pixel Layout.
	{0x3406, name("060e2b34 01010105 04010503 0b000000"), onlyRGB},      // Component Max Ref.
	{0x3407, name("060e2b34 01010105 04010503 0c000000"), onlyRGB},      // Component Min Ref.
	{0x3D02, name("060e2b34 01010104 04020301 04000000"), always},       // Locked/Unlocked.
	{0x3D03, name("060e2b34 01010105 04020301 01010000"), always},       // Audio sampling rate.
	{0x3D04, name("060e2b34 01010101 04020101 03000000"), always},       // Audio Ref Level.
	{0x3D07, name("060e2b34 01010105 04020101 04000000"), always},       // ChannelCount.
	{0x3D01, name("060e2b34 01010104 04020303 04000000"), always},       // Quantization bits.
	{0x3D06, name("060e2b34 01010102 04020402 00000000"), always},       // Sound Essence Compression.
	{0x3F0B, name("060e2b34 01010105 05300406 00000000"), always},       // Index Edit Rate.
	{0x3F0C, name("060e2b34 01010105 07020103 010a0000"), always},       // Index Start Position.
	{0x3F0D, name("060e2b34 01010105 07020201 01020000"), always},       // Index Duration.
	{0x3F05, name("060e2b34 01010104 04060201 00000000"), always},       // Edit Unit Byte Count.
	{0x3F06, name("060e2b34 01010104 01030405 00000000"), always},       // IndexSID.
	{0x3F08, name("060e2b34 01010104 04040401 01000000"), always},       // Slice Count.
	{0x3F09, name("060e2b34 01010105 04040401 06000000"), always},       // Delta Entry Array.
	{0x3F0A, name("060e2b34 01010105 04040402 05000000"), always},       // Index Entry Array.
	{0x8000, name("060e2b34 01010105 04010602 010b0000"), always},       // BitRate.
	{0x8003, name("060e2b34 01010105 04010602 01050000"), always},       // LowDelay.
	{0x8004, name("060e2b34 01010105 04010602 01060000"), always},       // ClosedGOP.
	{0x8006, name("060e2b34 01010105 04010602 01080000"), always},       // MaxGOP.
	{0x8007, name("060e2b34 01010105 04010602 010a0000"), always},       // ProfileAndLevel.
	{0x8008, name("060e2b34 01010105 04010602 01090000"), always},       // BPictureCount.
	{0x3D09, name("060e2b34 01010105 04020303 05000000"), always},       // Average Bytes Per Second.
	{0x3D0A, name("060e2b34 01010105 04020302 01000000"), always},       // Block Align.
	{0x4406, name("060e2b34 01010102 03020102 0c000000"), onlyComments}, // User Comments.
	{0x5001, name("060e2b34 01010102 03020102 09010000"), onlyComments}, // Name.
	{0x5003, name("060e2b34 01010102 03020102 0a010000"), onlyComments}, // Value.
	{0x8100, name("060e2b34 01010109 06010104 06100000"), onlySubsets},  // SubDescriptors.
	{0x8200, name("060e2b34 0101010e 04010606 010e0000"), onlyH264},     // AVC Decoding Delay.
	{0x8201, name("060e2b34 0101010e 04010606 010a0000"), onlyH264},     // AVC Profile.
	{0x8202, name("060e2b34 0101010e 04010606 010d0000"), onlyH264},     // AVC Level.
	{0x8301, propertyPrimaries, onlyDisplay},
	{0x8302, propertyWhitePoint, onlyDisplay},
	{0x8303, propertyMostLuminance, onlyDisplay},
	{0x8304, propertyLeastLuminance, onlyDisplay},
	{0xDFD9, name("060e2b34 0101010e 0401060c 06000000"), onlyFFV1},     // FFV1 Micro-version.
	{0xDFDA, name("060e2b34 0101010e 0401060c 05000000"), onlyFFV1},     // FFV1 Version.
	{0xDFDB, name("060e2b34 0101010e 0401060c 01000000"), onlyFFV1},     // FFV1 Initialization Metadata.
	{0x8401, name("060e2b34 0101010a 04010603 01000000"), onlyJPEG2000}, // Rsiz.
	{0x8402, name("060e2b34 0101010a 04010603 02000000"), onlyJPEG2000}, // Xsiz.
	{0x8403, name("060e2b34 0101010a 04010603 03000000"), onlyJPEG2000}, // Ysiz.
	{0x8404, name("060e2b34 0101010a 04010603 04000000"), onlyJPEG2000}, // X0siz.
	{0x8405, name("060e2b34 0101010a 04010603 05000000"), onlyJPEG2000}, // Y0siz.
	{0x8406, name("060e2b34 0101010a 04010603 06000000"), onlyJPEG2000}, // XTsiz.
	{0x8407, name("060e2b34 0101010a 04010603 07000000"), onlyJPEG2000}, // YTsiz.
	{0x8408, name("060e2b34 0101010a 04010603 08000000"), onlyJPEG2000}, // XT0siz.
	{0x8409, name("060e2b34 0101010a 04010603 09000000"), onlyJPEG2000}, // YT0siz.
	{0x840A, name("060e2b34 0101010a 04010603 0a000000"), onlyJPEG2000}, // Csiz.
	{0x840B, name("060e2b34 0101010a 04010603 0b000000"), onlyJPEG2000}, // Ssizi, XRSizi, YRSizi.
	{0x840C, name("060e2b34 0101010a 04010603 0e000000"), onlyJPEG2000}, // The nature and order of the image components in the compressed domain as carried in the J2C codestream..
}
