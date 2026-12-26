// LAME, polyphase filter and MDCT
// Copyright (c) 1999-2000 Takehiro Tominaga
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

// Ported to Go from libmp3lame/newmdct.c in LAME 3.100.

package lame

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

const (
	bandCount = 32 // The number of bands of the polyphase filter.
	bandLines = granuleSize / bandCount
)

// bandWindow is the window of the polyphase filter. Each row is for two outputs. The last two numbers of a row are the cotangent of
// an angle and a factor for the difference. It is enwindow in LAME.
var bandWindow = [bandCount/2 - 1][18]float32{
	{-0.148252383, 32.3081436, 296.403442, 883.13446, 11113.9473, 1057.27136, 305.740234, 30.8259296, 3.85331893, 59.4290047, 709.589966, 5281.91113, -5829.66504, -817.629333, -76.9165726, -4.59426975, 0.906347156, 0.196034282},
	{-0.154666945, 34.3243866, 301.806763, 817.599609, 11573.7959, 1181.25208, 321.597321, 31.2320213, 3.71070957, 53.6509476, 684.167419, 5224.56641, -6366.39209, -908.976624, -89.8306885, -5.41139746, 0.820678771, 0.390180647},
	{-0.160708889, 36.1470337, 304.118164, 732.74292, 11989.6104, 1300.01233, 335.284912, 31.4881611, 3.37387586, 47.2322426, 652.737183, 5132.41406, -6909.08691, -1001.99902, -103.621857, -6.1049161, 0.741650522, 0.580569327},
	{-0.166363671, 37.7516518, 303.011047, 627.974731, 12358.7637, 1412.27795, 346.749695, 31.5982876, 3.15986347, 40.5787849, 616.167114, 5007.83301, -7454.04053, -1095.79602, -118.244118, -6.81846952, 0.668178618, 0.765366852},
	{-0.171617672, 39.1155205, 298.341339, 503.525909, 12679.5898, 1516.58215, 355.985077, 31.3952408, 2.91642118, 33.7971687, 574.894409, 4853.23486, -7997.57031, -1189.76245, -133.644485, -7.72027683, 0.599376917, 0.942793489},
	{-0.17645824, 40.218792, 289.998199, 359.322601, 12950.2588, 1612.10144, 362.850677, 31.0459213, 2.82222199, 26.988863, 529.899658, 4671.37207, -8535.89941, -1282.58984, -149.585541, -8.64349461, 0.534511149, 1.11114049},
	{-0.361747384, 41.0443001, 277.546326, 195.638596, 13169.4385, 1697.64331, 367.409851, 30.5570374, 2.5314734, 20.0701542, 481.502075, 4464.97021, -9065.36914, -1373.62842, -166.166046, -9.58289337, 0.472964764, 1.26878655},
	{-0.369706839, 41.3932152, 261.293579, 12.9354763, 13336.1318, 1772.50867, 369.76535, 29.7513237, 2.40231919, 13.3047953, 430.561584, 4237.05664, -9581.93164, -1461.69141, -183.127335, -10.7180099, 0.414213568, 1.41421354},
	{-0.376775593, 41.6194878, 241.054245, -187.946655, 13450.0635, 1836.15393, 369.490875, 29.0018482, 2.07147598, 6.77959108, 377.776794, 3990.38647, -10081.709, -1545.94739, -200.376297, -11.8644819, 0.357805729, 1.54602087},
	{-0.382936686, 41.1516457, 216.476837, -406.156952, 13511.1367, 1887.80762, 367.302521, 28.1362133, 1.91388071, 0.382936686, 323.853668, 3728.14722, -10561.2334, -1625.20264, -217.625244, -13.0154324, 0.303346694, 1.66293919},
	{-0.582262874, 40.3563919, 188.200714, -640.270691, 13519.2148, 1927.60229, 362.819763, 26.9688225, 1.74638176, -5.62650681, 269.301666, 3453.38647, -11016.1455, -1698.65698, -234.765869, -14.1635141, 0.25048697, 1.76384258},
	{-0.588717997, 39.2342911, 155.760956, -889.249268, 13475.4707, 1955.05347, 356.445099, 25.8949528, 1.56950331, -11.1819391, 214.808838, 3169.16406, -11443.3213, -1765.15881, -251.689087, -15.4975595, 0.198912367, 1.84775901},
	{-0.791258216, 37.393692, 119.699486, -1151.0957, 13380.4463, 1970.39526, 348.019592, 24.7314873, 1.3850131, -16.4214096, 161.050293, 2878.33228, -11838.9912, -1823.98584, -268.285492, -16.8172455, 0.148335993, 1.91388071},
	{-0.796064317, 35.2322121, 80.0192795, -1424.02124, 13235.7939, 1973.80408, 337.990875, 23.2891598, 1.39342558, -21.0996704, 108.483482, 2583.70068, -12199.7266, -1874.27808, -284.246704, -18.1136971, 0.0984914005, 1.9615705},
	{-0.99879545, 32.5630798, 36.9583664, -1706.07544, 13043.2871, 1965.38306, 326.431824, 22.1750183, 1.19863832, -25.3712482, 57.5350609, 2288.41895, -12522.6748, -1914.84009, -299.262421, -19.3780556, 0.0491268486, 1.99036944},
}

// middleWindow is the window for the two outputs in the middle.
var middleWindow = [15]float32{
	10612.8027, 5302.1582, 929.776306, 728.801086, 288.097656, 64.9173889, 30.1250038, 4.10145664, 12804.7979, 1945.55164, 313.4245, 20.8015938, 1995.15564, 9.00083923, -29.2021809,
}

// blockWindows contains the windows of the MDCT for each type of a long block, divided by the tangents of [turns].
var blockWindows = [4][36]float32{
	blockNormal: {
		2.38219167e-13, 6.4233059e-13, 9.40084924e-13, 1.12243504e-12, 1.18384035e-12, 1.12243504e-12, 9.40084924e-13, 6.4233059e-13, 2.38219167e-13,
		5.45611603e-12, 4.87898524e-12, 4.24044914e-12, 3.55990909e-12, 2.85804345e-12, 2.15617758e-12, 1.47563775e-12, 8.37101493e-13, 2.5997062e-13,
		-5.45611603e-12, -4.87898524e-12, -4.24044914e-12, -3.55990909e-12, -2.85804345e-12, -2.15617758e-12, -1.47563775e-12, -8.37101493e-13, -2.5997062e-13,
		-2.38219167e-13, -6.4233059e-13, -9.40084924e-13, -1.12243504e-12, -1.18384035e-12, -1.12243504e-12, -9.40084924e-13, -6.4233059e-13, -2.38219167e-13,
	},
	blockStart: {
		2.38219167e-13, 6.4233059e-13, 9.40084924e-13, 1.12243504e-12, 1.18384035e-12, 1.12243504e-12, 9.40084924e-13, 6.4233059e-13, 2.38219167e-13,
		5.45611603e-12, 4.87898524e-12, 4.24044914e-12, 3.55990909e-12, 2.85804345e-12, 2.15617758e-12, 1.47563775e-12, 8.37101493e-13, 2.5997062e-13,
		-5.46131413e-12, -4.92108567e-12, -4.34340498e-12, -3.73266825e-12, -3.09352392e-12, -2.4308357e-12, -1.73467902e-12, -9.74825364e-13, -2.79743514e-13,
		0, 0, 0, 0, 0, 0, -2.28374828e-13, -4.03785891e-13, -2.14654751e-13,
	},
	blockStop: {
		0, 0, 0, 0, 0, 0, 2.28374828e-13, 4.03785891e-13, 2.14654751e-13,
		5.46131413e-12, 4.92108567e-12, 4.34340498e-12, 3.73266825e-12, 3.09352392e-12, 2.4308357e-12, 1.73467902e-12, 9.74825364e-13, 2.79743514e-13,
		-5.45611603e-12, -4.87898524e-12, -4.24044914e-12, -3.55990909e-12, -2.85804345e-12, -2.15617758e-12, -1.47563775e-12, -8.37101493e-13, -2.5997062e-13,
		-2.38219167e-13, -6.4233059e-13, -9.40084924e-13, -1.12243504e-12, -1.18384035e-12, -1.12243504e-12, -9.40084924e-13, -6.4233059e-13, -2.38219167e-13,
	},
}

// shortWindow is the first quarter of the window of a short block.
var shortWindow = [3]float32{0.131652504, 0.414213568, 0.767327011}

// turns contains tangents for the first step of a long MDCT.
var turns = [9]float32{1.09130847, 1.3032254, 1.56968558, 1.92098212, 2.41421366, 3.17159486, 4.51070833, 7.59575415, 22.9037647}

// cosines contains the constants of a long MDCT.
var cosines = [8]float32{0.98480773, 0.642787635, 0.342020154, 0.939692616, -0.173648179, -0.766044438, 0.866025388, 0.5}

// aliasSines and aliasCosines contain the constants of the butterflies between two bands.
var (
	aliasSines   = [8]float32{-0.51449573, -0.471731961, -0.31337744, -0.181913197, -0.0945741907, -0.0409655832, -0.0141985686, -0.00369997462}
	aliasCosines = [8]float32{0.857492924, 0.881742001, 0.949628651, 0.983314574, 0.99551779, 0.999160588, 0.999899209, 0.999993145}
)

// bandOrder contains the position of each band in the output of the polyphase filter.
var bandOrder = [bandCount]uint8{
	0, 1, 16, 17, 8, 9, 24, 25, 4, 5, 20, 21, 12, 13, 28, 29,
	2, 3, 18, 19, 10, 11, 26, 27, 6, 7, 22, 23, 14, 15, 30, 31,
}

// slot contains one output of the polyphase filter: a number for each band.
type slot [bandCount]float32

// subbandFilter splits the signal into lines. It has the memory of the polyphase filter: the output for the current granule and the
// one before it, for each channel.
type subbandFilter struct {
	slots [2][3][bandLines]slot
}

// analyze calculates the lines of all granules of a frame. It is mdct_sub48 in LAME.
//
// Parameters:
//   - q: the quantizer. The function writes to the granules.
//   - samples: the samples of each channel. The first sample is the start of the window.
func (f *subbandFilter) analyze(q *quantizer, samples *[2][]float32) {
	for channel := range q.channels {
		slots := &f.slots[channel]
		for i := range q.granules {
			next := &slots[i+1]
			polyphase.Best(next, samples[channel][granuleSize*i:])
			g := &q.parts[i][channel]
			for band, gain := range q.bandpass {
				lines := (*[bandLines]float32)(g.spectrum[band*bandLines:])
				if gain < 1e-12 {
					*lines = [bandLines]float32{}
				} else {
					at := bandOrder[band]
					if gain < 1 {
						for j := range next {
							next[j][at] *= gain
						}
					}
					transformBand(lines, &slots[i], next, int(at), g.blockType)
				}
				if g.blockType != blockShort && band != 0 {
					removeAliases((*[2 * bandLines]float32)(g.spectrum[(band-1)*bandLines:]))
				}
			}
		}
		slots[0] = slots[q.granules]
	}
}

// removeAliases combines the lines near the border of two bands.
//
// Parameters:
//   - lines: the lines of the two bands.
func removeAliases(lines *[2 * bandLines]float32) {
	for i := range aliasSines {
		low, high := lines[bandLines-1-i], lines[bandLines+i]
		s, c := aliasSines[i], aliasCosines[i]
		lines[bandLines-1-i] = float32(high*s) + float32(low*c)
		lines[bandLines+i] = float32(high*c) - float32(low*s)
	}
}

// transformBand calculates the MDCT of one band.
//
// Parameters:
//   - lines: the function writes the lines here.
//   - last, next: the outputs of the polyphase filter for the granule before this one, and for this granule.
//   - at: the position of the band in these outputs.
//   - blockType: the type of the block.
func transformBand(lines *[bandLines]float32, last, next *[bandLines]slot, at, blockType int) {
	if blockType == blockShort {
		for i, w := range shortWindow {
			lines[3*i] = float32(last[6+i][at]*w) - last[11-i][at]
			lines[3*i+9] = float32(last[17-i][at]*w) + last[12+i][at]
			lines[3*i+1] = float32(last[12+i][at]*w) - last[17-i][at]
			lines[3*i+10] = float32(next[5-i][at]*w) + next[i][at]
			lines[3*i+2] = float32(next[i][at]*w) - next[5-i][at]
			lines[3*i+11] = float32(next[11-i][at]*w) + next[6+i][at]
		}
		for i := range 3 {
			transformShort((*[16]float32)(lines[i:]))
		}
		return
	}
	var work [bandLines]float32
	w := &blockWindows[blockType]
	for i, turn := range turns {
		a := float32(w[i+18]*next[i][at]) + float32(w[i+27]*next[17-i][at])
		b := float32(w[i]*last[i][at]) - float32(w[i+9]*last[17-i][at])
		work[i] = a - float32(b*turn)
		work[i+9] = float32(a*turn) + b
	}
	transformLong(lines, &work)
}

// transformShort calculates the MDCT of one part of a short block in place. It is mdct_short in LAME.
//
// Parameters:
//   - v: the numbers of the part, which have a distance of 3.
func transformShort(v *[16]float32) {
	const (
		outer  = 1.907525191737280e-11
		inner  = 1.907525191737281e-11
		middle = 2.069978111953089e-11
		sine   = 0.86602540378443870761
	)
	w0, w1, w2 := shortWindow[0], shortWindow[1], shortWindow[2]
	s, c := float32(v[6]*w0)-v[15], float32(v[0]*w2)-v[9]
	c1, c2 := s+c, s-c
	s, c = float32(v[15]*w0)+v[6], float32(v[9]*w2)+v[0]
	s1, s2 := s+c, -s+c

	c = float32(float64(float32(v[3]*w1)-v[12]) * middle)
	s = float32(float64(float32(v[12]*w1)+v[3]) * middle)
	v[0] = float32(float64(float64(c1)*outer) + float64(c))
	v[15] = float32(float64(-float64(s1)*outer) + float64(s))

	c2 = float32(float64(float64(c2)*sine) * inner)
	s1 = float32(float64(float64(s1)*0.5*inner) + float64(s))
	v[3], v[6] = c2-s1, c2+s1
	c1 = float32(float64(float64(c1)*0.5*inner) - float64(c))
	s2 = float32(float64(float64(s2)*sine) * inner)
	v[9], v[12] = c1+s2, c1-s2
}

// transformLong calculates the MDCT of a long block after the window. It is mdct_long in LAME.
//
// Parameters:
//   - out: the function writes the lines here.
//   - in: the numbers after the window.
func transformLong(out, in *[bandLines]float32) {
	c := &cosines
	{
		c1, c3, c4 := in[17]-in[9], in[15]-in[11], in[14]-in[12]
		s5, s6, s7, s8 := in[0]+in[8], in[1]+in[7], in[2]+in[6], in[3]+in[5]
		sum := s5 + s7 - s8
		out[17] = sum - (s6 - in[4])
		st := float32(sum*c[7]) + (s6 - in[4])
		ct := float32((c1 - c3 - c4) * c[6])
		out[5], out[6] = ct+st, ct-st

		c2 := float32((in[16] - in[10]) * c[6])
		s6 = float32(s6*c[7]) + in[4]
		ct = float32(c1*c[0]) + c2 + float32(c3*c[1]) + float32(c4*c[2])
		st = float32(-s5*c[4]) + s6 - float32(s7*c[5]) + float32(s8*c[3])
		out[1], out[2] = ct+st, ct-st
		ct = float32(c1*c[1]) - c2 - float32(c3*c[2]) + float32(c4*c[0])
		st = float32(-s5*c[5]) + s6 - float32(s7*c[3]) + float32(s8*c[4])
		out[9], out[10] = ct+st, ct-st
		ct = float32(c1*c[2]) - c2 + float32(c3*c[0]) - float32(c4*c[1])
		st = float32(s5*c[3]) - s6 + float32(s7*c[4]) - float32(s8*c[5])
		out[13], out[14] = ct+st, ct-st
	}
	{
		s1, s3, s4 := in[8]-in[0], in[6]-in[2], in[5]-in[3]
		c5, c6, c7, c8 := in[17]+in[9], in[16]+in[10], in[15]+in[11], in[14]+in[12]
		sum := c5 + c7 + c8
		out[0] = sum + (c6 + in[13])
		ct := float32(sum*c[7]) - (c6 + in[13])
		st := float32((s1 - s3 + s4) * c[6])
		out[11], out[12] = ct+st, ct-st

		s2 := float32((in[7] - in[1]) * c[6])
		c6 = in[13] - float32(c6*c[7])
		ct = float32(c5*c[3]) - c6 + float32(c7*c[4]) + float32(c8*c[5])
		st = float32(s1*c[2]) + s2 + float32(s3*c[0]) + float32(s4*c[1])
		out[3], out[4] = ct+st, ct-st
		ct = float32(-c5*c[5]) + c6 - float32(c7*c[3]) - float32(c8*c[4])
		st = float32(s1*c[1]) + s2 - float32(s3*c[2]) - float32(s4*c[0])
		out[7], out[8] = ct+st, ct-st
		ct = float32(-c5*c[4]) + c6 - float32(c7*c[5]) - float32(c8*c[3])
		st = float32(s1*c[0]) - s2 + float32(s3*c[1]) - float32(s4*c[2])
		out[15], out[16] = ct+st, ct-st
	}
}

const (
	filterSize  = 512 // The number of samples in the window of the polyphase filter.
	filterStart = 286 // The distance between the first sample of the window and its center.
)

// polyphase calculates the output of the polyphase filter for a granule. The odd bands have the opposite sign in each second slot, as
// the MDCT needs it.
//
// Parameters:
//   - slots: the function writes the results here.
//   - samples: the samples. The first one is the start of the first window.
var polyphase = kernel.New(polyphasePlain)

// polyphasePlain is the plain version of [polyphase].
//
// Parameters: refer to polyphase.
func polyphasePlain(slots *[bandLines]slot, samples []float32) {
	for i := range slots {
		a := &slots[i]
		a.window((*[filterSize]float32)(samples[bandCount*i:]))
		a.transform()
		if i&1 != 0 {
			for j := 1; j < len(a); j += 2 {
				a[j] = -a[j]
			}
		}
	}
}

// window multiplies the samples with the window, and adds the products. It is the first part of window_subband in LAME.
//
// Parameters:
//   - x: the samples.
func (a *slot) window(x *[filterSize]float32) {
	for i := range bandWindow {
		w := &bandWindow[i]
		var s, t float32
		for j := range 8 {
			early, late := x[i+64*j], x[filterStart-i+224-64*j]
			s += float32(early * w[j])
			t += float32(late * w[j])
		}
		for j := range 8 {
			early, late := x[filterStart-i-256+64*j], x[i+480-64*j]
			s += float32(early * w[8+j])
			t -= float32(late * w[8+j])
		}
		s = float32(s * w[16])
		a[2*i] = t + s
		a[2*i+1] = w[17] * (t - s)
	}

	const center = filterStart - 15
	w := &middleWindow
	t, s := float32(x[center-16]*w[0]), float32(x[center-32]*w[8])
	for j := 1; j < 8; j++ {
		early, late := x[center-16-32*j], x[center-16+32*j]
		if j&1 != 0 {
			late = -late
		}
		t += float32((early + late) * w[j])
		if j < 4 {
			s += float32(x[center-32-64*j] * w[8+j])
		} else if j < 7 {
			s -= float32(x[center+32+64*(j-4)] * w[8+j])
		}
	}
	s -= x[center+224]
	u, v := s-t, s+t
	t = a[14]
	s = a[15] - t
	a[31], a[30], a[15], a[14] = v+t, u+s, u-s, v-t
}

// cross replaces two numbers with their sum and their difference. The function multiplies the difference with a factor.
//
// Parameters:
//   - i, j: the positions of the numbers.
//   - factor: the factor.
func (a *slot) cross(i, j int, factor float32) {
	a[i], a[j] = a[i]+a[j], (a[j]-a[i])*factor
}

// crossRoot is the same as cross with the factor sqrt(2). It uses more accuracy, as in LAME.
//
// Parameters:
//   - i, j: refer to cross.
//   - factor: sqrt(2) or -sqrt(2).
func (a *slot) crossRoot(i, j int, factor float64) {
	a[i], a[j] = a[i]+a[j], float32(float64(a[j]-a[i])*factor)
}

// chains contains the subtractions at the end of the transform. The first number of each pair changes.
var chains = [2][][2]uint8{
	{
		{19, 3}, {3, 2}, {11, 19}, {18, 3}, {27, 11}, {19, 18}, {10, 19}, {11, 10}, {26, 11}, {27, 26},
	},
	{
		{24, 16}, {20, 24}, {28, 20}, {25, 17}, {21, 25}, {29, 21},
		{17, 1}, {9, 17}, {25, 9}, {5, 25}, {21, 5}, {13, 21}, {29, 13},
		{1, 0}, {16, 1}, {17, 16}, {8, 17}, {9, 8}, {24, 9}, {25, 24}, {4, 25}, {5, 4},
		{20, 5}, {21, 20}, {12, 21}, {13, 12}, {28, 13}, {29, 28},
	},
}

// transform calculates a cosine transform. It is the second part of window_subband in LAME.
func (a *slot) transform() {
	// Each step is for the numbers with an even index and for those with an odd index.
	factor := func(row int) float32 { return bandWindow[row][17] }
	for i := range 2 {
		a.cross(i, 28+i, factor(13))
		a.cross(2+i, 26+i, factor(11))
		a.cross(4+i, 24+i, factor(9))
	}
	a.crossRoot(6, 22, math.Sqrt2)
	difference := a[23] - a[7]
	a[7] += a[23]
	a[23] = float32(float64(float64(difference)*math.Sqrt2) - float64(a[7]))
	a[7] -= a[6]
	a[22] -= a[7]
	a[23] -= a[22]
	for _, v := range [4][2]uint8{{31, 6}, {30, 7}, {15, 22}, {14, 23}} {
		a[v[0]], a[v[1]] = a[v[0]]+a[v[1]], a[v[0]]-a[v[1]]
	}

	for i := range 2 {
		a.cross(8+i, 20+i, factor(5))
		a.cross(10+i, 18+i, factor(3))
		a.cross(12+i, 16+i, factor(1))
		a.cross(20+i, 24+i, factor(3))
		a.cross(4+i, 8+i, -factor(3))
		a.cross(i, 12+i, -factor(11))
	}
	a.cross(16, 28, -factor(11))
	a.cross(17, 29, factor(11))
	for i := range 2 {
		a.crossRoot(2+i, 10+i, -math.Sqrt2)
		a.crossRoot(18+i, 26+i, math.Sqrt2)
		a[26+i] -= a[18+i]
	}
	for _, v := range chains[0] {
		a[v[0]] -= a[v[1]]
	}
	for _, v := range [8][2]uint8{{31, 2}, {30, 3}, {15, 18}, {14, 19}, {23, 10}, {22, 11}, {7, 26}, {6, 27}} {
		a[v[0]], a[v[1]] = a[v[0]]+a[v[1]], a[v[0]]-a[v[1]]
	}

	for i := range 2 {
		a.crossRoot(i, 4+i, -math.Sqrt2)
		a.crossRoot(16+i, 20+i, -math.Sqrt2)
		a.crossRoot(8+i, 12+i, math.Sqrt2)
		a[12+i] -= a[8+i]
	}
	a.crossRoot(25, 29, math.Sqrt2)
	a[29] -= a[25]
	difference = float32(float64(a[24]+a[28]) * -math.Sqrt2)
	a[24] -= a[28]
	a[28] = difference - a[24]
	for _, v := range chains[1] {
		a[v[0]] -= a[v[1]]
	}
	for i, j := range [16]uint8{31, 30, 0, 0, 27, 26, 0, 0, 23, 22, 0, 0, 19, 18} {
		if j != 0 {
			a[i], a[j] = a[i]+a[j], a[j]-a[i]
		}
	}
	for i, j := range [14]uint8{15, 14, 0, 0, 11, 10, 0, 0, 7, 6, 0, 0, 3, 2} {
		if j != 0 {
			a[16+i], a[j] = a[16+i]+a[j], a[j]-a[16+i]
		}
	}
}
