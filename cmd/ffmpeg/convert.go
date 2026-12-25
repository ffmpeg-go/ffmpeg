// multimedia converter based on the FFmpeg libraries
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

// Ported to Go from fftools/ffmpeg.c, fftools/ffmpeg_demux.c, fftools/ffmpeg_mux.c and fftools/ffmpeg_mux_init.c in FFmpeg 9.1.

package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/swresample"
)

// errFinished shows that the output has all the data that the user asked for.
var errFinished = errors.New("output is complete")

// conversion reads one input file and writes one output file.
type conversion struct {
	command *commandLine
	log     *logger
	stop    *atomic.Bool // Another goroutine sets it to complete the output early.

	in     *avformat.Input
	source *avformat.Stream
	out    *avformat.Output
	target *avformat.Stream

	// These fields are nil if the program copies the stream.
	decoder   avcodec.Decoder
	converter *swresample.Converter // Also nil if the sample format is correct.
	encoder   avcodec.Encoder
	converted avutil.Frame

	timeBase avutil.Rational // The time base of the frames, or of the packets in a stream copy.
	rate     avutil.Rational // The frame rate that replaces the times in the input. Usually zero.
	decoded  int64           // The number of frames from the decoder.

	offset  int64 // The value to subtract from each time in the input.
	windows []window
	frames  int64 // The number of frames that the output can still get.

	packets, badPackets int64
}

// run does the conversion.
func (c *conversion) run() error {
	start := time.Now()
	if err := c.openInput(); err != nil {
		return fmt.Errorf("opening input file %s: %w", c.command.input.path, err)
	}
	defer c.in.Close()
	if err := c.openOutput(); err != nil {
		return fmt.Errorf("opening output file %s: %w", c.command.output.path, err)
	}
	err := errors.Join(c.process(), c.out.Close())
	if err == nil {
		c.log.print(logInfo, "Wrote %d bytes in %.2f seconds", c.out.Writer.Tell(), time.Since(start).Seconds())
	}
	return err
}

// tooManyErrors tells if the decoder rejected more than two of three packets.
func (c *conversion) tooManyErrors() bool { return c.badPackets*3 > c.packets*2 }

// warn shows a warning about a file.
//
// Parameters:
//   - file: the options of the file.
func (c *conversion) warn(file *fileOptions) func(string) {
	return func(message string) { c.log.print(logWarning, "%s: %s", file.path, message) }
}

// openInput opens the input file and goes to the start time.
func (c *conversion) openInput() error {
	o := c.command.input
	if len(o.metadata) > 0 || len(o.frames) > 0 {
		return errors.New("the options -metadata and -frames are only for an output file")
	}
	options := avformat.InputOptions{Private: maps.Clone(o.private), Hints: map[string]string{}, Warn: c.warn(o)}
	if o.format != "" {
		var err error
		if options.Format, err = avformat.DemuxerByName(o.format); err != nil {
			return err
		}
	}
	for name, value := range o.media {
		// As in FFmpeg, two of the options cause an error if the format of the file does not have them.
		switch name {
		case "ar":
			options.Private["sample_rate"] = value
		case "s":
			options.Private["video_size"] = value
		case "ac":
			options.Hints["ch_layout"] = value + "C"
		case "ch_layout":
			options.Hints["ch_layout"] = value
		case "r":
			var err error
			if c.rate, err = avutil.ParseFrameRate(value); err != nil {
				return err
			}
			// As in FFmpeg, the demuxer gets the rate only if the user gave the format of the file.
			if o.format != "" {
				options.Hints["framerate"] = value
			}
		case "pix_fmt":
			options.Hints["pixel_format"] = value
		default:
			return fmt.Errorf("option -%s is only for an output file", name)
		}
	}

	path := o.path
	if path == "-" {
		path = "fd:"
	}
	in, err := avformat.OpenInput(path, options)
	if err != nil {
		return err
	}
	c.in = in
	if len(in.Streams) == 0 {
		in.Close()
		return errors.New("the file has no streams")
	}
	c.source = in.Streams[0]
	c.timeBase = c.source.TimeBase
	if c.source.Type == avcodec.Audio && c.source.Layout.Mask == 0 {
		c.source.Layout = avutil.DefaultLayout(c.source.Layout.Channels)
	}
	if err := c.selectDecoder(); err != nil {
		in.Close()
		return err
	}
	c.log.print(logInfo, "Input: %s, %s", in.Format.Name, describe(&c.source.Parameters))

	duration, err := o.length()
	if err == nil && o.start != avutil.NoTimestamp {
		if err = in.SeekTo(o.start); err != nil {
			c.log.print(logWarning, "%s: could not seek to position %.3f: %v", o.path, float64(o.start)/1e6, err)
			err = nil
		}
		c.offset = avutil.RescaleTime(o.start, avutil.Microseconds, c.source.TimeBase)
		c.windows = append(c.windows, window{start: 0, duration: duration})
	} else if duration != unlimited {
		c.windows = append(c.windows, window{start: avutil.NoTimestamp, duration: duration})
	}
	if err != nil {
		in.Close()
	}
	return err
}

// streamLetter returns the letter that selects a type of stream in the options.
//
// Parameters:
//   - t: the type.
func streamLetter(t avcodec.MediaType) string {
	return map[avcodec.MediaType]string{avcodec.Audio: "a", avcodec.Video: "v"}[t]
}

// selectDecoder changes the codec of the input stream if the user gave a decoder.
func (c *conversion) selectDecoder() error {
	name := c.command.input.codecs[streamLetter(c.source.Type)]
	if name == "" {
		return nil
	}
	decoder, err := avcodec.DecoderByName(name)
	if err != nil {
		return err
	}
	if decoder.Type != c.source.Type {
		return fmt.Errorf("decoder %s is not for %s streams", name, c.source.Type)
	}
	c.source.ID = decoder.ID
	return nil
}

// describe returns a short text about the format of a stream.
//
// Parameters:
//   - p: the format.
func describe(p *avcodec.Parameters) string {
	if p.Type == avcodec.Video {
		return fmt.Sprintf("%s, %s, %dx%d", p.ID, p.PixelFormat, p.Width, p.Height)
	}
	return fmt.Sprintf("%s, %d Hz, %s", p.ID, p.SampleRate, p.Layout)
}

// openOutput prepares the codecs and starts the output file.
func (c *conversion) openOutput() error {
	o := c.command.output
	path := o.path
	if path == "-" {
		path = "pipe:"
	}
	var format *avformat.MuxerDescriptor
	var err error
	if o.format != "" {
		format, err = avformat.MuxerByName(o.format)
	} else {
		format, err = avformat.GuessMuxer(path)
	}
	if err != nil {
		return err
	}
	stream := streamLetter(c.source.Type)
	if o.disabled[stream] || c.command.input.disabled[stream] || format.UsualCodec(c.source.Type) == "" {
		return errors.New("output file does not contain any stream")
	}

	parameters := c.source.Parameters
	if o.codecs[stream] != "copy" {
		if err := c.openCodecs(format, stream); err != nil {
			return err
		}
		parameters = *c.encoder.Parameters()
	} else if len(o.media) > 0 {
		return errors.New("a stream copy cannot change the format of audio or video")
	}
	if err := c.setLimits(stream); err != nil {
		return err
	}
	private := o.privateFor(&format.Descriptor)
	if err := o.checkPrivate(); err != nil {
		return err
	}

	if err := c.checkOverwrite(path); err != nil {
		return err
	}
	resource, err := avformat.OpenResource(path, true)
	if err != nil {
		return err
	}
	c.out = avformat.NewOutput(resource, format)
	c.out.BitExact = o.bitExact
	c.out.Warn = c.warn(o)
	c.setMetadata()
	if c.target, err = c.out.AddStream(parameters, c.timeBase); err == nil {
		err = c.out.WriteHeader(private)
	}
	if err != nil {
		return errors.Join(err, c.out.Close())
	}
	c.log.print(logInfo, "Output: %s, %s", format.Name, describe(&c.target.Parameters))
	return nil
}

// setLimits reads the options that make the output shorter.
//
// Parameters:
//   - stream: the type of the stream, "a" or "v".
func (c *conversion) setLimits(stream string) error {
	o := c.command.output
	duration, err := o.length()
	if err != nil {
		return err
	}
	if o.start != avutil.NoTimestamp || duration != unlimited {
		c.windows = append(c.windows, window{start: o.start, duration: duration})
	}
	c.frames = unlimited
	if count, given := o.frames[stream]; given {
		c.frames = count
	}
	return nil
}

// checkOverwrite returns an error if the output file exists and the user did not permit its replacement.
//
// Parameters:
//   - path: the address of the output.
func (c *conversion) checkOverwrite(path string) error {
	info, err := os.Stat(strings.TrimPrefix(path, "file:"))
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	if input, err := os.Stat(strings.TrimPrefix(c.command.input.path, "file:")); err == nil && os.SameFile(info, input) {
		return errors.New("the output file is the same as the input file; the program cannot edit files in place")
	}
	if !c.command.overwrite {
		return errors.New("the file already exists; use -y to replace it")
	}
	return nil
}

// openCodecs makes the decoder, the encoder and the converter between them.
//
// Parameters:
//   - format: the format of the output file. It gives the usual codec.
//   - stream: the type of the stream, "a" or "v".
func (c *conversion) openCodecs(format *avformat.MuxerDescriptor, stream string) error {
	decoder, err := avcodec.FindDecoder(c.source.ID)
	if err != nil {
		return err
	}
	var encoder *avcodec.EncoderDescriptor
	if name := c.command.output.codecs[stream]; name != "" {
		encoder, err = avcodec.EncoderByName(name)
	} else {
		encoder, err = avcodec.FindEncoder(format.UsualCodec(c.source.Type))
	}
	if err != nil {
		return err
	}
	if encoder.Type != c.source.Type {
		return fmt.Errorf("encoder %s is not for %s streams", encoder.Name, c.source.Type)
	}

	if c.rate.Num > 0 && c.source.Type == avcodec.Video {
		c.timeBase = c.rate.Inverse()
	}
	private := avutil.NewOptions(nil)
	if c.decoder, err = decoder.New(&c.source.Parameters, private); err != nil {
		return fmt.Errorf("decoder %s: %w", decoder.Name, err)
	}
	frames := *c.decoder.Parameters()
	if err := c.selectFrameFormat(&frames, encoder); err != nil {
		return err
	}
	if c.encoder, err = encoder.New(&frames, private); err != nil {
		return fmt.Errorf("encoder %s: %w", encoder.Name, err)
	}
	return nil
}

// selectFrameFormat finds the format of the frames for the encoder.
//
// Parameters:
//   - frames: the format of the frames from the decoder. The function changes the sample format.
//   - encoder: the encoder.
func (c *conversion) selectFrameFormat(frames *avcodec.Parameters, encoder *avcodec.EncoderDescriptor) error {
	media := c.command.output.media
	sampleFormat := frames.SampleFormat
	if len(encoder.SampleFormats) > 0 {
		sampleFormat = encoder.SampleFormats[0]
		for _, f := range encoder.SampleFormats {
			if f == frames.SampleFormat {
				sampleFormat = f
			}
		}
	}
	// Each option must agree with the format that the output has without the option.
	have := map[string]string{
		"ar":         strconv.Itoa(frames.SampleRate),
		"ac":         strconv.Itoa(frames.Layout.Channels),
		"ch_layout":  frames.Layout.String(),
		"sample_fmt": sampleFormat.String(),
		"pix_fmt":    frames.PixelFormat.String(),
		"s":          fmt.Sprintf("%dx%d", frames.Width, frames.Height),
		"r":          c.timeBase.Inverse().String(),
	}
	for name, want := range media {
		// Different texts can have the same meaning.
		switch name {
		case "ch_layout":
			if l, err := avutil.ParseLayout(want); err == nil {
				want = l.String()
			}
		case "s":
			if width, height, err := avutil.ParseImageSize(want); err == nil {
				want = fmt.Sprintf("%dx%d", width, height)
			}
		case "r":
			if rate, err := avutil.ParseFrameRate(want); err == nil {
				want = rate.String()
			}
		}
		if want != have[name] {
			return fmt.Errorf("option -%s: conversion from %s to %s: %w", name, have[name], want, avutil.ErrUnsupported)
		}
	}
	if sampleFormat != frames.SampleFormat {
		var err error
		if c.converter, err = swresample.NewConverter(sampleFormat, frames.SampleFormat); err != nil {
			return err
		}
		frames.SampleFormat = sampleFormat
	}
	return nil
}

// process converts all packets.
func (c *conversion) process() error {
	var packet avcodec.Packet
	defer packet.Release()
	for !c.stop.Load() {
		if err := c.in.ReadPacket(&packet); err == io.EOF {
			break
		} else if err != nil {
			// FFmpeg also keeps the part of the file that it could read.
			c.log.print(logError, "%s: %v", c.command.input.path, err)
			break
		}
		packet.PTS -= c.offset
		c.packets++
		var err error
		if c.decoder == nil {
			err = c.copyPacket(&packet)
		} else {
			err = c.decode(&packet)
		}
		packet.Release()
		if err == errFinished {
			return nil
		}
		if err != nil {
			return err
		}
	}
	if c.decoder == nil {
		return nil
	}
	// Get the data that the codecs still have.
	if err := c.decode(nil); err != nil && err != errFinished {
		return err
	}
	return c.encoder.Encode(nil, c.writePacket)
}

// outputError is an error from the encoder or the muxer. It stops the conversion, but a damaged packet does not.
type outputError struct{ error }

// decode sends a packet to the decoder and its frames to the encoder.
//
// Parameters:
//   - packet: the packet, or nil at the end of the input.
func (c *conversion) decode(packet *avcodec.Packet) error {
	err := c.decoder.Decode(packet, func(frame *avutil.Frame) error {
		if err := c.encode(frame); err != nil {
			return outputError{err}
		}
		return nil
	})
	if output, ok := err.(outputError); ok {
		return output.error
	}
	if err != nil {
		c.badPackets++
		c.log.print(logError, "Error while decoding a packet: %v", err)
	}
	return nil
}

// encode sends a frame to the encoder.
//
// Parameters:
//   - frame: the frame from the decoder.
func (c *conversion) encode(frame *avutil.Frame) error {
	if c.timeBase != c.source.TimeBase {
		frame.PTS = c.decoded
	}
	c.decoded++
	for i := range c.windows {
		if keep, err := c.windows[i].trim(frame, c.timeBase); err != nil || !keep {
			return err
		}
	}
	if c.frames <= 0 {
		return errFinished
	}
	c.frames--
	if c.converter != nil {
		defer c.converted.Release()
		if err := c.converter.Convert(&c.converted, frame); err != nil {
			return err
		}
		frame = &c.converted
	}
	return c.encoder.Encode(frame, c.writePacket)
}

// copyPacket writes a packet without a change to its data.
//
// Parameters:
//   - packet: the packet from the input.
func (c *conversion) copyPacket(packet *avcodec.Packet) error {
	for i := range c.windows {
		if keep, err := c.windows[i].selectPacket(packet, c.timeBase); err != nil || !keep {
			return err
		}
	}
	if c.frames <= 0 {
		return errFinished
	}
	c.frames--
	return c.writePacket(packet)
}

// writePacket gives a packet to the muxer.
//
// Parameters:
//   - packet: the packet. Its times are in the time base of the frames.
func (c *conversion) writePacket(packet *avcodec.Packet) error {
	packet.PTS = avutil.RescaleTime(packet.PTS, c.timeBase, c.target.TimeBase)
	packet.Duration = avutil.RescaleTime(packet.Duration, c.timeBase, c.target.TimeBase)
	return c.out.WritePacket(packet)
}
