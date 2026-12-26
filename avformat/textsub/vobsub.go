// VobSub files
// Copyright (c) 2000, 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavformat/mpeg.c in FFmpeg 9.1.

package textsub

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/mpegps"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

const (
	vobSubMark        = "# VobSub index file,"
	vobSubLongestLine = 2047
	vobSubMostStreams = 32
	vobSubDataOption  = "sub_name" // The name of the option for the address of the file with the images.
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "vobsub", LongName: "VobSub subtitle format", Extensions: []string{"idx"}, Options: []string{vobSubDataOption},
		},
		Probe: func(start []byte) int {
			if strings.HasPrefix(string(start[:min(len(start), len(vobSubMark))]), vobSubMark) {
				return avformat.ProbeScoreMax
			}
			return 0
		},
		ShowCodes: true, Open: openVobSub,
	})
}

// vobSub is the demuxer for a pair of files. The index has the times of the subtitles and their positions in the other file, which
// is an MPEG program stream.
type vobSub struct {
	in       *avformat.Input
	queues   []*queue // One queue for each stream.
	resource avformat.Resource
	data     *avformat.Reader
	packets  *mpegps.PacketReader

	// These fields are for the index.
	code     int    // The number of the present stream in the file, or -1.
	language string // The language of the present stream.
	title    string
	delay    int64 // The number of milliseconds to add to the times.
	header   []byte
	isInList bool // The header of the file ended.
	usual    int  // The position of the usual stream.
}

// openVobSub implements [openFunc].
func openVobSub(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	address := options.String(vobSubDataOption, "")
	if address == "" {
		const extension = ".idx"
		start := len(in.Address) - len(extension)
		if start < 0 || in.Address[start] != '.' {
			return nil, fmt.Errorf("the address %q has no extension, thus the name of the other file is not known: %w",
				in.Address, avutil.ErrInvalidData)
		}
		if address = in.Address[:start] + ".sub"; in.Address[start+1:] == "IDX" {
			address = in.Address[:start] + ".SUB"
		}
	}
	resource, err := in.Access.Open(address)
	if err != nil {
		return nil, fmt.Errorf("unable to open %s as MPEG subtitles: %w", address, err)
	}
	reader := avformat.NewReader(resource)
	d := &vobSub{in: in, resource: resource, data: reader, packets: mpegps.NewPacketReader(reader, in.Warn), code: -1}
	if err := d.readIndex(); err != nil {
		resource.Close()
		return nil, err
	}
	return d, nil
}

// readIndex reads the index.
func (d *vobSub) readIndex() error {
	for _, line := range lines(d.in.Reader, vobSubLongestLine) {
		text, _, _ := strings.Cut(string(trimBreak(line)), "\r")
		if err := d.readLine(text); err != nil {
			return err
		}
	}
	for i, s := range d.in.Streams {
		if s.Extradata = d.header; i == d.usual {
			s.Disposition |= avformat.DispositionDefault
		}
		d.queues[i].sort(func(a, b avcodec.Packet) int {
			return cmp.Or(cmp.Compare(a.Position, b.Position), cmp.Compare(a.PTS, b.PTS))
		})
	}
	return nil
}

// readLine reads a line of the index.
//
// Parameters:
//   - line: the line without its line break.
func (d *vobSub) readLine(line string) error {
	key, value, _ := strings.Cut(line, ":")
	if len(key) == len(line) {
		key = "" // The line has no colon.
	}
	switch key {
	case "id":
		if cscan.Scan(line, "id: %63[^,], index: %u", &d.language, &d.code) != 2 {
			d.in.Warn(fmt.Sprintf("Unable to parse index line '%s', assuming 'id: und, index: 0'", line))
			d.language, d.code = "und", 0
		}
		if d.code < 0 || d.code >= vobSubMostStreams {
			return errors.New("the index has too many streams")
		}
		d.isInList, d.title = true, ""
	case "timestamp":
		return d.readTime(value)
	case "alt":
		d.isInList, d.title = true, strings.TrimLeft(value, " ")
	case "delay":
		value = strings.TrimLeft(value, " ")
		sign := int64(1)
		if value != "" && (value[0] == '-' || value[0] == '+') {
			if value[0] == '-' {
				sign = -1
			}
			value = value[1:]
		}
		var hours, minutes, seconds, milliseconds int
		cscan.Scan(value, "%d:%d:%d:%d", &hours, &minutes, &seconds, &milliseconds)
		d.delay = sign * vobSubTime(hours, minutes, seconds, milliseconds)
	case "langidx":
		if cscan.Scan(value, "%d", &d.usual) != 1 {
			d.in.Warn("Invalid langidx specified")
		}
	default:
		if !d.isInList && line != "" && line[0] != '#' {
			d.header = append(append(d.header, line...), '\n')
		}
	}
	return nil
}

// vobSubTime returns a time in milliseconds. The parameters are the parts of the time.
func vobSubTime(hours, minutes, seconds, milliseconds int) int64 {
	return (int64(hours)*3600+int64(minutes)*60+int64(seconds))*1000 + int64(milliseconds)
}

// readTime adds a subtitle. If it is the first one of its stream, the function also adds the stream.
//
// Parameters:
//   - text: the time and the position of the subtitle.
func (d *vobSub) readTime(text string) error {
	if d.code < 0 {
		return fmt.Errorf("a time comes before the first stream: %w", avutil.ErrInvalidData)
	}
	s := d.stream()
	var hours, minutes, seconds, milliseconds int
	var position int64
	if cscan.Scan(text, "%02d:%02d:%02d:%03d, filepos: %x", &hours, &minutes, &seconds, &milliseconds, &position) != 5 {
		return fmt.Errorf("the time %q is not correct: %w", text, avutil.ErrInvalidData)
	}
	time := vobSubTime(hours, minutes, seconds, milliseconds) + d.delay
	d.queues[s.Index].add(nil, position, time, 0).Stream = s.Index
	return nil
}

// stream returns the stream for the present lines of the index.
func (d *vobSub) stream() *avformat.Stream {
	for _, s := range d.in.Streams {
		if s.Code == d.code {
			return s
		}
	}
	s := addStream(d.in, avcodec.DVDSubtitle, milliseconds)
	s.Code = d.code
	s.Metadata.Set("language", d.language)
	if d.title != "" {
		s.Metadata.Set("title", d.title)
	}
	d.queues = append(d.queues, &queue{})
	return s
}

// ReadPacket implements [avformat.Demuxer]. It returns the subtitle with the first time of all streams.
func (d *vobSub) ReadPacket(p *avcodec.Packet) error {
	var first *queue
	for _, q := range d.queues {
		if q.next < len(q.subtitles) && (first == nil || q.subtitles[q.next].PTS < first.subtitles[first.next].PTS) {
			first = q
		}
	}
	if first == nil {
		return io.EOF
	}
	if err := first.ReadPacket(p); err != nil {
		return err
	}
	// The sizes in the packets can be incorrect. Thus the start of the next subtitle is a limit.
	most := int64(math.MaxUint16)
	if first.next < len(first.subtitles) {
		most = int64(int32(first.subtitles[first.next].Position - p.Position))
	} else if size := d.data.Size(); size >= 0 {
		most = int64(int32(size - p.Position))
	}
	d.data.SeekTo(p.Position)
	for total := int64(0); ; {
		start := d.data.Tell()
		h, err := d.packets.Next()
		if err != nil {
			if len(p.Data) > 0 {
				return nil // The subtitle is not complete.
			}
			return err
		}
		size := int64(h.Size) + d.data.Tell() - start
		if total+size > most || h.Code&0x1F != d.in.Streams[p.Stream].Code {
			return nil
		}
		total += size
		if p.Data = append(p.Data, d.data.Next(h.Size&0xFFFF)...); total >= most {
			return nil
		}
	}
}

// SeekRange implements [avformat.RangeSeeker].
func (d *vobSub) SeekRange(s *avformat.Stream, low, time, high int64, flags avformat.SeekFlags) error {
	if s != nil {
		return d.queues[s.Index].SeekRange(s, low, time, high, flags)
	}
	// limit converts a limit of the range. The smallest and the largest integers show that there is no limit.
	limit := func(time int64, rounding avutil.Rounding) int64 {
		if time == math.MinInt64 || time == math.MaxInt64 {
			return time
		}
		return avutil.RescaleTimeRounded(time, avutil.Microseconds, milliseconds, rounding)
	}
	time = avutil.RescaleTime(time, avutil.Microseconds, milliseconds)
	low, high = limit(low, avutil.RoundUp), limit(high, avutil.RoundDown)
	var err error
	for _, q := range d.queues {
		if e := q.SeekRange(nil, low, time, high, flags); e != nil {
			err = e
		}
	}
	return err
}

// Close closes the file with the images.
func (d *vobSub) Close() error { return d.resource.Close() }
