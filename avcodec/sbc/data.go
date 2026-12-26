// Bluetooth low-complexity, subband codec (SBC)
//
// Copyright (C) 2017  Aurelien Jacobs <aurel@gnuage.org>
// Copyright (C) 2012-2013  Intel Corporation
// Copyright (C) 2008-2010  Nokia Corporation
// Copyright (C) 2004-2010  Marcel Holtmann <marcel@holtmann.org>
// Copyright (C) 2004-2005  Henryk Ploetz <henryk@ploetzli.ch>
// Copyright (C) 2005-2008  Brad Midgley <bmidgley@xmission.com>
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

// Ported to Go from libavcodec/sbcdec_data.h in FFmpeg 9.1.

package sbc

// even4 contains the coefficients of the filter for 4 bands that go with the even blocks of the memory.
var even4 = [20]int32{
	0, -1431, -17773, 17772, 1430, -71, -2679, -25558, 10177, 401, -196, -3785, -32328, 3777, -245, -359, -4220, -36940,
	-804, -511,
}

// odd4 contains the coefficients of the filter for 4 bands that go with the odd blocks of the memory.
var odd4 = [20]int32{
	-503, -3392, -38577, -3392, -503, -511, -804, -36940, -4220, -359, -245, 3777, -32328, -3785, -196, 401, 10177,
	-25558, -2679, -71,
}

// even8 contains the coefficients of the filter for 8 bands that go with the even blocks of the memory.
var even8 = [40]int32{
	0, -1484, -17826, 17825, 1483, -42, -2105, -21754, 13942, 916, -90, -2742, -25579, 10243, 432, -146, -3342, -29150,
	6844, 46, -216, -3842, -32314, 3837, -237, -299, -4170, -34935, 1288, -424, -388, -4253, -36898, -767, -523, -468,
	-4016, -38114, -2322, -552,
}

// odd8 contains the coefficients of the filter for 8 bands that go with the odd blocks of the memory.
var odd8 = [40]int32{
	-528, -3392, -38524, -3392, -528, -552, -2322, -38114, -4016, -468, -523, -767, -36898, -4253, -388, -424, 1288,
	-34935, -4170, -299, -237, 3837, -32314, -3842, -216, 46, 6844, -29150, -3342, -146, 432, 10243, -25579, -2742, -90,
	916, 13942, -21754, -2105, -42,
}

// matrix4 contains the cosines of the transform for 4 bands.
var matrix4 = [32]int32{
	5792, -5793, -5793, 5792,
	3134, -7569, 7568, -3135,
	0, 0, 0, 0,
	-3135, 7568, -7569, 3134,
	-5793, 5792, 5792, -5793,
	-7569, -3135, 3134, 7568,
	-8192, -8192, -8192, -8192,
	-7569, -3135, 3134, 7568,
}

// matrix8 contains the cosines of the transform for 8 bands.
var matrix8 = [128]int32{
	5792, -5793, -5793, 5792, 5792, -5793, -5793, 5792,
	4551, -8035, 1598, 6811, -6812, -1599, 8034, -4552,
	3134, -7569, 7568, -3135, -3135, 7568, -7569, 3134,
	1598, -4552, 6811, -8035, 8034, -6812, 4551, -1599,
	0, 0, 0, 0, 0, 0, 0, 0,
	-1599, 4551, -6812, 8034, -8035, 6811, -4552, 1598,
	-3135, 7568, -7569, 3134, 3134, -7569, 7568, -3135,
	-4552, 8034, -1599, -6812, 6811, 1598, -8035, 4551,
	-5793, 5792, 5792, -5793, -5793, 5792, 5792, -5793,
	-6812, 1598, 8034, 4551, -4552, -8035, -1599, 6811,
	-7569, -3135, 3134, 7568, 7568, 3134, -3135, -7569,
	-8035, -6812, -4552, -1599, 1598, 4551, 6811, 8034,
	-8192, -8192, -8192, -8192, -8192, -8192, -8192, -8192,
	-8035, -6812, -4552, -1599, 1598, 4551, 6811, 8034,
	-7569, -3135, 3134, 7568, 7568, 3134, -3135, -7569,
	-6812, 1598, 8034, 4551, -4552, -8035, -1599, 6811,
}
