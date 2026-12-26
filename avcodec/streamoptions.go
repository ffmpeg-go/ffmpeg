// Options that change the parameters of a stream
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

// Ported to Go from libavcodec/options_table.h in FFmpeg 9.1.

package avcodec

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// StreamOptions contains the names of the options that [Parameters.Apply] uses.
var StreamOptions = []string{
	"b", "profile", "level", "frame_size", "sar", "color_primaries", "color_trc", "colorspace", "color_range",
	"chroma_sample_location", "alpha_mode", "field_order",
}

// colorAliases gives the usual name for each name that only the options accept.
var colorAliases = map[string]string{
	"unspecified": "unknown", "gamma22": "bt470m", "gamma28": "bt470bg", "smpte428_1": "smpte428", "log": "log100",
	"log_sqrt": "log316", "iec61966_2_4": "iec61966-2-4", "bt1361": "bt1361e", "iec61966_2_1": "iec61966-2-1",
	"bt2020_10bit": "bt2020-10", "bt2020_12bit": "bt2020-12", "rgb": "gbr", "ycocg": "ycgco", "bt2020_ncl": "bt2020nc",
	"bt2020_cl": "bt2020c", "mpeg": "tv", "limited": "tv", "jpeg": "pc", "full": "pc",
}

// colorOption reads an option with a color property. The value stays the same if the option is not given.
//
// Parameters:
//   - options: the set of options.
//   - name: the name of the option.
//   - value: the present value.
//   - parse: the function that finds the value for its usual name.
func colorOption[T any](options *avutil.Options, name string, value *T, parse func(string) (T, error)) {
	*value = avutil.Option(options, name, *value, func(s string) (T, error) {
		v, err := parse(s)
		if alias, found := colorAliases[s]; err != nil && found {
			return parse(alias)
		}
		return v, err
	})
}

// Apply changes the parameters to the values of options. It is for programs that copy a stream and correct its description.
//
// Parameters:
//   - options: the options. Refer to [StreamOptions] for their names.
func (p *Parameters) Apply(options *avutil.Options) {
	p.BitRate = int64(options.Int("b", int(p.BitRate), 0, math.MaxInt64))
	for name, value := range map[string]*Grade{"profile": &p.Profile, "level": &p.Level} {
		const unknown = -99
		if number := avutil.Choice(options, name, value.Or(unknown), map[string]int{"unknown": unknown}); number != unknown {
			*value = KnownGrade(number)
		} else {
			*value = Grade{}
		}
	}
	p.FrameSize = options.Int("frame_size", p.FrameSize, 0, math.MaxInt32)
	p.SampleAspect = avutil.Option(options, "sar", p.SampleAspect, avutil.ParseRational)
	colorOption(options, "color_primaries", &p.Color.Primaries, avutil.ParseColorPrimaries)
	colorOption(options, "color_trc", &p.Color.Transfer, avutil.ParseColorTransfer)
	colorOption(options, "colorspace", &p.Color.Space, avutil.ParseColorSpace)
	colorOption(options, "color_range", &p.Color.Range, avutil.ParseColorRange)
	colorOption(options, "chroma_sample_location", &p.Color.Location, avutil.ParseChromaLocation)
	colorOption(options, "alpha_mode", &p.Color.Alpha, avutil.ParseAlphaMode)
	p.FieldOrder = avutil.Choice(options, "field_order", p.FieldOrder, map[string]FieldOrder{
		"progressive": FieldProgressive, "tt": FieldTopTop, "bb": FieldBottomBottom, "tb": FieldTopBottom, "bt": FieldBottomTop,
	})
}
