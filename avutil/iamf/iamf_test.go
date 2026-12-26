// Tests of the IAMF parameters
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

package iamf

import (
	"reflect"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// TestPack changes parameters to side data and back.
func TestPack(t *testing.T) {
	fraction := func(n int) avutil.Rational { return avutil.Rational{Num: n, Den: 256} }
	for kind, values := range map[ParameterKind]Values{
		ParameterMixGain: &MixGain{
			Animation: AnimationBezier, Start: fraction(-1), End: fraction(2), Control: fraction(-3), ControlTime: fraction(4),
		},
		ParameterDemixing:  &Demixing{Mode: 6},
		ParameterReconGain: &ReconGain{5: {11: 9}},
	} {
		p := NewParameter(kind, 2)
		p.ID, p.Rate, p.Duration, p.ConstantDuration = 1, 2, 3, 4
		p.Blocks[1] = Block{Duration: 5, Values: values}
		data := p.Pack()
		if got, correct := Unpack(data); !correct || !reflect.DeepEqual(got, p) {
			t.Errorf("got %+v, want %+v", got, p)
		}
		for _, size := range []int{0, 10, len(data) - 1} {
			if _, correct := Unpack(data[:size]); correct {
				t.Errorf("there is no error for %d of %d bytes", size, len(data))
			}
		}
		data[28] = 9 // The type of the parameter.
		if _, correct := Unpack(data); correct {
			t.Error("there is no error for an unknown type")
		}
	}
}

// TestOptions gives texts to the parts of an audio element.
func TestOptions(t *testing.T) {
	l := NewLayer()
	o := avutil.NewOptions(map[string]string{"ch_layout": "5.1", "flags": "recon_gain", "output_gain": "-1.5", "output_gain_flags": "FL+FR"})
	l.SetOptions(o)
	if err := o.Err(); err != nil {
		t.Fatal(err)
	}
	if l.Layout.Channels != 6 || !l.ReconGain || l.OutputGain != (avutil.Rational{Num: -3, Den: 2}) || l.GainChannels != GainFL|GainFR {
		t.Errorf("got %+v", l)
	}
	for name, value := range map[string]string{
		"ch_layout": "nosuch", "output_gain": "1000", "output_gain_flags": "FC", "ambisonics_mode": "x", "nosuch": "1",
	} {
		o := avutil.NewOptions(map[string]string{name: value})
		NewLayer().SetOptions(o)
		if o.Err() == nil {
			t.Errorf("there is no error for %s=%s", name, value)
		}
	}
}
