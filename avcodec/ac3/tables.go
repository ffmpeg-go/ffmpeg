// Tables for AC-3 and E-AC-3
// Copyright (c) 2000, 2001, 2002 Fabrice Bellard
// Copyright (c) 2007 Bartlomiej Wolowiec <bartek.wolowiec@gmail.com>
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

// Ported to Go from libavcodec/ac3tab.c, libavcodec/ac3.c, libavcodec/ac3dec_data.c and libavcodec/eac3_data.c in FFmpeg 9.1.

package ac3

// frameSizes contains the number of 16-bit words in a frame of AC-3. The indexes are the code of the size and the code of
// the sample rate.
var frameSizes = [38][3]uint16{
	{64, 69, 96}, {64, 70, 96}, {80, 87, 120}, {80, 88, 120}, {96, 104, 144}, {96, 105, 144}, {112, 121, 168},
	{112, 122, 168}, {128, 139, 192}, {128, 140, 192}, {160, 174, 240}, {160, 175, 240}, {192, 208, 288},
	{192, 209, 288}, {224, 243, 336}, {224, 244, 336}, {256, 278, 384}, {256, 279, 384}, {320, 348, 480},
	{320, 349, 480}, {384, 417, 576}, {384, 418, 576}, {448, 487, 672}, {448, 488, 672}, {512, 557, 768},
	{512, 558, 768}, {640, 696, 960}, {640, 697, 960}, {768, 835, 1152}, {768, 836, 1152}, {896, 975, 1344},
	{896, 976, 1344}, {1024, 1114, 1536}, {1024, 1115, 1536}, {1152, 1253, 1728}, {1152, 1254, 1728},
	{1280, 1393, 1920}, {1280, 1394, 1920},
}

// fullChannels gives the number of channels with the full bandwidth for each [Mode].
var fullChannels = [8]uint8{
	2, 1, 2, 3, 3, 4, 4, 5,
}

// bitRates contains the bit rates of AC-3, in thousands of bits for each second.
var bitRates = [19]uint16{
	32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384, 448, 512, 576, 640,
}

// rematrixBands contains the limits of the bands for the sum and the difference of two channels.
var rematrixBands = [5]uint8{
	13, 25, 37, 61, 253,
}

// usualCouplingBands is the structure of the coupling bands if an E-AC-3 stream does not give one. Refer to
// [decoder.readBands].
var usualCouplingBands = [maxCouplingBands]uint8{
	0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 1, 1, 0, 1, 1, 1, 1, 1,
}

// usualExtensionBands is the structure of the bands for the spectral extension if the stream does not give one.
var usualExtensionBands = [maxExtensionBands]uint8{
	0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 1, 0, 1, 0, 1, 0, 1,
}

// pointers converts the distance between the signal and the mask to a bit allocation pointer.
var pointers = [64]uint8{
	0, 1, 1, 1, 1, 1, 2, 2, 3, 3, 3, 4, 4, 5, 5, 6, 6, 6, 6, 7, 7, 7, 7, 8, 8, 8, 8, 9, 9, 9, 9, 10, 10, 10, 10,
	11, 11, 11, 11, 12, 12, 12, 12, 13, 13, 13, 13, 14, 14, 14, 14, 14, 14, 14, 14, 15, 15, 15, 15, 15, 15, 15, 15,
	15,
}

// hybridPointers has the same function as pointers for a channel with the adaptive hybrid transform.
var hybridPointers = [64]uint8{
	0, 1, 2, 3, 4, 5, 6, 7, 8, 8, 8, 8, 9, 9, 9, 10, 10, 10, 10, 11, 11, 11, 11, 12, 12, 12, 12, 13, 13, 13, 13,
	14, 14, 14, 14, 15, 15, 15, 15, 16, 16, 16, 16, 17, 17, 17, 17, 18, 18, 18, 18, 18, 18, 18, 18, 19, 19, 19, 19,
	19, 19, 19, 19, 19,
}

// These are the parameters of the mask for each code in the stream.
var (
	slowDecays     = [4]uint8{0x0f, 0x11, 0x13, 0x15}
	fastDecays     = [4]uint8{0x3f, 0x53, 0x67, 0x7b}
	slowGains      = [4]uint16{0x540, 0x4d8, 0x478, 0x410}
	decibelsPerBit = [4]uint16{0x000, 0x700, 0x900, 0xb00}
	floors         = [8]int16{0x2f0, 0x2b0, 0x270, 0x230, 0x1f0, 0x170, 0x0f0, -0x800}
	fastGains      = [8]uint16{0x080, 0x100, 0x180, 0x200, 0x280, 0x300, 0x380, 0x400}
)

// bandStarts contains the first frequency of each critical band.
var bandStarts = [criticalBands + 1]uint8{
	0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 31,
	34, 37, 40, 43, 46, 49, 55, 61, 67, 73, 79, 85, 97, 109, 121, 133, 157, 181, 205, 229, 253,
}

// bandOf gives the critical band of each frequency.
var bandOf = [253]uint8{
	0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 28,
	28, 29, 29, 29, 30, 30, 30, 31, 31, 31, 32, 32, 32, 33, 33, 33, 34, 34, 34, 35, 35, 35, 35, 35, 35, 36, 36, 36,
	36, 36, 36, 37, 37, 37, 37, 37, 37, 38, 38, 38, 38, 38, 38, 39, 39, 39, 39, 39, 39, 40, 40, 40, 40, 40, 40, 41,
	41, 41, 41, 41, 41, 41, 41, 41, 41, 41, 41, 42, 42, 42, 42, 42, 42, 42, 42, 42, 42, 42, 42, 43, 43, 43, 43, 43,
	43, 43, 43, 43, 43, 43, 43, 44, 44, 44, 44, 44, 44, 44, 44, 44, 44, 44, 44, 45, 45, 45, 45, 45, 45, 45, 45, 45,
	45, 45, 45, 45, 45, 45, 45, 45, 45, 45, 45, 45, 45, 45, 45, 46, 46, 46, 46, 46, 46, 46, 46, 46, 46, 46, 46, 46,
	46, 46, 46, 46, 46, 46, 46, 46, 46, 46, 46, 47, 47, 47, 47, 47, 47, 47, 47, 47, 47, 47, 47, 47, 47, 47, 47, 47,
	47, 47, 47, 47, 47, 47, 47, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48, 48,
	48, 48, 48, 49, 49, 49, 49, 49, 49, 49, 49, 49, 49, 49, 49, 49, 49, 49, 49, 49, 49, 49, 49, 49, 49, 49, 49,
}

// logAdd contains the increase of the level when two signals are added. The index is the half of their difference.
var logAdd = [260]uint8{
	0x40, 0x3f, 0x3e, 0x3d, 0x3c, 0x3b, 0x3a, 0x39, 0x38, 0x37, 0x36, 0x35, 0x34, 0x34, 0x33, 0x32, 0x31, 0x30,
	0x2f, 0x2f, 0x2e, 0x2d, 0x2c, 0x2c, 0x2b, 0x2a, 0x29, 0x29, 0x28, 0x27, 0x26, 0x26, 0x25, 0x24, 0x24, 0x23,
	0x23, 0x22, 0x21, 0x21, 0x20, 0x20, 0x1f, 0x1e, 0x1e, 0x1d, 0x1d, 0x1c, 0x1c, 0x1b, 0x1b, 0x1a, 0x1a, 0x19,
	0x19, 0x18, 0x18, 0x17, 0x17, 0x16, 0x16, 0x15, 0x15, 0x15, 0x14, 0x14, 0x13, 0x13, 0x13, 0x12, 0x12, 0x12,
	0x11, 0x11, 0x11, 0x10, 0x10, 0x10, 0x0f, 0x0f, 0x0f, 0x0e, 0x0e, 0x0e, 0x0d, 0x0d, 0x0d, 0x0d, 0x0c, 0x0c,
	0x0c, 0x0c, 0x0b, 0x0b, 0x0b, 0x0b, 0x0a, 0x0a, 0x0a, 0x0a, 0x0a, 0x09, 0x09, 0x09, 0x09, 0x09, 0x08, 0x08,
	0x08, 0x08, 0x08, 0x08, 0x07, 0x07, 0x07, 0x07, 0x07, 0x07, 0x06, 0x06, 0x06, 0x06, 0x06, 0x06, 0x06, 0x06,
	0x05, 0x05, 0x05, 0x05, 0x05, 0x05, 0x05, 0x05, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04,
	0x04, 0x03, 0x03, 0x03, 0x03, 0x03, 0x03, 0x03, 0x03, 0x03, 0x03, 0x03, 0x03, 0x03, 0x03, 0x02, 0x02, 0x02,
	0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x02, 0x01, 0x01,
	0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01,
	0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
}

// hearingThresholds contains the lowest level that a person can hear in each band. The second index is the code of the
// sample rate.
var hearingThresholds = [criticalBands][3]uint16{
	{0x04d0, 0x04f0, 0x0580}, {0x04d0, 0x04f0, 0x0580}, {0x0440, 0x0460, 0x04b0}, {0x0400, 0x0410, 0x0450},
	{0x03e0, 0x03e0, 0x0420}, {0x03c0, 0x03d0, 0x03f0}, {0x03b0, 0x03c0, 0x03e0}, {0x03b0, 0x03b0, 0x03d0},
	{0x03a0, 0x03b0, 0x03c0}, {0x03a0, 0x03a0, 0x03b0}, {0x03a0, 0x03a0, 0x03b0}, {0x03a0, 0x03a0, 0x03b0},
	{0x03a0, 0x03a0, 0x03a0}, {0x0390, 0x03a0, 0x03a0}, {0x0390, 0x0390, 0x03a0}, {0x0390, 0x0390, 0x03a0},
	{0x0380, 0x0390, 0x03a0}, {0x0380, 0x0380, 0x03a0}, {0x0370, 0x0380, 0x03a0}, {0x0370, 0x0380, 0x03a0},
	{0x0360, 0x0370, 0x0390}, {0x0360, 0x0370, 0x0390}, {0x0350, 0x0360, 0x0390}, {0x0350, 0x0360, 0x0390},
	{0x0340, 0x0350, 0x0380}, {0x0340, 0x0350, 0x0380}, {0x0330, 0x0340, 0x0380}, {0x0320, 0x0340, 0x0370},
	{0x0310, 0x0320, 0x0360}, {0x0300, 0x0310, 0x0350}, {0x02f0, 0x0300, 0x0340}, {0x02f0, 0x02f0, 0x0330},
	{0x02f0, 0x02f0, 0x0320}, {0x02f0, 0x02f0, 0x0310}, {0x0300, 0x02f0, 0x0300}, {0x0310, 0x0300, 0x02f0},
	{0x0340, 0x0320, 0x02f0}, {0x0390, 0x0350, 0x02f0}, {0x03e0, 0x0390, 0x0300}, {0x0420, 0x03e0, 0x0310},
	{0x0460, 0x0420, 0x0330}, {0x0490, 0x0450, 0x0350}, {0x04a0, 0x04a0, 0x03c0}, {0x0460, 0x0490, 0x0410},
	{0x0440, 0x0460, 0x0470}, {0x0440, 0x0440, 0x04a0}, {0x0520, 0x0480, 0x0460}, {0x0800, 0x0630, 0x0440},
	{0x0840, 0x0840, 0x0450}, {0x0840, 0x0840, 0x04e0},
}

// lowFrequencyLevels contains the levels of the low-frequency channel for a mix to stereo, from +10 dB to -21 dB.
var lowFrequencyLevels = [32]float32{
	3.162275, 2.818382, 2.511886, 2.238719, 1.995261, 1.778278, 1.584893, 1.412536, 1.258924, 1.122018, 1.000000,
	0.891251, 0.794328, 0.707946, 0.630957, 0.562341, 0.501187, 0.446683, 0.398107, 0.354813, 0.316227, 0.281838,
	0.251188, 0.223872, 0.199526, 0.177828, 0.158489, 0.141253, 0.125892, 0.112201, 0.100000, 0.089125,
}

// mantissaBits contains the number of levels for the pointers from 0 to 5, and the number of bits for the others.
var mantissaBits = [16]uint8{
	0, 3, 5, 7, 11, 15, 5, 6, 7, 8, 9, 10, 11, 12, 14, 16,
}

// stereoLevels contains the usual level of each channel in the left and the right output channel. The values are indexes
// into gainLevels.
var stereoLevels = [8][5][2]uint8{
	{{2, 7}, {7, 2}},
	{{4, 4}},
	{{2, 7}, {7, 2}},
	{{2, 7}, {5, 5}, {7, 2}},
	{{2, 7}, {7, 2}, {6, 6}},
	{{2, 7}, {5, 5}, {7, 2}, {8, 8}},
	{{2, 7}, {7, 2}, {6, 7}, {7, 6}},
	{{2, 7}, {5, 5}, {7, 2}, {6, 7}, {7, 6}},
}

// hybridBits contains the number of bits for each pointer of the adaptive hybrid transform.
var hybridBits = [20]uint8{
	0, 2, 3, 4, 5, 7, 8, 9, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 14, 16,
}

// remapSmall corrects a mantissa that has no gain. The index is the pointer less 8.
var remapSmall = [12]int16{
	4681, 2185, 1057, 520, 258, 129, 64, 32, 16, 8, 2, 0,
}

// remapLargeFactors and remapLargeOffsets correct a large mantissa. The indexes are the pointer less 8 and the gain.
var remapLargeFactors = [9][2]int16{
	{-10923, -4681}, {-14043, -6554}, {-15292, -7399}, {-15855, -7802}, {-16124, -7998}, {-16255, -8096},
	{-16320, -8144}, {-16352, -8168}, {-16368, -8180},
}

// remapLargeOffsets contains the offsets for negative mantissas. Refer to remapLargeFactors.
var remapLargeOffsets = [9][2]int16{
	{-5461, -1170}, {-11703, -4915}, {-14199, -6606}, {-15327, -7412}, {-15864, -7805}, {-16126, -7999},
	{-16255, -8096}, {-16320, -8144}, {-16352, -8168},
}

// extensionAttenuations contains the factors of the filter at the limits of the bands in the spectral extension.
var extensionAttenuations = [32][3]float32{
	{0.954841603910416503, 0.911722488558216804, 0.870550563296124125},
	{0.911722488558216804, 0.831237896142787758, 0.757858283255198995},
	{0.870550563296124125, 0.757858283255198995, 0.659753955386447100},
	{0.831237896142787758, 0.690956439983888004, 0.574349177498517438},
	{0.793700525984099792, 0.629960524947436595, 0.500000000000000000},
	{0.757858283255198995, 0.574349177498517438, 0.435275281648062062},
	{0.723634618720189082, 0.523647061410313364, 0.378929141627599553},
	{0.690956439983888004, 0.477420801955208307, 0.329876977693223550},
	{0.659753955386447100, 0.435275281648062062, 0.287174588749258719},
	{0.629960524947436595, 0.396850262992049896, 0.250000000000000000},
	{0.601512518041058319, 0.361817309360094541, 0.217637640824031003},
	{0.574349177498517438, 0.329876977693223550, 0.189464570813799776},
	{0.548412489847312945, 0.300756259020529160, 0.164938488846611775},
	{0.523647061410313364, 0.274206244923656473, 0.143587294374629387},
	{0.500000000000000000, 0.250000000000000000, 0.125000000000000000},
	{0.477420801955208307, 0.227930622139554201, 0.108818820412015502},
	{0.455861244279108402, 0.207809474035696939, 0.094732285406899888},
	{0.435275281648062062, 0.189464570813799776, 0.082469244423305887},
	{0.415618948071393879, 0.172739109995972029, 0.071793647187314694},
	{0.396850262992049896, 0.157490131236859149, 0.062500000000000000},
	{0.378929141627599553, 0.143587294374629387, 0.054409410206007751},
	{0.361817309360094541, 0.130911765352578369, 0.047366142703449930},
	{0.345478219991944002, 0.119355200488802049, 0.041234622211652958},
	{0.329876977693223550, 0.108818820412015502, 0.035896823593657347},
	{0.314980262473718298, 0.099212565748012460, 0.031250000000000000},
	{0.300756259020529160, 0.090454327340023621, 0.027204705103003875},
	{0.287174588749258719, 0.082469244423305887, 0.023683071351724965},
	{0.274206244923656473, 0.075189064755132290, 0.020617311105826479},
	{0.261823530705156682, 0.068551561230914118, 0.017948411796828673},
	{0.250000000000000000, 0.062500000000000000, 0.015625000000000000},
	{0.238710400977604098, 0.056982655534888536, 0.013602352551501938},
	{0.227930622139554201, 0.051952368508924235, 0.011841535675862483},
}

// frameStrategies contains the strategies for the exponents of all blocks in a frame.
var frameStrategies = [32][maxBlocks]uint8{
	{1, 0, 0, 0, 0, 0}, {1, 0, 0, 0, 0, 3}, {1, 0, 0, 0, 2, 0}, {1, 0, 0, 0, 3, 3}, {2, 0, 0, 2, 0, 0},
	{2, 0, 0, 2, 0, 3}, {2, 0, 0, 3, 2, 0}, {2, 0, 0, 3, 3, 3}, {2, 0, 1, 0, 0, 0}, {2, 0, 2, 0, 0, 3},
	{2, 0, 2, 0, 2, 0}, {2, 0, 2, 0, 3, 3}, {2, 0, 3, 2, 0, 0}, {2, 0, 3, 2, 0, 3}, {2, 0, 3, 3, 2, 0},
	{2, 0, 3, 3, 3, 3}, {3, 1, 0, 0, 0, 0}, {3, 1, 0, 0, 0, 3}, {3, 2, 0, 0, 2, 0}, {3, 2, 0, 0, 3, 3},
	{3, 2, 0, 2, 0, 0}, {3, 2, 0, 2, 0, 3}, {3, 2, 0, 3, 2, 0}, {3, 2, 0, 3, 3, 3}, {3, 3, 1, 0, 0, 0},
	{3, 3, 2, 0, 0, 3}, {3, 3, 2, 0, 2, 0}, {3, 3, 2, 0, 3, 3}, {3, 3, 3, 2, 0, 0}, {3, 3, 3, 2, 0, 3},
	{3, 3, 3, 3, 2, 0}, {3, 3, 3, 3, 3, 3},
}
