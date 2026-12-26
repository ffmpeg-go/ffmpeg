// Tests of gain maps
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

package avcodec

import "testing"

// TestGainMap writes the parameters of gain maps and reads them, and makes sure that the parser finds errors.
func TestGainMap(t *testing.T) {
	number := func(num, den int32) SideRational { return SideRational{Num: num, Den: den} }
	channel := GainMapChannel{number(-3, 4), number(5, 2), number(1, 1), number(1, 64), number(1, 64)}
	other := channel
	other.Gamma = number(2, 3)
	for _, want := range []GainMap{
		{BaseColors: 1, BaseRoom: number(0, 1), AlternateRoom: number(5, 2), ChannelCount: 1, Channels: [3]GainMapChannel{channel, channel, channel}},
		{BaseRoom: number(1, 1), AlternateRoom: number(0, 1), ChannelCount: 3, Channels: [3]GainMapChannel{channel, other, channel}},
	} {
		data, err := want.Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := ParseGainMap(data); err != nil || got != want {
			t.Errorf("got %+v, %v, want %+v", got, err, want)
		}
		for size := range data {
			if _, err := ParseGainMap(data[:size]); err == nil {
				t.Errorf("no error for %d of %d bytes", size, len(data))
			}
		}
	}
	other.Min = number(4, 1)
	if _, err := (&GainMap{ChannelCount: 1, Channels: [3]GainMapChannel{other}}).Append(nil); err == nil {
		t.Error("no error for a minimum that is larger than the maximum")
	}
}
