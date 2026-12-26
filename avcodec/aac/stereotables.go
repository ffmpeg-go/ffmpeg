// Tables for parametric stereo in AAC
// Copyright (c) 2010 Alex Converse <alex.converse@gmail.com>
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

// Ported to Go from libavcodec/aacpsdata.c, libavcodec/aacps_tablegen.h and libavcodec/aacps_fixed_tablegen.h in
// FFmpeg 9.1.

package aac

import (
	"math"
	"sync"

	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/softfloat"
)

const (
	stereoLevels    = 46 // The number of level differences: 15 with coarse steps and 31 with fine steps.
	coherences      = 8
	phaseHistory    = 8 * 8 * 8 // The number of combinations of three phases.
	filterLinks     = 3         // The number of all-pass filters after each other.
	maxFilteredBand = 50
)

// hybridFilter is a filter with 13 coefficients that divides a band. The coefficients are symmetric, so the table contains
// only the first seven.
type hybridFilter[T number] [7][2]T

// stereoTables contains the tables for parametric stereo.
//
// The arrays with two entries are for the two numbers of hybrid bands.
type stereoTables[T number] struct {
	smooth     [phaseHistory][2]T                    // The mean value of three phases as a complex number.
	mixing     [2][stereoLevels][coherences][4]T     // The gains, for the two ways to calculate them.
	eight      [8]hybridFilter[T]                    // For the first band with 20 groups.
	wide       [5][]hybridFilter[T]                  // For the first five bands with 34 groups.
	fractional [2][maxFilteredBand][filterLinks][2]T // The part of the delay that is less than one sample.
	phase      [2][maxFilteredBand][2]T
}

// tablesForStereo returns the tables. The first call calculates them.
func tablesForStereo[T number]() *stereoTables[T] {
	if isFixed[T]() {
		return any(fixedStereoTables()).(*stereoTables[T])
	}
	return any(floatStereoTables()).(*stereoTables[T])
}

// These are the prototypes of the hybrid filters.
var (
	prototypeEight  = [7]float32{0.00746082949812, 0.02270420949825, 0.04546865930473, 0.07266113929591, 0.09885108575264, 0.11793710567217, 0.125}
	prototypeTwelve = [7]float32{0.04081179924692, 0.03812810994926, 0.05144908135699, 0.06399831151592, 0.07428313801106, 0.08100347892914, 0.08333333333333}
	prototypeSecond = [7]float32{0.01565675600122, 0.03752716391991, 0.05417891378782, 0.08417044116767, 0.10307344158036, 0.12222452249753, 0.125}
	prototypeFour   = [7]float32{-0.05908211155639, -0.04871498374946, 0, 0.07778723915851, 0.16486303567403, 0.23279856662996, 0.25}
)

// setFilters makes the hybrid filters.
//
// Parameters:
//   - split: makes a number of filters from a prototype.
func (t *stereoTables[T]) setFilters(split func(prototype *[7]float32, count int) []hybridFilter[T]) {
	copy(t.eight[:], split(&prototypeEight, len(t.eight)))
	four := split(&prototypeFour, 4)
	t.wide = [5][]hybridFilter[T]{split(&prototypeTwelve, 12), split(&prototypeSecond, 8), four, four, four}
}

// These are the centers of the first hybrid bands. The units are 1/8 of a band for 20 groups, and 1/24 for 34 groups.
var (
	centers20 = [...]int8{-3, -1, 1, 3, 5, 7, 10, 14, 18, 22}
	centers34 = [...]int8{
		2, 6, 10, 14, 18, 22, 26, 30, 34, -10, -6, -2, 51, 57, 15, 21, 27, 33, 39, 45, 54, 66, 78, 42, 102, 66, 78, 90, 102,
		114, 126, 90,
	}
)

// bandCenters returns the centers of the hybrid bands that have an all-pass filter, multiplied by 24.
//
// Parameters:
//   - isWide: true for 34 groups.
func bandCenters(isWide bool) []int {
	if isWide {
		centers := make([]int, maxFilteredBand)
		for i := range centers {
			if centers[i] = 24*i - 636; i < len(centers34) {
				centers[i] = int(centers34[i])
			}
		}
		return centers
	}
	centers := make([]int, 30)
	for i := range centers {
		if centers[i] = 24*i - 156; i < len(centers20) {
			centers[i] = 3 * int(centers20[i])
		}
	}
	return centers
}

// These are the delays of the all-pass filters that are less than one sample.
var (
	linkDelays  = [filterLinks]float32{0.43, 0.75, 0.347}
	commonDelay = float32(0.39)
)

// setDelays makes the tables for the delays that are less than one sample.
//
// Parameters:
//   - rotate: returns the complex number for a delay and the center of a band. The last parameter is true for 34 groups.
func (t *stereoTables[T]) setDelays(rotate func(delay float32, center int, isWide bool) [2]T) {
	for i, isWide := range [2]bool{false, true} {
		for band, center := range bandCenters(isWide) {
			for link, delay := range linkDelays {
				t.fractional[i][band][link] = rotate(delay, center, isWide)
			}
			t.phase[i][band] = rotate(commonDelay, center, isWide)
		}
	}
}

// levelDifferences contains the ratio between the amplitudes of the two channels in decibels.
var levelDifferences = [stereoLevels]float64{
	-25, -18, -14, -10, -7, -4, -2, 0, 2, 4, 7, 10, 14, 18, 25,
	-50, -45, -40, -35, -30, -25, -22, -19, -16, -13, -10, -8, -6, -4, -2, 0, 2, 4, 6, 8, 10, 13, 16, 19, 22, 25, 30, 35, 40, 45, 50,
}

// amplitude converts decibels to a ratio of amplitudes.
//
// Parameters:
//   - level: the level in decibels.
func amplitude(level float64) float32 { return float32(math.Pow(10, level/20)) }

// These are the values of the coherence and their arccosines.
var (
	coherenceValues = [coherences]float32{1, 0.937, 0.84118, 0.60092, 0.36764, 0, -0.589, -1}
	coherenceAngles = [coherences]float32{0, 0.35685527, 0.57133466, 0.92614472, 1.1943263, math.Pi / 2, 2.2006171, math.Pi}

	// halfCoherenceAngles contains the half of each angle. The tables for fixed-point numbers use them.
	halfCoherenceAngles = [coherences]float32{0, 0.178427635, 0.28566733, 0.46307236, 0.59716315, 0.78539816, 1.10030855, 1.57079633}
)

// floatStereoTables returns the tables for floating-point numbers.
var floatStereoTables = sync.OnceValue(func() *stereoTables[float32] {
	t := new(stereoTables[float32])
	half := float32(math.Sqrt2 / 2)
	directions := [8][2]float32{{1, 0}, {half, half}, {0, 1}, {-half, half}, {-1, 0}, {-half, -half}, {0, -1}, {half, -half}}
	for i := range t.smooth {
		var sum [2]float32
		for j := range sum {
			sum[j] = float32(0.25*directions[i>>6][j]) + float32(0.5*directions[i>>3&7][j]) + directions[i&7][j]
		}
		x, y := float64(sum[0]), float64(sum[1])
		scale := float32(1 / math.Sqrt(float64(x*x)+float64(y*y)))
		t.smooth[i] = [2]float32{sum[0] * scale, sum[1] * scale}
	}
	for i, level := range levelDifferences {
		ratio := amplitude(level)
		for j := range coherences {
			t.mixing[0][i][j] = mixByRotation(ratio, coherenceAngles[j])
			t.mixing[1][i][j] = mixByComponents(ratio, max(coherenceValues[j], 0.05))
		}
	}
	t.setDelays(func(delay float32, center int, isWide bool) [2]float32 {
		angle := -math.Pi * float64(delay) * (float64(center) / 24)
		return [2]float32{float32(libm.Cos(angle)), float32(libm.Sin(angle))}
	})
	t.setFilters(func(prototype *[7]float32, count int) []hybridFilter[float32] {
		filters := make([]hybridFilter[float32], count)
		for i := range filters {
			for j, v := range prototype {
				angle := 2 * math.Pi * (float64(i) + 0.5) * float64(j-6) / float64(count)
				filters[i][j] = [2]float32{float32(float64(v) * libm.Cos(angle)), float32(float64(v) * -libm.Sin(angle))}
			}
		}
		return filters
	})
	return t
})

// mixByRotation calculates the gains with a rotation of the signal and of the noise.
//
// Parameters:
//   - ratio: the ratio between the amplitudes of the channels.
//   - angle: the arccosine of the coherence.
func mixByRotation(ratio, angle float32) [4]float32 {
	right := float32(math.Sqrt2) / squareRoot(1+float32(ratio*ratio))
	left := float32(ratio * right)
	half := float32(0.5 * angle)
	turn := float32(float32(half*(right-left)) * float32(math.Sqrt2/2))
	return [4]float32{
		left * libm.Cos32(turn+half), right * libm.Cos32(turn-half), left * libm.Sin32(turn+half), right * libm.Sin32(turn-half),
	}
}

// mixByComponents calculates the gains from the principal components of the two channels.
//
// Parameters:
//   - ratio: the ratio between the amplitudes of the channels.
//   - coherence: the coherence.
func mixByComponents(ratio, coherence float32) [4]float32 {
	first := 0.5 * libm.Atan232(2*ratio*coherence, float32(ratio*ratio)-1)
	if first < 0 {
		first = float32(float64(first) + math.Pi/2)
	}
	sum := ratio + 1/ratio
	sum = squareRoot(1 + (float32(4*coherence*coherence)-4)/float32(sum*sum))
	second := libm.Atan32(squareRoot((1 - sum) / (1 + sum)))
	scaled := func(a, b float32) float32 { return float32(float64(math.Sqrt2*float64(a)) * float64(b)) }
	cos1, sin1, cos2, sin2 := libm.Cos32(first), libm.Sin32(first), libm.Cos32(second), libm.Sin32(second)
	return [4]float32{scaled(cos1, cos2), scaled(sin1, cos2), -scaled(sin1, sin2), scaled(cos1, sin2)}
}

// fixedStereoTables returns the tables for fixed-point numbers. Most of them have 30 bits after the point. The hybrid filters
// have 31 bits.
var fixedStereoTables = sync.OnceValue(func() *stereoTables[int32] {
	const (
		one  = 1 << 30
		half = 759250125  // sqrt(1/2)
		root = 1518500250 // sqrt(2)
	)
	t := new(stereoTables[int32])
	directions := [8][2]int32{{one, 0}, {half, half}, {0, one}, {1 - half, half}, {1 - one, 0}, {1 - half, 1 - half}, {0, 1 - one}, {half, 1 - half}}
	for i := range t.smooth {
		first, second, third := i>>6, i>>3&7, i&7
		// The cosine theorem gives the square of the length of the sum.
		square := (directions[(first-second)&7][0]+8)>>4 + (directions[(first-third)&7][0]+4)>>3 +
			(directions[(second-third)&7][0]+2)>>2 + 0x15000000
		scale := softfloat.One.Div(softfloat.FromFixed(square, 28).Sqrt())
		for j := range t.smooth[i] {
			sum := (directions[first][j]+2)>>2 + directions[second][j]>>1 + directions[third][j]
			t.smooth[i][j] = product(sum, scale.Mantissa, uint(30-scale.Exponent))
		}
	}
	toAngle := func(radians float32, bits int) int32 { return fromFloat64(float64(radians)/math.Pi, bits) }
	for i, level := range levelDifferences {
		gain := func(level float64) int32 {
			return fromFloat[int32](float32(math.Sqrt(2/(1+math.Pow(10, level/10)))), 30)
		}
		right, left := gain(level), gain(-level)
		column := 0
		for j, half := range halfCoherenceAngles {
			angle := toAngle(half, 31)
			turn := product(product(angle, root, 31), right-left, 31)
			sin1, cos1 := softfloat.SinCos(turn + angle>>1)
			sin2, cos2 := softfloat.SinCos(turn - angle>>1)
			t.mixing[0][i][j] = [4]int32{product(left, cos1, 30), product(right, cos2, 30), product(left, sin1, 30), product(right, sin2, 30)}

			sin1, cos1 = softfloat.SinCos(toAngle(rotations[i][column], 30))
			sin2, cos2 = softfloat.SinCos(toAngle(openings[i][column], 30))
			cos1, sin1 = product(cos1, root, 30), product(sin1, root, 30)
			t.mixing[1][i][j] = [4]int32{product(cos1, cos2, 30), product(sin1, cos2, 30), -product(sin1, sin2, 30), product(cos1, sin2, 30)}
			if j < 5 || j > 6 { // The coherence is not less than 0.05, so the values for the last three columns are equal.
				column++
			}
		}
	}
	t.setDelays(func(delay float32, center int, isWide bool) [2]int32 {
		v := int64(fromFloat[int32](delay, 31))
		angle := int32((v*int64(center/3) + 1<<3) >> 4)
		if isWide { // As in FFmpeg, the constant for the rounding is larger than necessary.
			angle = int32((v*int64(fromFloat64(float64(center)/768, 31)) + 1<<28) >> 27)
		}
		sin, cos := softfloat.SinCos(-angle)
		return [2]int32{cos, sin}
	})
	t.setFilters(fixedHybridFilters)
	return t
})

// stereoLengths contains the lengths of the codes of the codebooks for parametric stereo. Refer to stereoBook.
var stereoLengths = [10][]int8{
	{
		4, 4, 3, 3, 5, 5, 6, 6, 7, 7, 8, 8, 9, 11, 12, 12, 10, 10, 17, 17, 17, 17, 16, 16, 14, 13, 13, 14, 17, 17, 18,
		18, 18, 18, 15, 11, 11, 15, 18, 18, 18, 18, 18, 18, 18, 18, 14, 14, 18, 18, 18, 18, 18, 18, 18, 18, 16, 16, 12,
		10, 1,
	},
	{
		2, 7, 7, 6, 6, 8, 9, 9, 11, 12, 15, 15, 15, 15, 13, 10, 10, 13, 15, 15, 16, 16, 16, 16, 16, 16, 16, 16, 16, 16,
		16, 16, 16, 16, 15, 14, 12, 12, 11, 11, 14, 15, 16, 16, 13, 13, 14, 14, 16, 16, 15, 15, 16, 16, 13, 12, 9, 5, 5,
		3, 1,
	},
	{
		1, 3, 3, 4, 4, 5, 5, 6, 6, 6, 7, 8, 9, 10, 11, 13, 13, 14, 14, 15, 15, 16, 17, 17, 17, 17, 17, 18, 18,
	},
	{
		1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 17, 17, 19, 19, 19, 19, 20, 20, 20, 20, 20, 20, 20, 20,
	},
	{
		1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 14,
	},
	{
		1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 14,
	},
	{
		3, 4, 4, 4, 4, 4, 4, 1,
	},
	{
		4, 5, 5, 4, 4, 3, 3, 1,
	},
	{
		3, 3, 4, 4, 4, 5, 5, 1,
	},
	{
		4, 4, 4, 5, 5, 3, 3, 1,
	},
}

// stereoSymbols contains the symbols for stereoLengths.
var stereoSymbols = [10][]uint8{
	{
		28, 32, 29, 31, 27, 33, 26, 34, 25, 35, 24, 36, 37, 40, 19, 41, 22, 38, 9, 51, 11, 49, 13, 47, 16, 18, 42, 44,
		12, 48, 4, 5, 2, 3, 15, 21, 39, 45, 8, 52, 6, 7, 55, 56, 53, 54, 17, 43, 59, 60, 57, 58, 0, 1, 10, 50, 14, 46,
		20, 23, 30,
	},
	{
		31, 26, 34, 27, 33, 35, 24, 36, 39, 41, 9, 10, 48, 49, 17, 23, 37, 43, 11, 12, 4, 56, 2, 3, 59, 60, 57, 58, 0,
		1, 5, 55, 6, 54, 13, 15, 20, 40, 22, 38, 45, 47, 7, 53, 18, 42, 16, 44, 8, 52, 14, 46, 50, 51, 19, 21, 25, 28,
		32, 29, 30,
	},
	{
		14, 15, 13, 16, 12, 17, 11, 10, 18, 19, 9, 20, 8, 7, 21, 22, 6, 23, 24, 5, 25, 4, 3, 0, 1, 2, 26, 27, 28,
	},
	{
		14, 13, 15, 12, 16, 11, 17, 10, 18, 9, 19, 8, 20, 21, 7, 22, 6, 23, 0, 1, 2, 3, 4, 5, 24, 25, 26, 27, 28,
	},
	{
		7, 8, 6, 9, 5, 10, 4, 11, 12, 3, 13, 2, 14, 1, 0,
	},
	{
		7, 8, 6, 9, 5, 10, 4, 11, 3, 12, 2, 13, 1, 0, 14,
	},
	{
		1, 4, 5, 3, 6, 2, 7, 0,
	},
	{
		5, 4, 3, 2, 6, 1, 7, 0,
	},
	{
		7, 1, 3, 6, 2, 5, 4, 0,
	},
	{
		5, 2, 6, 4, 3, 1, 7, 0,
	},
}

// parameterBands contains the group of each hybrid band. The rows are for 20 groups and for 34 groups.
var parameterBands = [2][]uint8{
	{
		1, 0, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 14, 15, 15, 15, 16, 16, 16, 16, 17, 17, 17, 17, 17, 18,
		18, 18, 18, 18, 18, 18, 18, 18, 18, 18, 18, 19, 19, 19, 19, 19, 19, 19, 19, 19, 19, 19, 19, 19, 19, 19, 19, 19,
		19, 19, 19, 19, 19, 19, 19, 19, 19, 19, 19, 19,
	},
	{
		0, 1, 2, 3, 4, 5, 6, 6, 7, 2, 1, 0, 10, 10, 4, 5, 6, 7, 8, 9, 10, 11, 12, 9, 14, 11, 12, 13, 14, 15, 16, 13, 16,
		17, 18, 19, 20, 21, 22, 22, 23, 23, 24, 24, 25, 25, 26, 26, 27, 27, 27, 28, 28, 28, 29, 29, 29, 30, 30, 30, 31,
		31, 31, 31, 32, 32, 32, 32, 33, 33, 33, 33, 33, 33, 33, 33, 33, 33, 33, 33, 33, 33, 33, 33, 33, 33, 33, 33, 33,
		33, 33,
	},
}

// rotations contains the angles of the rotation for each level and each coherence that is not 0 and not -0.589. Only the
// tables for fixed-point numbers use them.
var rotations = [stereoLevels][6]float32{
	{1.514621377, 1.5181334019, 1.5234849453, 1.5369486809, 1.5500687361, 1.5679757595},
	{1.4455626011, 1.4531552792, 1.4648091793, 1.4945238829, 1.5239057541, 1.5644006729},
	{1.3738563061, 1.38512218, 1.4026404619, 1.4484288692, 1.4949874878, 1.560407877},
	{1.2645189762, 1.2796478271, 1.3038636446, 1.3710125685, 1.4443849325, 1.5532352924},
	{1.1507037878, 1.1669205427, 1.1938756704, 1.2754167318, 1.3761177063, 1.5429240465},
	{1.0079245567, 1.0208238363, 1.0433073044, 1.1208510399, 1.2424604893, 1.5185726881},
	{0.8995233774, 0.9069069624, 0.9201194048, 0.9698365927, 1.0671583414, 1.4647934437},
	{0.7853981853, 0.7853981853, 0.7853981853, 0.7853981853, 0.7853981853, 0.7853981853},
	{0.6712729335, 0.6638893485, 0.6506769061, 0.6009597182, 0.5036380291, 0.1060028747},
	{0.5628717542, 0.5499725342, 0.5274890065, 0.4499453008, 0.3283358216, 0.0522236861},
	{0.4200925827, 0.4038758278, 0.3769206405, 0.2953795493, 0.1946786791, 0.0278722942},
	{0.3062773645, 0.2911485136, 0.2669326365, 0.1997837722, 0.1264114529, 0.0175609849},
	{0.196939975, 0.185674116, 0.1681558639, 0.1223674342, 0.0758088827, 0.0103884479},
	{0.1252337098, 0.1176410317, 0.1059871912, 0.0762724727, 0.0468905345, 0.0063956482},
	{0.0561749674, 0.0526629239, 0.0473113805, 0.0338476151, 0.0207276177, 0.0028205961},
	{1.5676341057, 1.5678333044, 1.5681363344, 1.5688960552, 1.5696337223, 1.5706381798},
	{1.5651730299, 1.5655272007, 1.5660660267, 1.5674170256, 1.5687289238, 1.5705151558},
	{1.5607966185, 1.5614265203, 1.5623844862, 1.5647867918, 1.5671195984, 1.5702962875},
	{1.5530153513, 1.5541347265, 1.555837512, 1.5601085424, 1.5642569065, 1.56990695},
	{1.5391840935, 1.5411708355, 1.5441943407, 1.5517836809, 1.5591609478, 1.5692136288},
	{1.514621377, 1.5181334019, 1.5234849453, 1.5369486809, 1.5500687361, 1.5679757595},
	{1.4915299416, 1.49644804, 1.5039558411, 1.5229074955, 1.5414420366, 1.5667995214},
	{1.4590617418, 1.4658898115, 1.4763505459, 1.5029321909, 1.5291173458, 1.565114975},
	{1.4136143923, 1.4229322672, 1.4373078346, 1.4743183851, 1.5113102198, 1.5626684427},
	{1.3505556583, 1.3628427982, 1.3820509911, 1.4327841997, 1.4850014448, 1.5590143204},
	{1.2645189762, 1.2796478271, 1.3038636446, 1.3710125685, 1.4443849325, 1.5532352924},
	{1.1919227839, 1.2081253529, 1.2346779108, 1.3123005629, 1.403416872, 1.5471596718},
	{1.1061993837, 1.1219338179, 1.1484941244, 1.2320860624, 1.3421301842, 1.5373806953},
	{1.0079245567, 1.0208238363, 1.0433073044, 1.1208510399, 1.2424604893, 1.5185726881},
	{0.8995233774, 0.9069069624, 0.9201194048, 0.9698365927, 1.0671583414, 1.4647934437},
	{0.7853981853, 0.7853981853, 0.7853981853, 0.7853981853, 0.7853981853, 0.7853981853},
	{0.6712729335, 0.6638893485, 0.6506769061, 0.6009597182, 0.5036380291, 0.1060028747},
	{0.5628717542, 0.5499725342, 0.5274890065, 0.4499453008, 0.3283358216, 0.0522236861},
	{0.464596957, 0.4488625824, 0.4223022461, 0.3387103081, 0.2286661267, 0.0334156826},
	{0.3788735867, 0.3626709878, 0.3361184299, 0.2584958076, 0.1673794836, 0.0236366931},
	{0.3062773645, 0.2911485136, 0.2669326365, 0.1997837722, 0.1264114529, 0.0175609849},
	{0.2202406377, 0.2079535723, 0.18874529, 0.1380121708, 0.0857949182, 0.0117820343},
	{0.1571819335, 0.1478640437, 0.1334884763, 0.0964778885, 0.0594860613, 0.0081279324},
	{0.1117345318, 0.1049065739, 0.094445765, 0.0678641573, 0.0416790098, 0.0056813755},
	{0.0792663917, 0.0743482932, 0.0668405443, 0.0478888862, 0.0293543357, 0.0039967746},
	{0.0561749674, 0.0526629239, 0.0473113805, 0.0338476151, 0.0207276177, 0.0028205961},
	{0.0316122435, 0.0296254847, 0.026601946, 0.0190126132, 0.0116353342, 0.0015827164},
	{0.0177809205, 0.0166615788, 0.0149587989, 0.0106877899, 0.0065393616, 0.00088942},
	{0.0099996664, 0.0093698399, 0.008411848, 0.0060095116, 0.0036767013, 0.0005000498},
	{0.0056233541, 0.0052691097, 0.0047303112, 0.003379277, 0.0020674451, 0.0002811795},
	{0.0031622672, 0.0029630491, 0.0026600463, 0.0019002859, 0.0011625893, 0.0001581155},
}

// openings contains the second angle for each entry of rotations.
var openings = [stereoLevels][6]float32{
	{0.0, 0.0195873566, 0.0303316917, 0.0448668823, 0.0522258915, 0.0561044961},
	{0.0, 0.0433459543, 0.0672172382, 0.09971679, 0.1162951663, 0.1250736862},
	{0.0, 0.0672341362, 0.1045235619, 0.155890435, 0.182472378, 0.1966800541},
	{0.0, 0.1011129096, 0.1580764502, 0.2387557179, 0.2820728719, 0.3058380187},
	{0.0, 0.1315985769, 0.2072522491, 0.318818748, 0.3825501204, 0.419395119},
	{0.0, 0.1603866369, 0.2549437582, 0.402944684, 0.4980689585, 0.5615641475},
	{0.0, 0.1736015975, 0.2773745656, 0.4461984038, 0.5666890144, 0.6686112881},
	{0.0, 0.1784276664, 0.2856673002, 0.4630723596, 0.5971632004, 0.7603877187},
	{0.0, 0.1736015975, 0.2773745656, 0.4461984038, 0.5666890144, 0.6686112881},
	{0.0, 0.1603866369, 0.2549437582, 0.402944684, 0.4980689585, 0.5615641475},
	{0.0, 0.1315985769, 0.2072522491, 0.318818748, 0.3825501204, 0.419395119},
	{0.0, 0.1011129096, 0.1580764502, 0.2387557179, 0.2820728719, 0.3058380187},
	{0.0, 0.0672341362, 0.1045235619, 0.155890435, 0.182472378, 0.1966800541},
	{0.0, 0.0433459543, 0.0672172382, 0.09971679, 0.1162951663, 0.1250736862},
	{0.0, 0.0195873566, 0.0303316917, 0.0448668823, 0.0522258915, 0.0561044961},
	{0.0, 0.0011053939, 0.0017089852, 0.0025254129, 0.0029398468, 0.003159717},
	{0.0, 0.0019607407, 0.0030395309, 0.0044951206, 0.0052305623, 0.0056152637},
	{0.0, 0.0034913034, 0.0054070661, 0.0079917293, 0.0092999367, 0.0099875759},
	{0.0, 0.0062100487, 0.0096135242, 0.0142110568, 0.0165348612, 0.0177587029},
	{0.0, 0.0110366223, 0.017086314, 0.0252620988, 0.0293955617, 0.0315726399},
	{0.0, 0.0195873566, 0.0303316917, 0.0448668823, 0.0522258915, 0.0561044961},
	{0.0, 0.0275881495, 0.0427365713, 0.0632618815, 0.0736731067, 0.0791663304},
	{0.0, 0.0387469754, 0.0600636788, 0.0890387669, 0.1037906483, 0.1115923747},
	{0.0, 0.0541138873, 0.0839984417, 0.1248718798, 0.1458375156, 0.1569785923},
	{0.0, 0.0747506917, 0.1163287833, 0.1738867164, 0.2038587779, 0.2199459076},
	{0.0, 0.1011129096, 0.1580764502, 0.2387557179, 0.2820728719, 0.3058380187},
	{0.0, 0.1212290376, 0.190394938, 0.2907958031, 0.3466993868, 0.3782821596},
	{0.0, 0.1418247074, 0.2240308374, 0.3474813402, 0.4202919006, 0.4637607038},
	{0.0, 0.1603866369, 0.2549437582, 0.402944684, 0.4980689585, 0.5615641475},
	{0.0, 0.1736015975, 0.2773745656, 0.4461984038, 0.5666890144, 0.6686112881},
	{0.0, 0.1784276664, 0.2856673002, 0.4630723596, 0.5971632004, 0.7603877187},
	{0.0, 0.1736015975, 0.2773745656, 0.4461984038, 0.5666890144, 0.6686112881},
	{0.0, 0.1603866369, 0.2549437582, 0.402944684, 0.4980689585, 0.5615641475},
	{0.0, 0.1418247074, 0.2240308374, 0.3474813402, 0.4202919006, 0.4637607038},
	{0.0, 0.1212290376, 0.190394938, 0.2907958031, 0.3466993868, 0.3782821596},
	{0.0, 0.1011129096, 0.1580764502, 0.2387557179, 0.2820728719, 0.3058380187},
	{0.0, 0.0747506917, 0.1163287833, 0.1738867164, 0.2038587779, 0.2199459076},
	{0.0, 0.0541138873, 0.0839984417, 0.1248718798, 0.1458375156, 0.1569785923},
	{0.0, 0.0387469754, 0.0600636788, 0.0890387669, 0.1037906483, 0.1115923747},
	{0.0, 0.0275881495, 0.0427365713, 0.0632618815, 0.0736731067, 0.0791663304},
	{0.0, 0.0195873566, 0.0303316917, 0.0448668823, 0.0522258915, 0.0561044961},
	{0.0, 0.0110366223, 0.017086314, 0.0252620988, 0.0293955617, 0.0315726399},
	{0.0, 0.0062100487, 0.0096135242, 0.0142110568, 0.0165348612, 0.0177587029},
	{0.0, 0.0034913034, 0.0054070661, 0.0079917293, 0.0092999367, 0.0099875759},
	{0.0, 0.0019607407, 0.0030395309, 0.0044951206, 0.0052305623, 0.0056152637},
	{0.0, 0.0011053939, 0.0017089852, 0.0025254129, 0.0029398468, 0.003159717},
}

// fixedHybridFilters makes a number of hybrid filters from a prototype.
//
// Parameters:
//   - prototype: the filter for a real signal at the frequency 0.
//   - count: the number of filters.
func fixedHybridFilters(prototype *[7]float32, count int) []hybridFilter[int32] {
	rotation := func(turn float64) (sin, cos int32) {
		return int32(math.Round(libm.Sin(2*math.Pi*turn) * (1 << 30))), int32(math.Round(libm.Cos(2*math.Pi*turn) * (1 << 30)))
	}
	sinHalf, cosHalf := rotation(0.5 / float64(count))
	filters := make([]hybridFilter[int32], count)
	for i := range filters {
		for j, v := range prototype {
			// The angle is (i+1/2)*(j-6)/count turns.
			steps := (i*(j-6)+j>>1-3)%count + count
			sin, cos := rotation(float64(steps%count) / float64(count))
			if j&1 != 0 {
				sin, cos = productSum(sin, cosHalf, cos, sinHalf, 30), productSum(cos, cosHalf, -sin, sinHalf, 30)
			}
			coefficient := fromFloat[int32](v, 31)
			filters[i][j] = [2]int32{product(coefficient, cos, 30), -product(coefficient, sin, 30)}
		}
	}
	return filters
}
