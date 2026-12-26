// Known levels for the effect dolbyb
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License version 2
// as published by the Free Software Foundation.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

package typeb

// known has the results of the calibration for frequent sample rates and the usual factor. The calibration takes up to one
// second.
var known = map[settings]levels{
	{1, 44100, 5, false}: {3.3394733387068234, 11481190953},
	{2, 44100, 5, false}: {3.3268118128622453, 11411899463},
	{3, 44100, 5, false}: {3.339476182677772, 11481190968},
	{4, 44100, 5, false}: {2.476505975230504, 11447348075},
	{1, 48000, 5, false}: {3.3149602182988236, 11481544484},
	{2, 48000, 5, false}: {3.302824884014809, 11413021857},
	{3, 48000, 5, false}: {3.3149599803070213, 11481544478},
	{4, 48000, 5, false}: {2.460465508641517, 11447805840},
	{1, 96000, 3, false}: {3.1723728917172886, 11490803972},
	{2, 96000, 3, false}: {3.1673087209989133, 11424940105},
	{3, 96000, 3, false}: {3.172372711776232, 11490803949},
	{4, 96000, 3, false}: {2.402191760466577, 11452076237},
}
