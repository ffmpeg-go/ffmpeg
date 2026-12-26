// Copyright (C) 2003 Epic Games (written by Jean-Marc Valin)
// Copyright (C) 2004-2006 Epic Games
//
// Redistribution and use in source and binary forms, with or without
// modification, are permitted provided that the following conditions are
// met:
//
// 1. Redistributions of source code must retain the above copyright notice,
// this list of conditions and the following disclaimer.
//
// 2. Redistributions in binary form must reproduce the above copyright
// notice, this list of conditions and the following disclaimer in the
// documentation and/or other materials provided with the distribution.
//
// 3. The name of the author may not be used to endorse or promote products
// derived from this software without specific prior written permission.
//
// THIS SOFTWARE IS PROVIDED BY THE AUTHOR ``AS IS'' AND ANY EXPRESS OR
// IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE IMPLIED WARRANTIES
// OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE ARE
// DISCLAIMED. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR ANY DIRECT,
// INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES
// (INCLUDING, BUT NOT LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR
// SERVICES; LOSS OF USE, DATA, OR PROFITS; OR BUSINESS INTERRUPTION)
// HOWEVER CAUSED AND ON ANY THEORY OF LIABILITY, WHETHER IN CONTRACT,
// STRICT LIABILITY, OR TORT (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN
// ANY WAY OUT OF THE USE OF THIS SOFTWARE, EVEN IF ADVISED OF THE
// POSSIBILITY OF SUCH DAMAGE.

// Ported to Go from libspeexdsp/preprocess.c in SpeexDSP 1.2.1.

package speex

// noiseMeter finds the level of the noise. A frequency contains only noise if its power is near the minimum of the last seconds.
//
// Refer to I. Cohen and B. Berdugo, "Speech enhancement for non-stationary noise environments", Signal Processing, 2001.
type noiseMeter struct {
	bank  *bank
	level []float32 // The power of the noise for the frequencies, and then for the bands.

	smooth  []float32 // The mean power of the frequencies.
	minimum []float32 // The minimum of the mean power in this period and the previous one.
	recent  []float32 // The minimum in this period.
	age     int       // The number of frames in this period.
}

// newNoiseMeter returns a meter.
//
// Parameters:
//   - b: the bands.
//   - n: the number of frequencies.
func newNoiseMeter(b *bank, n int) noiseMeter {
	return noiseMeter{
		bank: b, level: filled(n+bandCount, 1),
		smooth: make([]float32, n), minimum: make([]float32, n), recent: make([]float32, n),
	}
}

// filled returns a list with equal values.
//
// Parameters:
//   - n: the number of values.
//   - v: the value.
func filled(n int, v float32) []float32 {
	list := make([]float32, n)
	for i := range list {
		list[i] = v
	}
	return list
}

// update measures a frame.
//
// Parameters:
//   - power: the power of the frequencies, and then of the bands.
//   - count: the number of frames until now.
func (m *noiseMeter) update(power []float32, count int) {
	m.age++
	m.updateMinimum(power[:len(m.smooth)], count)

	rate := float32(max(.03, float64(1/float32(count))))
	level := m.level[:len(m.smooth)]
	for i, s := range m.smooth {
		if float32(.4*s) <= m.minimum[i] || power[i] < level[i] {
			level[i] = max(0, float32((1-rate)*level[i])+float32(rate*power[i]))
		}
	}
	m.bank.sum(level, m.level[len(level):])
}

// updateMinimum updates the mean power and its minimum.
//
// Parameters:
//   - power: the power of the frequencies.
//   - count: the number of frames until now.
func (m *noiseMeter) updateMinimum(power []float32, count int) {
	last := len(power) - 1
	for i := 1; i < last; i++ {
		m.smooth[i] = float32(.8*m.smooth[i]) + float32(.05*power[i-1]) + float32(.1*power[i]) + float32(.05*power[i+1])
	}
	m.smooth[0] = float32(.8*m.smooth[0]) + float32(.2*power[0])
	m.smooth[last] = float32(.8*m.smooth[last]) + float32(.2*power[last])

	period := 300
	switch {
	case count < 100:
		period = 15
	case count < 1000:
		period = 50
	case count < 10000:
		period = 150
	}
	if m.age > period {
		m.age = 0
		for i, s := range m.smooth {
			m.minimum[i], m.recent[i] = min(m.recent[i], s), s
		}
		return
	}
	for i, s := range m.smooth {
		m.minimum[i], m.recent[i] = min(m.minimum[i], s), min(m.recent[i], s)
	}
}
