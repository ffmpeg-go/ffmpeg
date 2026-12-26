// On2 Audio for Video Codec
//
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

// Ported to Go from libavcodec/on2avcdata.c in FFmpeg 9.1.

package on2avc

// longBands contains the first coefficient of each band in a long transform, and the number of coefficients.
var longBands = []int{
	0, 4, 8, 12, 16, 20, 24, 28, 32, 36, 40, 48, 56, 64, 72, 80, 88, 96, 108, 120, 132, 144, 156, 172, 188, 204, 224, 244,
	264, 288, 312, 340, 368, 400, 432, 464, 496, 528, 560, 592, 624, 656, 688, 720, 752, 784, 816, 848, 880, 1024,
}

// shortBands is longBands for a short transform.
var shortBands = []int{
	0, 4, 8, 12, 16, 20, 24, 32, 40, 48, 56, 68, 80, 108, 128,
}

// waveletBands40 is longBands for windowWavelet and sample rates up to 40000 Hz.
var waveletBands40 = []int{
	0, 8, 16, 24, 32, 40, 48, 56, 64, 72, 80, 88, 96, 104, 112, 120, 128, 144, 160, 176, 192, 208, 224, 240, 256, 264,
	272, 280, 288, 296, 304, 312, 320, 328, 336, 344, 352, 360, 368, 376, 384, 400, 416, 432, 448, 464, 480, 496, 512,
	520, 528, 536, 544, 552, 560, 568, 576, 584, 592, 600, 608, 616, 624, 632, 640, 648, 656, 664, 672, 680, 688, 696,
	704, 712, 720, 728, 736, 744, 752, 760, 768, 800, 832, 864, 896, 928, 960, 992, 1024,
}

// waveletFirstBands40 is longBands for windowWaveletFirst and sample rates up to 40000 Hz.
var waveletFirstBands40 = []int{
	0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 136, 144, 152, 160, 168, 176, 184, 192, 208, 224, 240, 256, 264,
	272, 280, 288, 296, 304, 312, 320, 328, 336, 344, 352, 360, 368, 376, 384, 416, 448, 480, 512, 516, 520, 524, 528,
	532, 536, 540, 548, 556, 568, 580, 592, 608, 624, 640, 656, 672, 688, 704, 720, 736, 752, 768, 784, 800, 816, 832,
	848, 864, 880, 896, 912, 928, 944, 1024,
}

// waveletLastBands40 is longBands for windowWaveletLast and sample rates up to 40000 Hz.
var waveletLastBands40 = []int{
	0, 4, 8, 12, 16, 20, 24, 28, 36, 44, 56, 68, 80, 96, 112, 128, 144, 160, 176, 192, 208, 224, 240, 256, 272, 288, 304,
	320, 336, 352, 368, 384, 400, 416, 432, 512, 520, 528, 536, 544, 552, 560, 568, 576, 592, 608, 624, 640, 648, 656,
	664, 672, 680, 688, 696, 704, 720, 736, 752, 768, 776, 784, 792, 800, 808, 816, 824, 832, 840, 848, 856, 864, 872,
	880, 888, 896, 928, 960, 992, 1024,
}

// waveletBands44 is longBands for windowWavelet and sample rates above 40000 Hz.
var waveletBands44 = []int{
	0, 8, 16, 24, 32, 40, 48, 56, 64, 72, 80, 88, 96, 104, 112, 120, 128, 136, 144, 152, 160, 168, 176, 184, 192, 200,
	208, 216, 224, 232, 240, 248, 256, 264, 272, 280, 288, 296, 304, 312, 320, 328, 336, 344, 352, 360, 368, 376, 384,
	392, 400, 408, 416, 424, 432, 440, 448, 456, 464, 472, 480, 488, 496, 504, 512, 528, 544, 560, 576, 592, 608, 624,
	640, 672, 704, 736, 768, 832, 896, 960, 1024,
}

// waveletFirstBands44 is longBands for windowWaveletFirst and sample rates above 40000 Hz.
var waveletFirstBands44 = []int{
	0, 8, 16, 24, 32, 40, 48, 56, 64, 72, 80, 88, 96, 104, 112, 120, 128, 136, 144, 152, 160, 168, 176, 184, 192, 200,
	208, 216, 224, 232, 240, 248, 256, 272, 288, 304, 320, 352, 384, 448, 512, 516, 520, 524, 528, 532, 536, 540, 548,
	556, 568, 580, 592, 608, 624, 640, 656, 672, 688, 704, 720, 736, 752, 768, 784, 800, 816, 832, 848, 864, 880, 896,
	912, 928, 944, 1024,
}

// waveletLastBands44 is longBands for windowWaveletLast and sample rates above 40000 Hz.
var waveletLastBands44 = []int{
	0, 4, 8, 12, 16, 20, 24, 28, 36, 44, 56, 68, 80, 96, 112, 128, 144, 160, 176, 192, 208, 224, 240, 256, 272, 288, 304,
	320, 336, 352, 368, 384, 400, 416, 432, 512, 520, 528, 536, 544, 552, 560, 568, 576, 584, 592, 600, 608, 616, 624,
	632, 640, 648, 656, 664, 672, 680, 688, 696, 704, 712, 720, 728, 736, 744, 752, 760, 768, 784, 800, 816, 832, 864,
	896, 960, 1024,
}

// scaleSymbols contains the changes of the volume, plus 60, for scaleLengths.
var scaleSymbols = []int16{
	60, 59, 63, 53, 67, 50, 71, 74, 76, 79, 41, 81, 70, 48, 77, 44, 95, 86, 88, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24,
	100, 101, 102, 103, 104, 105, 106, 107, 108, 109, 111, 112, 113, 114, 115, 116, 117, 118, 26, 119, 120, 34, 94, 30,
	38, 82, 80, 39, 85, 36, 91, 96, 97, 27, 98, 25, 110, 0, 56, 65, 52, 68, 61, 62, 54, 51, 47, 72, 73, 45, 78, 42, 83,
	37, 35, 32, 29, 66, 69, 49, 46, 75, 43, 40, 84, 31, 33, 90, 92, 28, 87, 89, 93, 99, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11,
	12, 13, 14, 58, 57, 64, 55,
}

// scaleLengths contains the lengths of the codes for the changes of the volume.
var scaleLengths = []int8{
	2, 3, 5, 7, 7, 8, 9, 10, 11, 12, 13, 13, 8, 9, 11, 11, 13, 14, 16, 21, 21, 21, 21, 21, 21, 21, 21, 21, 21, 21, 21, 21,
	21, 21, 21, 21, 21, 21, 21, 21, 21, 21, 21, 21, 21, 21, 21, 20, 21, 21, 16, 17, 17, 13, 13, 12, 13, 14, 15, 16, 17,
	19, 20, 20, 19, 20, 20, 5, 6, 7, 7, 3, 4, 6, 7, 9, 9, 9, 10, 11, 12, 13, 14, 15, 16, 16, 6, 7, 8, 9, 10, 11, 13, 13,
	15, 15, 15, 16, 16, 14, 15, 16, 19, 20, 20, 20, 20, 20, 20, 20, 20, 20, 20, 20, 20, 20, 20, 3, 4, 5, 5,
}
