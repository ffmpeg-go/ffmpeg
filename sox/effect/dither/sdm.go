// Sigma-Delta modulator
// Copyright (c) 2015 Mans Rullgard <mans@mansr.com>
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

// Ported to Go from src/sdm.c and src/sdm_x86.h in sox_ng 14.9.0.1. The calculations have the same order as the version of
// SoX for x86 processors.
//
// References:
//
// Derk Reefman, Erwin Janssen. 2002.
// "Signal processing for Direct Stream Digital: A tutorial for
// digital Sigma Delta modulation and 1-bit digital audio processing"
//
// P.J.A. Harpe. 2003.
// "Trellis-type Sigma Delta Modulators for Super Audio CD applications"
//
// Richard Schreier. 2000-2011.
// "Delta Sigma Toolbox"

package dither

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "sdm", Usage: "[-f filter] [-t order] [-n paths] [-l latency]", New: newSDM})
}

// maxOrder is the maximum number of values in the state of a filter.
const maxOrder = 8

// loop is the filter in the feedback of a modulator. It moves the noise to frequencies above the sound.
type loop struct {
	name string
	rate float64 // The minimum sample rate.
	a, g [maxOrder]float64
}

// loops has all filters.
var loops = [...]loop{
	{"clans-4", 256 * 44100, [maxOrder]float64{
		1.00323940832478e+00, 3.54975562370606e-01, 5.64754047673194e-02, 3.99067228430322e-03,
	}, [maxOrder]float64{
		1.74071110561285e-05, 0, 1.11672812199443e-04, 0,
	}},
	{"sdm-4", 256 * 44100, [maxOrder]float64{
		8.69746397840960e-01, 3.58080546314756e-01, 8.02654082306273e-02, 8.06528716282692e-03,
	}, [maxOrder]float64{
		1.74071110561285e-05, 0, 1.11672812199443e-04, 0,
	}},
	{"clans-5", 256 * 44100, [maxOrder]float64{
		1.10212073518628e+00, 4.33447134954244e-01, 7.17865111532609e-02, 4.48367825425951e-03, 8.60861641068938e-05,
	}, [maxOrder]float64{
		0, 4.36651951230006e-05, 0, 1.23660417994961e-04,
	}},
	{"sdm-5", 256 * 44100, [maxOrder]float64{
		8.07768375734983e-01, 3.16440095967511e-01, 7.38231738259889e-02, 1.01432044963374e-02, 6.46658652275506e-04,
	}, [maxOrder]float64{
		0, 4.36651951230006e-05, 0, 1.23660417994961e-04,
	}},
	{"clans-6", 256 * 44100, [maxOrder]float64{
		9.97000121097967e-01, 3.46002867430604e-01, 5.74352078895161e-02, 4.96197900435677e-03, 2.16319301330580e-04,
		3.45938007947910e-06,
	}, [maxOrder]float64{
		8.57500543083848e-06, 0, 6.58398680532347e-05, 0, 1.30939362595793e-04, 0,
	}},
	{"sdm-6", 256 * 44100, [maxOrder]float64{
		8.08851952379691e-01, 3.20414766828429e-01, 7.85858596284593e-02, 1.24781319607895e-02, 1.21202847406105e-03,
		5.51622876557856e-05,
	}, [maxOrder]float64{
		8.57500543083848e-06, 0, 6.58398680532347e-05, 0, 1.30939362595793e-04, 0,
	}},
	{"clans-7", 256 * 44100, [maxOrder]float64{
		1.10629931445134e+00, 4.22135693734657e-01, 7.54595882135669e-02, 7.07164815703843e-03, 3.53092575577382e-04,
		8.89662856104825e-06, 5.79674109824069e-08,
	}, [maxOrder]float64{
		0, 2.48046933669715e-05, 0, 8.28068362972358e-05, 0, 1.35653594733585e-04,
	}},
	{"sdm-7", 256 * 44100, [maxOrder]float64{
		7.82785077952658e-01, 3.01888671316811e-01, 7.36594376027782e-02, 1.22068270909817e-02, 1.36572694403914e-03,
		9.57806082134936e-05, 3.13239368043838e-06,
	}, [maxOrder]float64{
		0, 2.48046933669715e-05, 0, 8.28068362972358e-05, 0, 1.35653594733585e-04,
	}},
	{"clans-8", 256 * 44100, [maxOrder]float64{
		1.15188624720851e+00, 5.45054196257555e-01, 1.38703640845632e-01, 2.07076444822072e-02, 1.85506614417771e-03,
		9.63403135615390e-05, 2.69174565706992e-06, 2.22594461751768e-08,
	}, [maxOrder]float64{
		5.06749566262594e-06, 0, 4.15924517416912e-05, 0, 9.55783346944871e-05, 0, 1.38868728742641e-04, 0,
	}},
	{"sdm-8", 256 * 44100, [maxOrder]float64{
		7.42329617949054e-01, 2.72509195471757e-01, 6.41424039739473e-02, 1.05299412132258e-02, 1.23178223428228e-03,
		9.94985029720342e-05, 5.13169547054423e-06, 1.20466411041020e-07,
	}, [maxOrder]float64{
		5.06749566262594e-06, 0, 4.15924517416912e-05, 0, 9.55783346944871e-05, 0, 1.38868728742641e-04, 0,
	}},
	{"clans-4", 128 * 44100, [maxOrder]float64{
		1.19985242167687e+00, 5.39366678861047e-01, 1.07433710905069e-01, 7.85649993434925e-03,
	}, [maxOrder]float64{
		6.96272321944526e-05, 0, 4.46641365529834e-04, 0,
	}},
	{"sdm-4", 128 * 44100, [maxOrder]float64{
		8.69935494013007e-01, 3.57844753369190e-01, 8.00232187246903e-02, 7.95176796646842e-03,
	}, [maxOrder]float64{
		6.96272321944526e-05, 0, 4.46641365529834e-04, 0,
	}},
	{"clans-5", 128 * 44100, [maxOrder]float64{
		1.12849522129362e+00, 5.02128177800632e-01, 1.10084368682902e-01, 1.18635667860902e-02, 4.71059243536326e-04,
	}, [maxOrder]float64{
		0, 1.74653153894942e-04, 0, 4.94580504383930e-04,
	}},
	{"sdm-5", 128 * 44100, [maxOrder]float64{
		8.08016362125685e-01, 3.16129639744972e-01, 7.34835047943110e-02, 1.00377576971692e-02, 6.20309683440734e-04,
	}, [maxOrder]float64{
		0, 1.74653153894942e-04, 0, 4.94580504383930e-04,
	}},
	{"clans-6", 128 * 44100, [maxOrder]float64{
		1.13839804508630e+00, 5.16338264778321e-01, 1.20760874713903e-01, 1.53496744585395e-02, 1.00733946588732e-03,
		2.18223963130981e-05,
	}, [maxOrder]float64{
		3.42997276004814e-05, 0, 2.63342132660038e-04, 0, 5.23688869916463e-04, 0,
	}},
	{"sdm-6", 128 * 44100, [maxOrder]float64{
		8.09157514480151e-01, 3.20038611545599e-01, 7.81955723892726e-02, 1.23074728674017e-02, 1.18346416730106e-03,
		5.04301224894810e-05,
	}, [maxOrder]float64{
		3.42997276004814e-05, 0, 2.63342132660038e-04, 0, 5.23688869916463e-04, 0,
	}},
	{"clans-7", 128 * 44100, [maxOrder]float64{
		8.98180853333862e-01, 3.27985497323439e-01, 6.38803466871112e-02, 7.18262647412857e-03, 4.51845004995476e-04,
		1.49685651672331e-05, 4.22554681245302e-08,
	}, [maxOrder]float64{
		0, 9.92163123766340e-05, 0, 3.31199917300393e-04, 0, 5.42540771343282e-04,
	}},
	{"sdm-7", 128 * 44100, [maxOrder]float64{
		7.83148010097334e-01, 3.01437231238902e-01, 7.31891646224574e-02, 1.20314098366875e-02, 1.32077937193861e-03,
		9.11181979169687e-05, 2.59895240306562e-06,
	}, [maxOrder]float64{
		0, 9.92163123766340e-05, 0, 3.31199917300393e-04, 0, 5.42540771343282e-04,
	}},
	{"clans-8", 128 * 44100, [maxOrder]float64{
		1.04472698053970e+00, 4.62088167600438e-01, 1.13484722685479e-01, 1.68939738398161e-02, 1.55891676875336e-03,
		8.23864822188133e-05, 2.39690238375972e-06, -1.75063180618551e-09,
	}, [maxOrder]float64{
		2.02698799324546e-05, 0, 1.66362887238597e-04, 0, 3.82276797905696e-04, 0, 5.55397776875272e-04, 0,
	}},
	{"sdm-8", 128 * 44100, [maxOrder]float64{
		7.42763211426562e-01, 2.71983157679393e-01, 6.36389361390464e-02, 1.03289230528372e-02, 1.19045645863092e-03,
		9.25357160397986e-05, 4.64982367004083e-06, 8.14280266547840e-08,
	}, [maxOrder]float64{
		2.02698799324546e-05, 0, 1.66362887238597e-04, 0, 3.82276797905696e-04, 0, 5.55397776875272e-04, 0,
	}},
	{"clans-4", 64 * 44100, [maxOrder]float64{
		1.27879853057675e+00, 6.11303913722028e-01, 1.28497083869344e-01, 9.36669621421730e-03,
	}, [maxOrder]float64{
		2.78489536971958e-04, 0, 1.78576750808173e-03, 0,
	}},
	{"sdm-4", 64 * 44100, [maxOrder]float64{
		8.70691905361989e-01, 3.56902669565715e-01, 7.90540396115068e-02, 7.49922172520510e-03,
	}, [maxOrder]float64{
		2.78489536971958e-04, 0, 1.78576750808173e-03, 0,
	}},
	{"clans-5", 64 * 44100, [maxOrder]float64{
		1.09979653514762e+00, 4.81149952106030e-01, 1.03481231987752e-01, 1.07520561970131e-02, 3.08801118488355e-04,
	}, [maxOrder]float64{
		0, 6.98490600683106e-04, 0, 1.97734357803445e-03,
	}},
	{"sdm-5", 64 * 44100, [maxOrder]float64{
		8.09008352716413e-01, 3.14889441429587e-01, 7.21235639855639e-02, 9.61769014140330e-03, 5.16726747047100e-04,
	}, [maxOrder]float64{
		0, 6.98490600683106e-04, 0, 1.97734357803445e-03,
	}},
	{"clans-6", 64 * 44100, [maxOrder]float64{
		1.07903996429881e+00, 4.81889508657128e-01, 1.12960470418260e-01, 1.41786764681378e-02, 8.90696638761455e-04,
		3.12209321540191e-06,
	}, [maxOrder]float64{
		1.37194204516672e-04, 0, 1.05309113432481e-03, 0, 2.09365847953595e-03, 0,
	}},
	{"sdm-6", 64 * 44100, [maxOrder]float64{
		8.10379824203071e-01, 3.18536209193388e-01, 7.66325098232035e-02, 1.16280270347611e-02, 1.07113013239551e-03,
		3.23564051386283e-05,
	}, [maxOrder]float64{
		1.37194204516672e-04, 0, 1.05309113432481e-03, 0, 2.09365847953595e-03, 0,
	}},
	{"clans-7", 64 * 44100, [maxOrder]float64{
		1.30828743581024e+00, 6.14252690035661e-01, 1.30284958810903e-01, 1.31280998331490e-02, 4.80497172614556e-04,
		1.28747977598542e-07, -1.01500259908072e-06,
	}, [maxOrder]float64{
		0, 3.96825873999969e-04, 0, 1.32436089566069e-03, 0, 2.16898568341885e-03,
	}},
	{"sdm-7", 64 * 44100, [maxOrder]float64{
		7.84599817960974e-01, 2.99634346028983e-01, 7.13049276218066e-02, 1.13334107086916e-02, 1.14497642818158e-03,
		7.33018502803093e-05, 6.80633400002018e-07,
	}, [maxOrder]float64{
		0, 3.96825873999969e-04, 0, 1.32436089566069e-03, 0, 2.16898568341885e-03,
	}},
	{"clans-8", 64 * 44100, [maxOrder]float64{
		1.18730059129261e+00, 5.66733317291325e-01, 1.40117339676942e-01, 1.87599862200771e-02, 1.27685506908071e-03,
		8.76397405988154e-06, -1.90294986721073e-06, -7.39020160622772e-08,
	}, [maxOrder]float64{
		8.10778762576884e-05, 0, 6.65340842513387e-04, 0, 1.52852264942192e-03, 0, 2.22035724073886e-03, 0,
	}},
	{"sdm-8", 64 * 44100, [maxOrder]float64{
		7.44453769826547e-01, 2.69850507860307e-01, 6.16093616071757e-02, 9.52771711245796e-03, 1.02903114196526e-03,
		6.63758229311911e-05, 2.91124056073927e-06, -4.29323230577427e-08,
	}, [maxOrder]float64{
		8.10778762576884e-05, 0, 6.65340842513387e-04, 0, 1.52852264942192e-03, 0, 2.22035724073886e-03, 0,
	}},
}

// sdm is the effect "sdm". It changes the sound to samples with one bit at a high rate.
type sdm struct {
	filter  string // Empty for the first filter that is possible for the rate.
	order   int    // The number of the last bits that make two paths different. Zero is a modulator without a search.
	paths   int
	latency int
}

// newSDM makes the effect "sdm".
func newSDM(args []string) (effect.Effect, error) {
	a := effect.Arguments{List: args}
	s := &sdm{paths: 8, latency: 1024}
	for {
		option, value := a.Option("f:t:n:l:")
		switch option {
		case 0:
			return s, a.Finish()
		case 'f':
			s.filter = value
		case 't':
			s.order = int(a.Limited("order", value, 3, 32))
		case 'n':
			s.paths = int(a.Limited("number of paths", value, 4, 32))
		case 'l':
			s.latency = int(a.Limited("latency", value, 100, 2048))
		}
	}
}

// Start implements [effect.Effect].
func (s *sdm) Start(c *effect.Context) ([]effect.Processor, error) {
	c.Out.Precision = 1
	return s.start(c)
}

// start makes the processors. It does not change the output signal.
//
// Parameters:
//   - c: the context.
func (s *sdm) start(c *effect.Context) ([]effect.Processor, error) {
	var filter *loop
	for i := range loops {
		if l := &loops[i]; (s.filter == "" || s.filter == l.name) && l.rate <= c.In.Rate {
			filter = l
			break
		}
	}
	if filter == nil {
		return nil, errors.New("there is no such filter for this sample rate. The rate must be 2822400 Hz or more")
	}
	return effect.PerChannel(c, func(int) effect.Processor {
		if s.order == 0 {
			return &modulator{loop: filter}
		}
		return newTrellis(filter, s, c)
	}), nil
}

// level changes a sample to the input of the filter.
//
// Parameters:
//   - sample: the sample.
func level(sample int32) float64 { return float64(float64(sample) * (.5 / effect.MaxSample)) }

// integrate calculates the next state of the filter.
//
// Parameters:
//   - s: the last state.
//   - d: gets the state.
//   - x: the input.
func (l *loop) integrate(s, d *[maxOrder]float64, x float64) {
	before := x
	for i := range maxOrder - 1 {
		d[i] = s[i] + before - float64(l.g[i]*s[i+1])
		before = s[i]
	}
	d[maxOrder-1] = s[maxOrder-1] + before
}

// modulator is the simple method. Each output sample depends only on the state.
type modulator struct {
	*loop
	state [maxOrder]float64
	last  float64 // The last output, 1 or -1.
}

// Flow implements [effect.Processor].
func (m *modulator) Flow(in, out []int32) (int, int, error) {
	n := min(len(in), len(out))
	for i, v := range in[:n] {
		x := level(v)
		var d [maxOrder]float64
		m.integrate(&m.state, &d, x-m.last)
		m.state = d
		a := &m.a
		even := float64(d[0]*a[0]) + float64(d[4]*a[4]) + (float64(d[2]*a[2]) + float64(d[6]*a[6]))
		odd := float64(d[1]*a[1]) + float64(d[5]*a[5]) + (float64(d[3]*a[3]) + float64(d[7]*a[7]))
		out[i], m.last = effect.MaxSample, 1
		if math.Signbit(x + (even + odd)) {
			out[i], m.last = -effect.MaxSample, -1
		}
	}
	return n, n, nil
}

// path is one possible output with its error.
type path struct {
	state   [maxOrder]float64
	cost    float64
	bits    uint32 // The last output bits.
	next    byte   // The oldest bit in the history, which is the subsequent output.
	history int    // The number of the history.
	kept    bool   // A subsequent path uses the history.
	parent  *path
	link    *path // The next path in the same list of the hash table.
}

// hashSize is the number of lists in the table that finds equal paths.
const hashSize = 128

// trellis is the method that examines more than one path. It writes a bit only when the paths for the subsequent samples
// are known.
type trellis struct {
	*loop
	context *effect.Context
	mask    uint32 // The bits that make two paths different.
	limit   int    // The maximum number of paths.

	current, new []path  // The new paths of the last sample, and those of the sample before it.
	best         []*path // The paths that remain, in the order of their errors.
	last         []*path // The space for the list before it.
	hash         [hashSize]*path

	histories [][]byte // The output bits of the paths. Each list is a ring.
	free      []int    // The numbers of the histories that no path uses.
	place     int      // The place of the subsequent bit in the histories.

	pending  int // The number of input samples that have no output, but not more than the latency.
	draining bool
	failures int
}

// newTrellis makes the modulator.
//
// Parameters:
//   - filter: the filter.
//   - s: the arguments.
//   - c: the context.
func newTrellis(filter *loop, s *sdm, c *effect.Context) *trellis {
	t := &trellis{
		loop: filter, context: c, mask: math.MaxUint32 >> (32 - s.order), limit: s.paths,
		current: make([]path, 2*s.paths), new: make([]path, 2*s.paths),
		best: make([]*path, 1, s.paths+1), last: make([]*path, 0, s.paths+1), histories: make([][]byte, 2*s.paths),
	}
	for i := range t.histories {
		t.histories[i] = make([]byte, s.latency)
		t.free = append(t.free, i)
	}
	t.best[0] = &t.current[0]
	t.best[0].history = t.takeHistory()
	return t
}

// takeHistory returns the number of a history that is free.
func (t *trellis) takeHistory() int {
	last := len(t.free) - 1
	n := t.free[last]
	t.free = t.free[:last]
	return n
}

// extend makes the two paths that can follow a path.
//
// Parameters:
//   - from: the path.
//   - to: the new paths, for the bits 0 and 1.
//   - x: the input.
func (t *trellis) extend(from *path, to []path, x float64) {
	zero, one := &to[0], &to[1]
	t.integrate(&from.state, &zero.state, x)
	one.state = zero.state
	zero.state[0]++
	one.state[0]--

	s, a := &zero.state, &t.a
	even := float64(s[2]*a[2]) + float64(s[4]*a[4]) + float64(s[6]*a[6])
	odd := float64(s[1]*a[1]) + (float64(s[3]*a[3]) + float64(s[5]*a[5]) + float64(s[7]*a[7]))
	for i, p := range [...]*path{zero, one} {
		v := float64(p.state[0]*a[0]) + even + odd + x
		p.cost = float64(v*v) + from.cost
		p.bits = (from.bits<<1 | uint32(i)) & t.mask
		p.history, p.next, p.parent = from.history, from.next, from
	}
}

// find returns the path in the hash table that has the same last bits. If there is none, it adds the path.
//
// Parameters:
//   - p: the path.
func (t *trellis) find(p *path) *path {
	list := &t.hash[p.bits%hashSize]
	for other := *list; other != nil; other = other.link {
		if other.bits == p.bits {
			return other
		}
	}
	p.link = *list
	*list = p
	return nil
}

// choose puts the new paths with the smallest errors in a list. The paths must have the same next output, and of two paths
// with the same last bits, only the better one remains.
//
// Parameters:
//   - paths: the new paths.
//   - best: the space for the list.
func (t *trellis) choose(paths []path, best []*path) []*path {
	first := &paths[0]
	for i := range paths {
		p := &paths[i]
		t.hash[p.bits%hashSize] = nil
		if p.cost < first.cost {
			first = p
		}
	}
	for i := range paths {
		p := &paths[i]
		if p.next != first.next || len(best) == t.limit && best[len(best)-1].cost <= p.cost {
			continue
		}
		same := t.find(p)
		if same == nil {
			best = append(best, p)
			j := len(best) - 1
			for ; j > 0 && best[j-1].cost > p.cost; j-- {
				best[j] = best[j-1]
			}
			best[j] = p
			best = best[:min(len(best), t.limit)]
			continue
		}
		if same.cost <= p.cost {
			continue
		}
		// Put the path at its place, and move the other ones until the place of the worse path.
		j := 0
		for j < len(best) && p.cost > best[j].cost {
			j++
		}
		moved := p
		for ; j < len(best); j++ {
			moved, best[j] = best[j], moved
			if moved == same {
				break
			}
		}
	}
	return best
}

// next adds an input sample and returns the output for the sample at the end of the latency.
//
// Parameters:
//   - x: the input.
func (t *trellis) next(x float64) int32 {
	oldest := t.place + 1
	if oldest == len(t.histories[0]) {
		oldest = 0
	}
	paths := t.new[:2*len(t.best)]
	for i, p := range t.best {
		t.extend(p, paths[2*i:][:2], x)
		p.next = t.histories[p.history][oldest]
		p.kept = false
	}
	best := t.choose(paths, t.last[:0])
	cost, output := best[0].cost, best[0].next
	for _, p := range best {
		if p.parent.kept {
			n := t.takeHistory()
			copy(t.histories[n], t.histories[p.history])
			p.history = n
		}
		p.parent.kept = true
		p.cost -= cost
		p.next = p.parent.next
		t.histories[p.history][t.place] = byte(p.bits & 1)
	}
	for _, p := range t.best {
		if !p.kept {
			t.free = append(t.free, p.history)
		}
	}
	if len(best) < len(t.best) {
		t.failures++
	}
	t.best, t.last = best, t.best
	t.current, t.new = t.new, t.current
	t.place = oldest
	if output != 0 {
		return effect.MaxSample
	}
	return -effect.MaxSample
}

// Flow implements [effect.Processor].
func (t *trellis) Flow(in, out []int32) (int, int, error) {
	n := min(len(in), len(out))
	written := 0
	for _, v := range in[:n] {
		output := t.next(level(v))
		if t.pending < len(t.histories[0]) {
			t.pending++
			continue
		}
		out[written] = output
		written++
	}
	return n, written, nil
}

// Drain implements [effect.Drainer].
func (t *trellis) Drain(out []int32) (int, error) {
	if !t.draining {
		t.draining = true
		for range len(t.histories[0]) - t.pending {
			t.next(0)
		}
	}
	n := min(t.pending, len(out))
	t.pending -= n
	for i := range out[:n] {
		out[i] = t.next(0)
	}
	return n, nil
}

// Stop implements [effect.Stopper].
func (t *trellis) Stop() error {
	if t.failures > 0 {
		t.context.Warn("the paths did not converge %d times", t.failures)
	}
	return nil
}
