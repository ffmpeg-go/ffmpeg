// Dynamic Adaptive Streaming over HTTP demux
// Copyright (c) 2017 samsamsam@o2.pl based on HLS demux
// Copyright (c) 2017 Steven Liu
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

// Ported to Go from libavformat/dashdec.c in FFmpeg 9.1.

package dash

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/fetch"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "dash", LongName: "Dynamic Adaptive Streaming over HTTP", Options: avformat.OptionNames(new(options).read),
		},
		Probe: probe, NoGenericSeek: true, NoByteSeek: true, Open: open,
	})
}

// probe examines the start of a file.
//
// Parameters:
//   - start: the first bytes.
func probe(start []byte) int {
	text := strings.ToLower(string(start))
	if strings.Contains(text, "<mpd") && (strings.Contains(text, "dash:profile") || strings.Contains(text, "3gpp:pss:profile:dash1")) {
		return avformat.ProbeScoreMax
	}
	return 0
}

// options has the options of the demuxer.
type options struct {
	extensions string
	key, keys  string // The keys for the segments, as the options decryption_key and decryption_keys of the MP4 demuxer.
	reloads    int    // The largest number of attempts to get a new segment.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (h *options) read(o *avutil.Options) {
	h.extensions = o.String("allowed_extensions", "aac,m4a,m4s,m4v,mov,mp4,webm,ts")
	h.key, h.keys = o.String("cenc_decryption_key", ""), o.String("cenc_decryption_keys", "")
	h.reloads = o.Int("max_reload", 100, 0, math.MaxInt32)
}

// demuxer reads all tracks of a stream.
type demuxer struct {
	*options
	*presentation
	out        *avformat.Input
	load       *fetch.Loader
	loaded     time.Time // The time at which the program read the manifest.
	components []*component
	headers    map[fetch.Span][]byte // The headers of the segments. Many tracks can have the same one.
}

// open reads the manifest and the start of the first segments.
//
// Parameters: refer to [avformat.DemuxerDescriptor].
func open(in *avformat.Input, o *avutil.Options) (avformat.Demuxer, error) {
	settings := &options{}
	settings.read(o)
	limits := map[string]string{"multiple_requests": "1"}
	d := &demuxer{
		options: settings, out: in, headers: map[fetch.Span][]byte{},
		load: fetch.New(in, settings.extensions, limits, "file", "http", "https"),
	}
	if err := d.readManifest(fetch.Rest{Reader: in.Reader}, in.Reader.Resource()); err != nil {
		return nil, err
	}
	if d.live {
		d.load.Access.Options["seekable"] = "0"
	} else {
		in.SetDuration(d.total / second * second) // As in FFmpeg, the result is in full seconds.
	}
	for _, tag := range d.tags {
		in.Metadata.Set(tag[0], tag[1])
	}
	if err := d.openComponents(); err != nil {
		d.Close()
		return nil, err
	}
	d.addGroups()
	return d, nil
}

// warn sends a message to the user.
//
// Parameters:
//   - format, values: refer to [fmt.Sprintf].
func (d *demuxer) warn(format string, values ...any) { d.out.Warn(fmt.Sprintf(format, values...)) }

// readManifest reads the manifest.
//
// Parameters:
//   - r: reads the data.
//   - file: the file.
func (d *demuxer) readManifest(r io.Reader, file avformat.Resource) error {
	now := time.Now()
	text, address, err := fetch.ReadText(r, file, d.out.Address)
	if err != nil {
		return err
	}
	p, err := parse(text, address, now, d.warn)
	if err != nil {
		return err
	}
	d.presentation, d.loaded = p, now
	return nil
}

// openComponents opens the first segments of all tracks and adds their streams.
func (d *demuxer) openComponents() error {
	var first error
	d.out.AddProgram(0)
	for _, t := range d.tracks {
		c := newComponent(d, t)
		if err := c.start(); err != nil {
			if stopped := d.load.Access.Context.Err(); stopped != nil {
				return stopped
			}
			first = cmp.Or(first, err)
			d.warn("Cannot read representation %q: %v", t.id, err)
			continue
		}
		d.components = append(d.components, c)
		for _, s := range c.streams {
			d.out.AddToProgram(0, s.Index)
		}
	}
	if len(d.components) == 0 {
		return cmp.Or(first, fmt.Errorf("the manifest has no media: %w", avutil.ErrInvalidData))
	}
	return nil
}

// addGroups connects each stream that adds details to a video with this video.
func (d *demuxer) addGroups() {
	for _, c := range d.components {
		if c.kind != avcodec.Video || c.dependency == "" || !strings.HasPrefix(c.codecs, "lvc1") || c.streams[0].ID != avcodec.LCEVC {
			continue
		}
		for _, main := range d.components {
			if main == c || main.kind != avcodec.Video || main.id != c.dependency {
				continue
			}
			details := c.streams[0]
			layers := &avformat.LayeredVideo{Kind: avformat.LayerLCEVC, Width: details.Width, Height: details.Height}
			g := d.out.AddGroup(int64(len(d.out.Groups)), layers)
			g.Add(main.streams[0])
			layers.Enhancement = g.Add(details)
			break
		}
	}
}

// reload reads the manifest again.
func (d *demuxer) reload() error {
	address := d.out.Address
	file, err := d.load.Access.Open(address)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := d.readManifest(file, file); err != nil {
		return err
	}
	for _, c := range d.components {
		if t := d.trackLike(c); t != nil {
			c.number = t.follow(c.track, c.number)
			c.track = t
		} else {
			d.warn("The new manifest does not contain representation %q", c.id)
		}
	}
	return nil
}

// trackLike returns the track of the new manifest for a component, or nil.
//
// Parameters:
//   - c: the component.
func (d *demuxer) trackLike(c *component) *track {
	position := 0
	for _, t := range d.tracks {
		if t.kind != c.kind {
			continue
		}
		if t.id != "" && t.id == c.id || t.id == "" && c.id == "" && position == c.position {
			return t
		}
		position++
	}
	return nil
}

// selectComponents starts and stops tracks after the user changed the selection of streams.
func (d *demuxer) selectComponents() error {
	for _, c := range d.components {
		needed := c.isNeeded()
		switch {
		case needed && c.in == nil && !c.finished:
			for _, other := range d.components {
				if other.kind == c.kind {
					c.number = max(c.number, other.number) // Continue at the same time as the other tracks.
				}
			}
			if err := c.open(); err != nil {
				return err
			}
		case !needed && c.in != nil:
			c.close()
		}
	}
	return nil
}

// ReadPacket implements [avformat.Demuxer]. It reads the track that has the lowest time.
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	if err := d.selectComponents(); err != nil {
		return err
	}
	for {
		var next *component
		for _, c := range d.components {
			if c.in != nil && (next == nil || c.time < next.time) {
				next = c
			}
		}
		if next == nil {
			return io.EOF
		}
		if err := next.readPacket(p); err != io.EOF {
			return err
		}
	}
}

// Seek implements [avformat.Seeker].
func (d *demuxer) Seek(s *avformat.Stream, to int64, flags avformat.SeekFlags) error {
	if d.live {
		return avutil.ErrUnsupported
	}
	rounding := avutil.RoundUp
	if flags&avformat.SeekBackward != 0 {
		rounding = avutil.RoundDown
	}
	to = avutil.RescaleTimeRounded(to, s.TimeBase, avutil.Rational{Num: 1, Den: 1000}, rounding) * 1000
	d.out.ForgetClock()
	for _, c := range d.components {
		if err := c.seek(to, flags); err != nil {
			return err
		}
	}
	return nil
}

// Close closes the segments and the connections.
func (d *demuxer) Close() error {
	for _, c := range d.components {
		c.close()
	}
	return d.load.Close()
}
