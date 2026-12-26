// TwinVQ decoder
// Copyright (c) 2009 Vitor Sessak
//
// Voxware MetaSound data
// Copyright (c) 2013 Konstantin Shishkov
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

// Ported to Go from libavcodec/twinvqdec.c, libavcodec/twinvq_data.h, libavcodec/metasound_data.h and
// libavcodec/metasound_twinvq_data.h in FFmpeg 9.1.

package twinvq

// These are the numbers of coefficients in the bands of a block. The number in the name is the size of the block.
var (
	widths64A = []uint16{
		3, 3, 3, 3, 4, 5, 6, 8, 12, 17,
	}
	widths64B = []uint16{
		2, 3, 2, 3, 3, 4, 6, 8, 12, 21,
	}
	widths64C = []uint16{
		2, 1, 2, 2, 3, 4, 5, 7, 13, 25,
	}
	widths64D = []uint16{
		2, 1, 2, 3, 4, 6, 13, 33,
	}
	widths128A = []uint16{
		3, 4, 4, 4, 5, 7, 10, 16, 26, 49,
	}
	widths128B = []uint16{
		3, 2, 3, 4, 4, 6, 9, 14, 26, 57,
	}
	widths128C = []uint16{
		1, 2, 1, 2, 3, 4, 6, 10, 23, 76,
	}
	widths128D = []uint16{
		2, 2, 2, 3, 3, 5, 7, 12, 25, 67,
	}
	widths256A = []uint16{
		6, 5, 6, 6, 6, 6, 7, 7, 8, 8, 9, 10, 11, 13, 15, 18, 20, 25, 31, 39,
	}
	widths256B = []uint16{
		4, 5, 4, 5, 5, 5, 6, 5, 7, 7, 8, 9, 10, 12, 15, 17, 22, 28, 35, 47,
	}
	widths256C = []uint16{
		3, 2, 3, 2, 3, 3, 4, 3, 4, 5, 5, 7, 8, 9, 13, 16, 22, 30, 44, 70,
	}
	widths256D = []uint16{
		3, 4, 3, 4, 3, 4, 4, 5, 5, 6, 6, 8, 9, 11, 13, 17, 23, 29, 41, 58,
	}
	widths256E = []uint16{
		3, 3, 4, 3, 4, 4, 5, 6, 7, 9, 11, 15, 21, 30, 48, 83,
	}
	widths512A = []uint16{
		7, 8, 7, 8, 8, 8, 8, 8, 8, 9, 9, 10, 10, 11, 11, 12, 12, 14, 15, 16, 18, 19, 21, 24, 27, 30, 35, 40, 46, 53,
	}
	widths512B = []uint16{
		6, 6, 6, 6, 6, 6, 7, 6, 7, 7, 8, 8, 8, 9, 10, 10, 11, 13, 13, 15, 17, 18, 21, 25, 27, 33, 38, 45, 54, 66,
	}
	widths512C = []uint16{
		7, 6, 7, 7, 7, 8, 9, 9, 10, 11, 14, 15, 18, 22, 27, 34, 44, 59, 81, 117,
	}
	widths512D = []uint16{
		5, 5, 5, 6, 5, 7, 6, 7, 9, 9, 11, 13, 15, 20, 24, 33, 43, 61, 88, 140,
	}
	widths512E = []uint16{
		3, 3, 3, 4, 3, 3, 4, 3, 4, 4, 4, 5, 4, 5, 6, 6, 7, 7, 8, 9, 10, 12, 14, 16, 20, 22, 28, 34, 42, 53, 71, 95,
	}
	widths512F = []uint16{
		3, 2, 3, 3, 3, 4, 3, 5, 4, 6, 7, 8, 10, 14, 18, 25, 36, 55, 95, 208,
	}
	widths512G = []uint16{
		4, 5, 4, 5, 4, 5, 5, 5, 5, 6, 6, 6, 6, 8, 7, 9, 9, 11, 11, 14, 15, 17, 20, 24, 28, 34, 41, 51, 64, 83,
	}
	widths512H = []uint16{
		4, 4, 5, 4, 5, 4, 5, 6, 6, 6, 7, 8, 9, 10, 12, 14, 17, 21, 27, 33, 44, 58, 82, 121,
	}
	widths512I = []uint16{
		3, 3, 3, 3, 4, 3, 4, 4, 4, 5, 5, 6, 7, 8, 10, 12, 14, 18, 24, 30, 42, 59, 89, 152,
	}
	widths1024A = []uint16{
		9, 9, 8, 9, 10, 9, 10, 10, 10, 12, 11, 13, 13, 14, 16, 17, 19, 20, 24, 26, 30, 35, 40, 48, 56, 68, 83, 102, 128, 165,
	}
	widths1024B = []uint16{
		6, 7, 6, 6, 7, 7, 7, 7, 7, 8, 9, 8, 10, 10, 11, 12, 13, 15, 16, 18, 21, 24, 27, 33, 38, 46, 55, 68, 84, 107, 140, 191,
	}
	widths1024C = []uint16{
		5, 5, 5, 5, 5, 5, 5, 6, 6, 7, 7, 7, 8, 9, 10, 11, 12, 14, 17, 19, 22, 27, 33, 40, 51, 64, 84, 114, 164, 257,
	}
	widths1024D = []uint16{
		3, 4, 3, 4, 3, 4, 4, 4, 4, 4, 5, 5, 5, 6, 7, 7, 8, 9, 11, 12, 14, 16, 20, 24, 29, 36, 45, 60, 80, 113, 173, 302,
	}
	widths2048A = []uint16{
		5, 6, 5, 6, 5, 6, 6, 6, 6, 6, 7, 7, 7, 8, 8, 9, 9, 10, 11, 11, 13, 14, 16, 17, 19, 22, 25, 29, 33, 39, 46, 54, 64, 79,
		98, 123, 161, 220, 320, 512,
	}
)

// modes contains the modes of TwinVQ.
var modes = []mode{
	{
		channels: 0, kilohertz: 8, rate: 8, size: 512,
		order: 12, pairBits: [3]int{1, 5, 3}, pairParts: 3, pairs: 0,
		periodBits: 8, gainBits: 6, shapeBits: 28, shapeSize: 20, shapes: 504, peakWidth: 40,
		frames: [3]frameMode{
			{
				parts: 8, widths: widths64A, envelopeParts: 1, envelopeBits: 5, envelopes: 1784,
				vectorSize: 18, vectors: [2]int{2104, 3256},
			},
			{
				parts: 2, widths: widths256A, envelopeParts: 2, envelopeBits: 5, envelopes: 4408,
				vectorSize: 16, vectors: [2]int{4728, 5752},
			},
			{
				parts: 1, widths: widths512A, envelopeParts: 3, envelopeBits: 6, envelopes: 6776,
				vectorSize: 17, vectors: [2]int{7416, 8504},
			},
		},
	},
	{
		channels: 0, kilohertz: 11, rate: 8, size: 512,
		order: 16, pairBits: [3]int{1, 6, 4}, pairParts: 3, pairs: 9592,
		periodBits: 9, gainBits: 7, shapeBits: 36, shapeSize: 30, shapes: 10904, peakWidth: 90,
		frames: [3]frameMode{
			{
				parts: 8, widths: widths64B, envelopeParts: 1, envelopeBits: 5, envelopes: 12824,
				vectorSize: 29, vectors: [2]int{13144, 15000},
			},
			{
				parts: 2, widths: widths256B, envelopeParts: 2, envelopeBits: 5, envelopes: 16856,
				vectorSize: 24, vectors: [2]int{17176, 18712},
			},
			{
				parts: 1, widths: widths512B, envelopeParts: 3, envelopeBits: 6, envelopes: 20248,
				vectorSize: 27, vectors: [2]int{20888, 22616},
			},
		},
	},
	{
		channels: 0, kilohertz: 11, rate: 10, size: 512,
		order: 16, pairBits: [3]int{1, 6, 4}, pairParts: 3, pairs: 9592,
		periodBits: 9, gainBits: 7, shapeBits: 36, shapeSize: 30, shapes: 10904, peakWidth: 90,
		frames: [3]frameMode{
			{
				parts: 8, widths: widths64B, envelopeParts: 1, envelopeBits: 5, envelopes: 12824,
				vectorSize: 21, vectors: [2]int{24344, 25688},
			},
			{
				parts: 2, widths: widths256B, envelopeParts: 2, envelopeBits: 5, envelopes: 16856,
				vectorSize: 18, vectors: [2]int{27032, 28184},
			},
			{
				parts: 1, widths: widths512B, envelopeParts: 3, envelopeBits: 6, envelopes: 20248,
				vectorSize: 20, vectors: [2]int{29336, 30616},
			},
		},
	},
	{
		channels: 0, kilohertz: 16, rate: 16, size: 1024,
		order: 16, pairBits: [3]int{1, 6, 4}, pairParts: 3, pairs: 31896,
		periodBits: 9, gainBits: 7, shapeBits: 56, shapeSize: 60, shapes: 33208, peakWidth: 180,
		frames: [3]frameMode{
			{
				parts: 8, widths: widths128A, envelopeParts: 1, envelopeBits: 5, envelopes: 37048,
				vectorSize: 16, vectors: [2]int{37368, 38392},
			},
			{
				parts: 2, widths: widths512C, envelopeParts: 2, envelopeBits: 5, envelopes: 39416,
				vectorSize: 15, vectors: [2]int{39736, 40696},
			},
			{
				parts: 1, widths: widths1024A, envelopeParts: 3, envelopeBits: 6, envelopes: 41656,
				vectorSize: 16, vectors: [2]int{42296, 43320},
			},
		},
	},
	{
		channels: 0, kilohertz: 22, rate: 20, size: 1024,
		order: 16, pairBits: [3]int{1, 6, 4}, pairParts: 3, pairs: 44344,
		periodBits: 9, gainBits: 7, shapeBits: 56, shapeSize: 36, shapes: 45656, peakWidth: 144,
		frames: [3]frameMode{
			{
				parts: 8, widths: widths128B, envelopeParts: 1, envelopeBits: 6, envelopes: 47960,
				vectorSize: 18, vectors: [2]int{48600, 49752},
			},
			{
				parts: 2, widths: widths512D, envelopeParts: 2, envelopeBits: 6, envelopes: 50904,
				vectorSize: 17, vectors: [2]int{51544, 52632},
			},
			{
				parts: 1, widths: widths1024B, envelopeParts: 4, envelopeBits: 6, envelopes: 53720,
				vectorSize: 18, vectors: [2]int{54232, 55384},
			},
		},
	},
	{
		channels: 0, kilohertz: 22, rate: 24, size: 1024,
		order: 16, pairBits: [3]int{1, 6, 4}, pairParts: 3, pairs: 44344,
		periodBits: 9, gainBits: 7, shapeBits: 56, shapeSize: 36, shapes: 45656, peakWidth: 144,
		frames: [3]frameMode{
			{
				parts: 8, widths: widths128B, envelopeParts: 1, envelopeBits: 6, envelopes: 47960,
				vectorSize: 15, vectors: [2]int{56536, 57496},
			},
			{
				parts: 2, widths: widths512D, envelopeParts: 2, envelopeBits: 6, envelopes: 50904,
				vectorSize: 14, vectors: [2]int{58456, 59352},
			},
			{
				parts: 1, widths: widths1024B, envelopeParts: 4, envelopeBits: 6, envelopes: 53720,
				vectorSize: 15, vectors: [2]int{60248, 61208},
			},
		},
	},
	{
		channels: 0, kilohertz: 22, rate: 32, size: 512,
		order: 16, pairBits: [3]int{1, 6, 4}, pairParts: 4, pairs: 62168,
		periodBits: 9, gainBits: 7, shapeBits: 56, shapeSize: 36, shapes: 63480, peakWidth: 72,
		frames: [3]frameMode{
			{
				parts: 4, widths: widths128B, envelopeParts: 1, envelopeBits: 6, envelopes: 65784,
				vectorSize: 11, vectors: [2]int{66424, 67128},
			},
			{
				parts: 2, widths: widths256C, envelopeParts: 2, envelopeBits: 6, envelopes: 67832,
				vectorSize: 11, vectors: [2]int{68472, 69176},
			},
			{
				parts: 1, widths: widths512E, envelopeParts: 4, envelopeBits: 6, envelopes: 69880,
				vectorSize: 12, vectors: [2]int{70392, 71160},
			},
		},
	},
	{
		channels: 0, kilohertz: 44, rate: 40, size: 2048,
		order: 20, pairBits: [3]int{1, 6, 4}, pairParts: 4, pairs: 71928,
		periodBits: 9, gainBits: 7, shapeBits: 84, shapeSize: 54, shapes: 73568, peakWidth: 432,
		frames: [3]frameMode{
			{
				parts: 16, widths: widths128C, envelopeParts: 1, envelopeBits: 6, envelopes: 77024,
				vectorSize: 18, vectors: [2]int{77664, 78816},
			},
			{
				parts: 4, widths: widths512F, envelopeParts: 2, envelopeBits: 6, envelopes: 79968,
				vectorSize: 17, vectors: [2]int{80608, 81696},
			},
			{
				parts: 1, widths: widths2048A, envelopeParts: 4, envelopeBits: 6, envelopes: 82784,
				vectorSize: 17, vectors: [2]int{83424, 84512},
			},
		},
	},
	{
		channels: 0, kilohertz: 44, rate: 48, size: 2048,
		order: 20, pairBits: [3]int{1, 6, 4}, pairParts: 4, pairs: 71928,
		periodBits: 9, gainBits: 7, shapeBits: 84, shapeSize: 54, shapes: 73568, peakWidth: 432,
		frames: [3]frameMode{
			{
				parts: 16, widths: widths128C, envelopeParts: 1, envelopeBits: 6, envelopes: 77024,
				vectorSize: 15, vectors: [2]int{85600, 86560},
			},
			{
				parts: 4, widths: widths512F, envelopeParts: 2, envelopeBits: 6, envelopes: 79968,
				vectorSize: 14, vectors: [2]int{87520, 88416},
			},
			{
				parts: 1, widths: widths2048A, envelopeParts: 4, envelopeBits: 6, envelopes: 82784,
				vectorSize: 14, vectors: [2]int{89312, 90208},
			},
		},
	},
}

// metaSoundModes contains the modes of MetaSound. The number of channels is 0 if the mode is for mono and stereo.
var metaSoundModes = []mode{
	{
		channels: 1, kilohertz: 8, rate: 6, size: 512,
		order: 12, pairBits: [3]int{1, 5, 3}, pairParts: 3, pairs: 0,
		periodBits: 8, gainBits: 6, shapeBits: 28, shapeSize: 20, shapes: 91104, peakWidth: 200,
		frames: [3]frameMode{
			{
				parts: 8, widths: widths64C, envelopeParts: 1, envelopeBits: 5, envelopes: 92384,
				vectorSize: 27, vectors: [2]int{92704, 94432},
			},
			{
				parts: 2, widths: widths256D, envelopeParts: 2, envelopeBits: 5, envelopes: 96160,
				vectorSize: 22, vectors: [2]int{96480, 97888},
			},
			{
				parts: 1, widths: widths512G, envelopeParts: 3, envelopeBits: 6, envelopes: 99296,
				vectorSize: 24, vectors: [2]int{99936, 101472},
			},
		},
	},
	{
		channels: 2, kilohertz: 8, rate: 6, size: 512,
		order: 12, pairBits: [3]int{1, 5, 3}, pairParts: 3, pairs: 0,
		periodBits: 8, gainBits: 6, shapeBits: 28, shapeSize: 20, shapes: 103008, peakWidth: 200,
		frames: [3]frameMode{
			{
				parts: 8, widths: widths64A, envelopeParts: 1, envelopeBits: 5, envelopes: 104288,
				vectorSize: 27, vectors: [2]int{92704, 94432},
			},
			{
				parts: 2, widths: widths256A, envelopeParts: 2, envelopeBits: 5, envelopes: 104608,
				vectorSize: 22, vectors: [2]int{96480, 97888},
			},
			{
				parts: 1, widths: widths512A, envelopeParts: 3, envelopeBits: 6, envelopes: 104928,
				vectorSize: 24, vectors: [2]int{99936, 101472},
			},
		},
	},
	{
		channels: 1, kilohertz: 8, rate: 8, size: 512,
		order: 12, pairBits: [3]int{1, 5, 3}, pairParts: 3, pairs: 0,
		periodBits: 8, gainBits: 6, shapeBits: 28, shapeSize: 20, shapes: 91104, peakWidth: 200,
		frames: [3]frameMode{
			{
				parts: 8, widths: widths64C, envelopeParts: 1, envelopeBits: 5, envelopes: 92384,
				vectorSize: 18, vectors: [2]int{105568, 106720},
			},
			{
				parts: 2, widths: widths256D, envelopeParts: 2, envelopeBits: 5, envelopes: 96160,
				vectorSize: 16, vectors: [2]int{107872, 108896},
			},
			{
				parts: 1, widths: widths512G, envelopeParts: 3, envelopeBits: 6, envelopes: 99296,
				vectorSize: 17, vectors: [2]int{109920, 111008},
			},
		},
	},
	{
		channels: 2, kilohertz: 8, rate: 8, size: 512,
		order: 12, pairBits: [3]int{1, 5, 3}, pairParts: 3, pairs: 0,
		periodBits: 8, gainBits: 6, shapeBits: 28, shapeSize: 20, shapes: 103008, peakWidth: 200,
		frames: [3]frameMode{
			{
				parts: 8, widths: widths64A, envelopeParts: 1, envelopeBits: 5, envelopes: 104288,
				vectorSize: 18, vectors: [2]int{112096, 113248},
			},
			{
				parts: 2, widths: widths256A, envelopeParts: 2, envelopeBits: 5, envelopes: 104608,
				vectorSize: 16, vectors: [2]int{114400, 115424},
			},
			{
				parts: 1, widths: widths512A, envelopeParts: 3, envelopeBits: 6, envelopes: 104928,
				vectorSize: 17, vectors: [2]int{116448, 117536},
			},
		},
	},
	{
		channels: 1, kilohertz: 11, rate: 10, size: 512,
		order: 16, pairBits: [3]int{1, 6, 4}, pairParts: 3, pairs: 9592,
		periodBits: 9, gainBits: 7, shapeBits: 28, shapeSize: 20, shapes: 118624, peakWidth: 200,
		frames: [3]frameMode{
			{
				parts: 8, widths: widths64D, envelopeParts: 1, envelopeBits: 5, envelopes: 119904,
				vectorSize: 21, vectors: [2]int{120160, 121504},
			},
			{
				parts: 2, widths: widths256E, envelopeParts: 2, envelopeBits: 5, envelopes: 122848,
				vectorSize: 18, vectors: [2]int{123104, 124256},
			},
			{
				parts: 1, widths: widths512H, envelopeParts: 3, envelopeBits: 6, envelopes: 125408,
				vectorSize: 19, vectors: [2]int{125920, 127136},
			},
		},
	},
	{
		channels: 2, kilohertz: 11, rate: 10, size: 512,
		order: 16, pairBits: [3]int{1, 6, 4}, pairParts: 3, pairs: 9592,
		periodBits: 9, gainBits: 7, shapeBits: 36, shapeSize: 30, shapes: 128352, peakWidth: 200,
		frames: [3]frameMode{
			{
				parts: 8, widths: widths64B, envelopeParts: 1, envelopeBits: 5, envelopes: 130272,
				vectorSize: 21, vectors: [2]int{130592, 131936},
			},
			{
				parts: 2, widths: widths256B, envelopeParts: 2, envelopeBits: 5, envelopes: 133280,
				vectorSize: 18, vectors: [2]int{133600, 134752},
			},
			{
				parts: 1, widths: widths512B, envelopeParts: 3, envelopeBits: 6, envelopes: 135904,
				vectorSize: 20, vectors: [2]int{136544, 137824},
			},
		},
	},
	{
		channels: 1, kilohertz: 16, rate: 16, size: 1024,
		order: 16, pairBits: [3]int{1, 6, 4}, pairParts: 3, pairs: 31896,
		periodBits: 9, gainBits: 7, shapeBits: 28, shapeSize: 30, shapes: 139104, peakWidth: 200,
		frames: [3]frameMode{
			{
				parts: 8, widths: widths128D, envelopeParts: 1, envelopeBits: 5, envelopes: 141024,
				vectorSize: 16, vectors: [2]int{141344, 142368},
			},
			{
				parts: 2, widths: widths512I, envelopeParts: 2, envelopeBits: 5, envelopes: 143392,
				vectorSize: 15, vectors: [2]int{143776, 144736},
			},
			{
				parts: 1, widths: widths1024C, envelopeParts: 3, envelopeBits: 6, envelopes: 145696,
				vectorSize: 16, vectors: [2]int{146336, 147360},
			},
		},
	},
	{
		channels: 2, kilohertz: 16, rate: 16, size: 1024,
		order: 16, pairBits: [3]int{1, 6, 4}, pairParts: 3, pairs: 31896,
		periodBits: 9, gainBits: 7, shapeBits: 56, shapeSize: 60, shapes: 148384, peakWidth: 200,
		frames: [3]frameMode{
			{
				parts: 8, widths: widths128A, envelopeParts: 1, envelopeBits: 5, envelopes: 152224,
				vectorSize: 16, vectors: [2]int{152544, 153568},
			},
			{
				parts: 2, widths: widths512C, envelopeParts: 2, envelopeBits: 5, envelopes: 154592,
				vectorSize: 15, vectors: [2]int{154912, 155872},
			},
			{
				parts: 1, widths: widths1024A, envelopeParts: 3, envelopeBits: 6, envelopes: 156832,
				vectorSize: 16, vectors: [2]int{157472, 158496},
			},
		},
	},
	{
		channels: 1, kilohertz: 22, rate: 24, size: 1024,
		order: 16, pairBits: [3]int{1, 6, 4}, pairParts: 3, pairs: 44344,
		periodBits: 9, gainBits: 7, shapeBits: 56, shapeSize: 36, shapes: 159520, peakWidth: 200,
		frames: [3]frameMode{
			{
				parts: 8, widths: widths128C, envelopeParts: 1, envelopeBits: 6, envelopes: 161824,
				vectorSize: 15, vectors: [2]int{162464, 163424},
			},
			{
				parts: 2, widths: widths512F, envelopeParts: 2, envelopeBits: 6, envelopes: 164384,
				vectorSize: 14, vectors: [2]int{165024, 165920},
			},
			{
				parts: 1, widths: widths1024D, envelopeParts: 4, envelopeBits: 6, envelopes: 166816,
				vectorSize: 15, vectors: [2]int{167328, 168288},
			},
		},
	},
	{
		channels: 2, kilohertz: 22, rate: 24, size: 1024,
		order: 16, pairBits: [3]int{1, 6, 4}, pairParts: 3, pairs: 44344,
		periodBits: 9, gainBits: 7, shapeBits: 56, shapeSize: 36, shapes: 169248, peakWidth: 200,
		frames: [3]frameMode{
			{
				parts: 8, widths: widths128B, envelopeParts: 1, envelopeBits: 6, envelopes: 171552,
				vectorSize: 15, vectors: [2]int{172192, 173152},
			},
			{
				parts: 2, widths: widths512D, envelopeParts: 2, envelopeBits: 6, envelopes: 174112,
				vectorSize: 14, vectors: [2]int{174752, 175648},
			},
			{
				parts: 1, widths: widths1024B, envelopeParts: 4, envelopeBits: 6, envelopes: 176544,
				vectorSize: 15, vectors: [2]int{177056, 178016},
			},
		},
	},
	{
		channels: 0, kilohertz: 44, rate: 32, size: 2048,
		order: 20, pairBits: [3]int{1, 6, 4}, pairParts: 4, pairs: 71928,
		periodBits: 9, gainBits: 7, shapeBits: 84, shapeSize: 54, shapes: 178976, peakWidth: 200,
		frames: [3]frameMode{
			{
				parts: 16, widths: widths128C, envelopeParts: 1, envelopeBits: 6, envelopes: 182432,
				vectorSize: 23, vectors: [2]int{183072, 184544},
			},
			{
				parts: 4, widths: widths512F, envelopeParts: 2, envelopeBits: 6, envelopes: 186016,
				vectorSize: 21, vectors: [2]int{186656, 188000},
			},
			{
				parts: 1, widths: widths2048A, envelopeParts: 4, envelopeBits: 6, envelopes: 189344,
				vectorSize: 22, vectors: [2]int{189984, 191392},
			},
		},
	},
	{
		channels: 0, kilohertz: 44, rate: 40, size: 2048,
		order: 20, pairBits: [3]int{1, 6, 4}, pairParts: 4, pairs: 71928,
		periodBits: 9, gainBits: 7, shapeBits: 84, shapeSize: 54, shapes: 178976, peakWidth: 200,
		frames: [3]frameMode{
			{
				parts: 16, widths: widths128C, envelopeParts: 1, envelopeBits: 6, envelopes: 182432,
				vectorSize: 18, vectors: [2]int{192800, 193952},
			},
			{
				parts: 4, widths: widths512F, envelopeParts: 2, envelopeBits: 6, envelopes: 186016,
				vectorSize: 17, vectors: [2]int{195104, 196192},
			},
			{
				parts: 1, widths: widths2048A, envelopeParts: 4, envelopeBits: 6, envelopes: 189344,
				vectorSize: 17, vectors: [2]int{197280, 198368},
			},
		},
	},
	{
		channels: 0, kilohertz: 44, rate: 48, size: 2048,
		order: 20, pairBits: [3]int{1, 6, 4}, pairParts: 4, pairs: 71928,
		periodBits: 9, gainBits: 7, shapeBits: 84, shapeSize: 54, shapes: 178976, peakWidth: 200,
		frames: [3]frameMode{
			{
				parts: 16, widths: widths128C, envelopeParts: 1, envelopeBits: 6, envelopes: 182432,
				vectorSize: 15, vectors: [2]int{199456, 200416},
			},
			{
				parts: 4, widths: widths512F, envelopeParts: 2, envelopeBits: 6, envelopes: 186016,
				vectorSize: 14, vectors: [2]int{201376, 202272},
			},
			{
				parts: 1, widths: widths2048A, envelopeParts: 4, envelopeBits: 6, envelopes: 189344,
				vectorSize: 14, vectors: [2]int{203168, 204064},
			},
		},
	},
}
