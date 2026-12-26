// Speed limit for an input file
// Copyright (c) 2000-2003 Fabrice Bellard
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

// Ported to Go from fftools/ffmpeg_demux.c in FFmpeg 9.1.

package ffmpeg

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
)

// largestLag is the delay, in microseconds, after which the program reads faster to correct it.
const largestLag = 300_000

// readRate limits the speed at which the program reads a file, for a live output. A rate of 1 is the usual speed of the
// file. The times are in microseconds.
type readRate struct {
	rate    float64
	burst   int64   // The part at the start that has no limit.
	catchUp float64 // The rate after a delay.

	start          time.Time // The start of the first operation.
	lag            int64     // The delay when the program last changed to the higher rate. It is zero at the usual rate.
	resumed        time.Time
	resumeProgress int64
}

// newReadRate reads the options of a file. The result is nil if there is no limit.
//
// Parameters:
//   - o: the options.
//   - warn: shows a warning.
func newReadRate(o *fileOptions, warn func(string)) (*readRate, error) {
	rate := o.number("readrate", 0)
	if rate < 0 {
		return nil, fmt.Errorf("option -readrate is %.3f; it must be non-negative", rate)
	}
	if o.flag("re", false) {
		if rate != 0 {
			warn(fmt.Sprintf("Both -readrate and -re set. Using -readrate %.3f.", rate))
		} else {
			rate = 1
		}
	}
	burst, catchUp := o.number("readrate_initial_burst", 0), o.number("readrate_catchup", 0)
	if rate == 0 {
		for name, value := range map[string]float64{"readrate_initial_burst": burst, "readrate_catchup": catchUp} {
			if value != 0 {
				warn(fmt.Sprintf("Option -%s ignored since neither -readrate nor -re were given", name))
			}
		}
		return nil, nil
	}
	if burst == 0 {
		burst = 0.5
	}
	if burst < 0 {
		return nil, fmt.Errorf("option -readrate_initial_burst is %.3f; it must be non-negative", burst)
	}
	if catchUp == 0 {
		catchUp = rate * 1.05
	}
	if catchUp < rate {
		return nil, fmt.Errorf("option -readrate_catchup is %.3f; it must be at least equal to %.3f", catchUp, rate)
	}
	return &readRate{rate: rate, burst: int64(burst * 1e6), catchUp: catchUp}, nil
}

// delay returns the time to wait before the program uses the next packet.
//
// Parameters:
//   - progress: the time of the packet from the start of the file.
//   - now: the current time.
func (r *readRate) delay(progress int64, now time.Time) time.Duration {
	if progress <= r.burst {
		return 0
	}
	limit := r.burst + int64(float64(now.Sub(r.start).Microseconds())*r.rate)
	lag := max(limit-progress, 0)
	if lag > r.lag+largestLag {
		r.lag, r.resumed, r.resumeProgress = lag, now, progress
	}
	if lag == 0 {
		r.lag = 0
	}
	if r.lag > 0 {
		limit = r.resumeProgress + int64(float64(now.Sub(r.resumed).Microseconds())*r.catchUp)
	}
	return time.Duration(max(progress-limit, 0)) * time.Microsecond
}

// waitForRate waits until the program can use the next packet. The stream that is the most behind controls the speed.
func (f *inputFile) waitForRate() {
	if f.rate == nil {
		return
	}
	start, c := int64(math.MinInt64), f.conversion
	if c.command.flag("copyts", false) {
		if start = orZero(f.start); !c.command.flag("start_at_zero", false) {
			start += orZero(f.begin)
		}
	}
	progress := int64(math.MaxInt64)
	for _, s := range f.streams {
		if s.firstDTS != avutil.NoTimestamp && s.discard != avcodec.DiscardAll && s.needed() {
			progress = min(progress, s.dts-max(s.firstDTS, start))
		}
	}
	if progress == math.MaxInt64 {
		return
	}
	lag := f.rate.lag
	delay := f.rate.delay(progress, time.Now())
	if f.rate.lag > lag {
		c.log.Print(cmdutil.LogWarning, "%s: resumed reading with rate %.3f after a lag of %.3fs", f.options.path, f.rate.catchUp, float64(f.rate.lag)/1e6)
	}
	sleep(c.context, delay)
}

// sleep waits.
//
// Parameters:
//   - ctx: the context that stops the wait.
//   - delay: the time to wait.
func sleep(ctx context.Context, delay time.Duration) {
	if delay <= 0 {
		return
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}
