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

package swscale

import (
	"fmt"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// BenchmarkScale measures one worker with frames of 1920x1080 pixels.
func BenchmarkScale(b *testing.B) {
	for _, c := range []struct {
		from, to      string
		width, height int
		flags         Flags
	}{
		{"yuv420p", "yuv420p", 1280, 720, Bicubic},
		{"yuv420p", "yuv420p", 1280, 720, Bilinear},
		{"yuv420p", "yuv420p", 3840, 2160, Bicubic},
		{"yuv420p", "yuv420p", 1280, 720, Lanczos},
		{"yuv420p", "rgba", 1280, 720, Bicubic},
		{"rgba", "yuv420p", 1280, 720, Bicubic},
		{"yuv420p10le", "yuv420p10le", 1280, 720, Bicubic},
		{"yuv420p", "rgba", 1920, 1080, Bicubic},
		{"yuv420p", "rgba", 1920, 1080, Bicubic | AccurateRounding},
		{"yuv420p", "rgb565le", 1920, 1080, Bicubic},
		{"rgba", "yuv420p", 1920, 1080, Bicubic},
		{"rgb24", "bgra", 1920, 1080, Bicubic},
		{"yuv420p10le", "yuv420p", 1920, 1080, Bicubic},
		{"yuv420p", "yuv420p10le", 1920, 1080, Bicubic},
		{"yuv420p", "nv12", 1920, 1080, Bicubic},
		{"gbrp", "rgb24", 1920, 1080, Bicubic},
	} {
		b.Run(fmt.Sprintf("%s-%s/%dx%d/%x", c.from, c.to, c.width, c.height, int(c.flags)), func(b *testing.B) {
			from, _ := avutil.ParsePixelFormat(c.from)
			to, _ := avutil.ParsePixelFormat(c.to)
			src, dst := newFrame(b, from, 1920, 1080), newFrame(b, to, c.width, c.height)
			for _, plane := range src.Data {
				for i := range plane {
					plane[i] = byte(i * 7 / 5 & 3)
				}
			}
			options := DefaultOptions()
			options.Flags, options.Threads = c.flags, 1
			scaler := New(options)
			b.SetBytes(int64(c.width * c.height))
			for b.Loop() {
				if err := scaler.Scale(dst, src); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
