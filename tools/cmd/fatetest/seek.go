// Copyright (c) 2003 Fabrice Bellard
// Copyright (c) 2007 Michael Niedermayer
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

// Ported to Go from libavformat/tests/seek.c in FFmpeg 9.1.

package main

import (
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// seekTest is the state of the function testSeeks.
type seekTest struct {
	in     *avformat.Input
	frames int // The number of packets to read after each seek.
}

// testSeeks goes to many times in a file, and shows the packets there.
//
// Parameters:
//   - args: the name of the file, and options with their values.
func testSeeks(args []string) error {
	if len(args)%2 != 1 {
		return errors.New("give a file, and a value for each option")
	}
	// These options are for the test. All other options are for the demuxer.
	numbers := map[string]int64{
		"seekforw": avutil.NoTimestamp, "seekback": avutil.NoTimestamp, "seekmin": avutil.NoTimestamp,
		"stream_id": -1, "frames": 1, "duration": 4, "fastseek": 0,
	}
	options := avformat.InputOptions{Private: map[string]string{}, Hints: map[string]string{"ch_layout": "mono", "sample_rate": "22050"}}
	for i := 1; i < len(args); i += 2 {
		name := strings.TrimPrefix(args[i], "-")
		if _, found := numbers[name]; !found {
			options.Private[name] = args[i+1]
			continue
		}
		v, err := strconv.ParseInt(args[i+1], 10, 32)
		if err != nil {
			return err
		}
		numbers[name] = v
	}
	if numbers["fastseek"] != 0 {
		options.Private["fflags"] = "+fastseek"
	}
	in, err := avformat.OpenInput(args[0], options)
	if err != nil {
		return err
	}
	defer in.Close()
	t := &seekTest{in, int(numbers["frames"])}

	stream := int(numbers["stream_id"])
	if time := numbers["seekforw"]; time != avutil.NoTimestamp {
		low := numbers["seekmin"]
		if low == avutil.NoTimestamp {
			low = time
		}
		_ = t.seek(stream, low, time, math.MaxInt64)
	} else if time := numbers["seekback"]; time != avutil.NoTimestamp {
		_ = t.seek(stream, math.MinInt64, time, time)
	}
	for i := int64(0); ; i++ {
		if err == nil {
			err = t.showPackets()
		}
		if i > 25 {
			return nil
		}
		const second = 1_000_000
		stream := int(i>>1)%(len(in.Streams)+1) - 1
		time, base := i*19362894167%(numbers["duration"]*second)-second, avutil.Microseconds
		if stream >= 0 {
			base = in.Streams[stream].TimeBase
			time = avutil.RescaleTime(time, avutil.Microseconds, base)
		}
		if i%2 != 0 {
			err = t.seek(stream, math.MinInt64, time, time)
		} else {
			err = t.seek(stream, time, time, math.MaxInt64)
		}
		fmt.Printf("ret:%-10s st:%2d flags:%d  ts:%s\n", result(err), stream, i%2, showTime(time, base))
	}
}

// seek goes to a time in a range.
//
// Parameters:
//   - stream: the number of the stream, or -1.
//   - low, time, high: refer to [avformat.Input.SeekRange].
func (t *seekTest) seek(stream int, low, time, high int64) error {
	var s *avformat.Stream
	if stream >= 0 {
		s = t.in.Streams[stream]
	}
	return t.in.SeekRange(s, low, time, high, 0)
}

// showPackets reads and shows the next packets. The result is the error of the last one.
func (t *seekTest) showPackets() (err error) {
	for range t.frames {
		var p avcodec.Packet
		if err = t.in.ReadPacket(&p); err != nil {
			fmt.Printf("ret:%s\n", result(err))
			continue
		}
		base := t.in.Streams[p.Stream].TimeBase
		fmt.Printf("ret:%-10s st:%2d flags:%d dts:%s pts:%s pos:%7d size:%6d", result(nil), p.Stream, flags(&p),
			showTime(p.DTS, base), showTime(p.PTS, base), p.Position, len(p.Data))
		if p.SkipStart != 0 || p.SkipEnd != 0 {
			fmt.Printf(" skip:%d discard:%d", p.SkipStart, p.SkipEnd)
		}
		fmt.Println()
		p.Release()
	}
	return err
}

// flags returns the flags of a packet as a number of the C version.
//
// Parameters:
//   - p: the packet.
func flags(p *avcodec.Packet) (sum int) {
	for bit, set := range []bool{p.Key, p.Corrupt, p.Discard} {
		if set {
			sum |= 1 << bit
		}
	}
	return sum
}

// result returns the name of an error, as in the C version.
//
// Parameters:
//   - err: the error.
func result(err error) string {
	switch {
	case err == nil:
		return " 0"
	case errors.Is(err, io.EOF):
		return "-EOF"
	case errors.Is(err, avutil.ErrInvalidData):
		return "-1094995529"
	}
	return "-1"
}

// showTime returns the text for a time in seconds.
//
// Parameters:
//   - time: the time.
//   - base: its unit.
func showTime(time int64, base avutil.Rational) string {
	if time == avutil.NoTimestamp {
		return " NOPTS   "
	}
	sign, microseconds := ' ', avutil.RescaleTime(time, base, avutil.Microseconds)
	if microseconds < 0 {
		sign, microseconds = '-', -microseconds
	}
	return fmt.Sprintf("%c%d.%06d", sign, microseconds/1_000_000, microseconds%1_000_000)
}
