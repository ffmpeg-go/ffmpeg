// Metadata of FLV files
// Copyright (c) 2003 The FFmpeg Project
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

// Ported to Go from libavformat/flvdec.c in FFmpeg 9.1.

package flv

import (
	"bytes"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

// These are the types of values in the Action Message Format (AMF).
const (
	valueNumber      = 0
	valueBool        = 1
	valueString      = 2
	valueObject      = 3
	valueNull        = 5
	valueUndefined   = 6
	valueMixedArray  = 8
	valueObjectEnd   = 9
	valueArray       = 10
	valueDate        = 11
	valueUnsupported = 13
)

// maxDepth is the largest number of objects in objects.
const maxDepth = 16

// scriptKind is the meaning of a tag with a script.
type scriptKind int

const (
	scriptMetadata scriptKind = iota
	scriptText
	scriptCaption
	scriptCaptionInfo
	scriptUnknown
	scriptDamaged
)

// errScript is the error for a value that the program cannot read.
var errScript = fmt.Errorf("flv: the metadata is not correct: %w", avutil.ErrInvalidData)

// readString reads a text. It has its size before it.
//
// Parameters:
//   - r: the reader.
//   - most: the largest permitted size. The program ignores a longer text.
//
// The result is the text before the first zero byte, and its size in the file. The size is negative after an error.
func readString(r *avformat.Reader, most int) (text string, size int) {
	size = int(r.Big16())
	if size > most {
		r.Skip(int64(size))
		return "", -1
	}
	data := r.Next(size)
	if len(data) < size {
		return "", -1
	}
	before, _, _ := bytes.Cut(data, []byte{0})
	return string(before), size
}

// These are the longest texts that the program accepts for the different purposes.
const (
	longestName  = 31
	longestKey   = 255
	longestValue = 1023
)

// readScript reads the name of a script and the metadata after it.
//
// Parameters:
//   - end: the position after the script.
func (d *demuxer) readScript(end int64) scriptKind {
	r := d.in.Reader
	if r.Byte() != valueString {
		return scriptUnknown
	}
	name, size := readString(r, longestName)
	if size < 0 {
		return scriptUnknown
	}
	switch name {
	case "onTextData":
		return scriptText
	case "onCaption":
		return scriptCaption
	case "onCaptionInfo":
		return scriptCaptionInfo
	case "onMetaData", "onCuePoint", "|RtmpSampleAccess":
	default:
		return scriptUnknown
	}
	o := object{demuxer: d, end: end}
	for i, s := range d.in.Streams {
		switch s.Type {
		case avcodec.Video:
			o.video, d.index.stream = s, i
		case avcodec.Audio:
			if o.audio = s; d.index.stream < 0 {
				d.index.stream = i
			}
		}
	}
	if o.read(name, true, 0) != nil {
		return scriptDamaged
	}
	return scriptMetadata
}

// object is the information that is necessary to read a value and the values in it.
type object struct {
	*demuxer
	audio, video *avformat.Stream // The streams that the metadata describes, or nil.
	end          int64            // The position after the script.
	color        bool             // The values are the colors of the video.
}

// value is a value in the metadata.
type value struct {
	kind   byte
	number float64 // Also a Boolean value, and a date in milliseconds.
	text   string
}

// read reads a value and uses it.
//
// Parameters:
//   - key: the name of the value.
//   - named: false if the value has no name. The program then ignores it.
//   - depth: the number of objects that contain the value.
func (o *object) read(key string, named bool, depth int) error {
	r := o.in.Reader
	if depth > maxDepth || r.EOF() {
		return errScript
	}
	v := value{kind: r.Byte()}
	switch v.kind {
	case valueNumber:
		v.number = math.Float64frombits(r.Big64())
	case valueBool:
		v.number = float64(r.Byte())
	case valueString:
		var size int
		if v.text, size = readString(r, longestValue); size < 0 {
			return errScript
		}
	case valueObject, valueMixedArray:
		if v.kind == valueMixedArray {
			r.Skip(4) // The number of values.
		} else if named && r.Seekable() && key == "keyframes" && depth == 1 {
			if o.readKeyframes(o.end) {
				o.addIndex()
			}
		}
		if err := o.readMembers(depth + 1); err != nil {
			return err
		}
	case valueNull, valueUndefined, valueUnsupported:
	case valueArray:
		inner := object{demuxer: o.demuxer, end: o.end, color: o.color}
		for count := r.Big32(); count > 0 && r.Tell() < o.end-1; count-- {
			if err := inner.read("", false, depth+1); err != nil {
				return err
			}
		}
	case valueDate:
		v.number = math.Float64frombits(r.Big64())
		r.Big16() // The time zone. There is no good method to use it.
	default:
		return errScript
	}
	if !named {
		return nil
	}
	return o.use(key, v, depth)
}

// readMembers reads the values in an object.
//
// Parameters:
//   - depth: the depth of the values.
func (o *object) readMembers(depth int) error {
	r := o.in.Reader
	for r.Tell() < o.end-2 {
		key, size := readString(r, longestValue)
		if size <= 0 {
			break
		}
		if err := o.read(key, true, depth); err != nil {
			return err
		}
	}
	if r.Byte() != valueObjectEnd {
		return errScript
	}
	return nil
}

// streamKeys lists the values that describe the streams. They are not a part of the metadata for the user.
var streamKeys = map[string]bool{
	"duration": true, "filesize": true, "width": true, "height": true, "videodatarate": true, "framerate": true,
	"videocodecid": true, "audiodatarate": true, "audiosamplerate": true, "audiosamplesize": true, "stereo": true,
	"audiocodecid": true, "datastream": true,
}

// use uses a value.
//
// Parameters:
//   - key: the name of the value.
//   - v: the value.
//   - depth: the number of objects that contain the value.
func (o *object) use(key string, v value, depth int) error {
	numeric := v.kind == valueNumber || v.kind == valueBool
	if depth == 1 && numeric {
		if err := o.useNumber(key, v.number); err != nil {
			return err
		}
	}
	if depth == 1 && v.kind == valueString {
		o.findBrokenSizes(key, v.text)
	}
	if o.color && v.kind == valueNumber {
		o.demuxer.color.set(key, v.number)
	}
	// If the file does not have audio or video, the codec is an empty object.
	if v.kind == valueObject && len(o.in.Streams) == 1 &&
		(o.audio == nil && key == "audiocodecid" || o.video == nil && key == "videocodecid") {
		o.in.NoHeader = false
	}
	if streamKeys[key] && !o.fullMetadata {
		return nil
	}

	o.in.MetadataUpdated = true
	switch v.kind {
	case valueBool:
		o.in.Metadata.Set(key, fmt.Sprint(v.number > 0))
	case valueNumber:
		o.in.Metadata.Set(key, formatNumber(v.number))
	case valueString:
		o.in.Metadata.Set(key, v.text)
	case valueDate:
		if math.Abs(v.number) < math.MaxInt64/1000 {
			o.in.Metadata.Set(key, avutil.FormatDate(time.UnixMilli(int64(v.number))))
		}
	}
	return nil
}

// formatNumber returns a number without a fraction, as the C function printf does.
//
// Parameters:
//   - v: the number.
func formatNumber(v float64) string {
	sign := ""
	if math.Signbit(v) {
		sign = "-"
	}
	switch {
	case math.IsNaN(v):
		return sign + "nan"
	case math.IsInf(v, 0):
		return sign + "inf"
	}
	return fmt.Sprintf("%.0f", v)
}

// findBrokenSizes finds the programs that write incorrect sizes after the tags.
//
// Parameters:
//   - key, text: a value in the metadata.
func (d *demuxer) findBrokenSizes(key, text string) {
	switch key {
	case "encoder":
		version := -1
		if cscan.Scan(text, "Open Broadcaster Software v0.%d", &version) == 1 && version > 0 && version <= 655 {
			d.brokenSizes = true
		}
	case "metadatacreator":
		if text == "MEGA" || strings.HasPrefix(text, "FlixEngine") {
			d.brokenSizes = true
		}
	}
}

// useNumber uses a number that describes the file or its streams.
//
// Parameters:
//   - key: the name of the number.
//   - number: the number.
func (o *object) useNumber(key string, number float64) error {
	isRate := number >= 0 && number < math.MaxInt32/1024.0
	switch key {
	case "duration":
		if number >= 0 && number < math.MaxInt64/1_000_000 {
			o.in.SetDuration(int64(number * 1_000_000))
		}
		return nil
	case "videodatarate":
		if isRate {
			o.videoBitRate = int64(number * 1024)
		}
		return nil
	case "audiodatarate":
		if isRate {
			o.audioBitRate = int64(number * 1024)
		}
		return nil
	case "framerate":
		o.frameRate = avutil.FromFloat(number, 1000)
		if o.video != nil {
			o.video.AverageRate = o.frameRate
		}
		return nil
	}
	if !o.trustMetadata {
		return nil
	}
	integer := toInteger(number)
	if key == "datastream" {
		o.addStream(kindText, 0).ID = avcodec.Text
	}
	if o.video != nil {
		switch key {
		case "videocodecid":
			return setVideoCodec(o.video, uint32(integer), nil)
		case "width":
			o.video.Width = integer
		case "height":
			o.video.Height = integer
		}
	}
	if o.audio != nil {
		switch key {
		case "audiocodecid":
			return o.setAudioCodec(o.audio, &o.audio.Parameters, byte(integer<<4), 0)
		case "audiosamplerate":
			o.audio.SampleRate = integer
		case "audiosamplesize":
			o.audio.BitsPerCodedSample = integer
		case "stereo":
			o.audio.Layout = avutil.DefaultLayout(max(0, integer+1))
		}
	}
	return nil
}

// toInteger converts a number to an integer of 32 bits. A number that is too large gives the smallest integer, as on an
// x86 processor.
//
// Parameters:
//   - v: the number.
func toInteger(v float64) int {
	if v > math.MinInt32-1 && v < math.MaxInt32+1 {
		return int(v)
	}
	return math.MinInt32
}

// keyframeIndex is the list of key frames in the metadata.
type keyframeIndex struct {
	stream           int // The position of the stream to which the list belongs, or -1.
	times, positions []int64
	checks           []avformat.IndexEntry // The first entries. The program compares them with the tags.
}

// readKeyframes reads the list of the key frames. Afterwards the reader is at the start of the list again.
//
// Parameters:
//   - end: the position after the script.
//
// The result is false if the list is not correct.
func (d *demuxer) readKeyframes(end int64) bool {
	r, x := d.in.Reader, &d.index
	if len(x.times) > 0 || d.in.Flags&avformat.FlagIgnoreIndex != 0 {
		return true
	}
	start := r.Tell()
	defer r.SeekTo(start)
	var times, positions []int64
	for r.Tell() < end-2 {
		name, size := readString(r, longestKey)
		if size <= 0 || r.Byte() != valueArray {
			break
		}
		count := int64(r.Big32())
		if count > (end-r.Tell())/9 {
			break
		}
		list, factor := &times, 1000.0
		if name == "filepositions" {
			list, factor = &positions, 1
		} else if name != "times" {
			break
		}
		if *list != nil {
			break
		}
		*list = make([]int64, count)
		for i := range *list {
			if r.Tell() >= end-1 {
				break
			}
			if r.Byte() != valueNumber {
				d.in.Warn("Invalid keyframes object, skipping.")
				return false
			}
			number := math.Float64frombits(r.Big64()) * factor
			if !(number >= math.MinInt64 && number <= math.MaxInt64) || r.EOF() {
				d.in.Warn("Invalid keyframes object, skipping.")
				return false
			}
			(*list)[i] = int64(min(number, math.MaxInt64-1023))
		}
		if times != nil && positions != nil {
			break
		}
	}
	if len(times) != len(positions) || len(positions) <= 1 || end > positions[0] {
		d.in.Warn("Invalid keyframes object, skipping.")
		return times != nil && positions != nil
	}
	for i := range 2 {
		x.checks = append(x.checks, avformat.IndexEntry{Position: positions[i], Time: times[i]})
	}
	x.times, x.positions = times, positions
	return true
}

// addIndex moves the list of the key frames to the index of its stream.
func (d *demuxer) addIndex() {
	x := &d.index
	if x.stream < 0 {
		return
	}
	s := d.in.Streams[x.stream]
	if len(s.Entries) == 0 {
		for i, time := range x.times {
			s.AddEntry(avformat.IndexEntry{Position: x.positions[i], Time: time, Key: true})
		}
	} else {
		d.in.Warn("Skipping duplicate index")
	}
	if s.Type == avcodec.Video {
		x.times, x.positions = nil, nil
	}
}

// checkIndex compares a tag with the first entries of the list. If they are different, the function removes the list.
//
// Parameters:
//   - t: the tag.
func (d *demuxer) checkIndex(t *tag) {
	x := &d.index
	if len(x.checks) == 0 || t.position < x.checks[0].Position {
		return
	}
	const largestDifference = 2500 // In milliseconds.
	check := x.checks[0]
	if difference := t.dts - check.Time; t.position == check.Position && max(difference, -difference) <= largestDifference {
		x.checks = x.checks[1:]
		return
	}
	d.in.Warn("Found invalid index entries, clearing the index.")
	for _, s := range d.in.Streams {
		var kept avformat.Index
		for _, e := range s.Entries {
			if e.Position < check.Position {
				kept = append(kept, e)
			}
		}
		s.Entries = kept
	}
	x.checks = nil
}

// correct uses the position of the first key frame as the position of the next tag, if the size of a damaged script does not
// agree with it.
//
// Parameters:
//   - t: the tag with the script.
func (x *keyframeIndex) correct(t *tag) {
	if len(x.checks) > 0 && x.checks[0].Position > t.next && x.checks[0].Position-4 < t.next {
		t.next = x.checks[0].Position - 4
	}
}

// skipValue goes past a value.
//
// Parameters:
//   - r: the reader.
//   - kind: the type of the value.
//   - depth: the number of values that contain it.
func skipValue(r *avformat.Reader, kind byte, depth int) error {
	if depth > maxDepth || r.EOF() {
		return errScript
	}
	switch kind {
	case valueNumber:
		r.Skip(8)
	case valueBool:
		r.Skip(1)
	case valueString:
		r.Skip(int64(r.Big16()))
	case valueArray, valueMixedArray, valueObject:
		count := int32(-1)
		if kind != valueObject {
			if count = int32(r.Big32()); count < 0 {
				return errScript
			}
		}
		for ; !r.EOF() && (count > 0 || kind != valueArray); count-- {
			if kind != valueArray {
				size := int64(r.Big16())
				if size == 0 {
					r.Skip(1)
					break
				}
				r.Skip(size)
			}
			if err := skipValue(r, r.Byte(), depth+1); err != nil {
				return err
			}
		}
	case valueNull, valueObjectEnd:
	default:
		return errScript
	}
	return nil
}

// readText reads a tag with a caption.
//
// Parameters:
//   - p: the packet.
//   - t: the tag. The reader is after the name of the script.
func (d *demuxer) readText(p *avcodec.Packet, t *tag) error {
	r := d.in.Reader
	defer r.SeekTo(t.next + 4)
	array := false
	switch r.Byte() {
	case valueArray:
		array = true
		r.Skip(4)
	case valueMixedArray:
		r.Skip(4)
	case valueObject:
	default:
		return errScript
	}
	const longestMember = 19
	for {
		name := ""
		if !array {
			var size int
			if name, size = readString(r, longestMember); size <= 0 {
				return errScript
			}
		}
		kind := r.Byte()
		if kind == valueString && (array || name == "text") {
			break
		}
		if err := skipValue(r, kind, 0); err != nil {
			return err
		}
	}
	if err := r.ReadPacket(p, int(r.Big16())); err != nil {
		return err
	}
	var stream *avformat.Stream
	for _, s := range d.in.Streams {
		if s.Type == avcodec.Subtitle {
			stream = s
			break
		}
	}
	if stream == nil {
		stream = d.addStream(kindText, 0)
		stream.ID = avcodec.Text
	}
	p.DTS, p.PTS, p.Stream, p.Key = t.dts, t.dts, stream.Index, true
	return nil
}

// colorInfo is the description of the colors in a tag of enhanced RTMP.
type colorInfo struct {
	ready  bool // The next video packet must use the values.
	values map[string]float64
}

// set stores a value.
//
// Parameters:
//   - key: the name of the value.
//   - number: the value.
func (c *colorInfo) set(key string, number float64) {
	if c.values == nil {
		c.values = map[string]float64{}
	}
	c.values[key] = number
}

// readColor reads the description of the colors.
//
// Parameters:
//   - end: the position after the tag.
func (d *demuxer) readColor(end int64) error {
	r := d.in.Reader
	if r.Byte() != valueString {
		d.in.Warn("Ignore invalid colorInfo")
		return nil
	}
	name, size := readString(r, longestName)
	if size < 0 {
		return errScript
	}
	if name != "colorInfo" {
		d.in.Warn("Ignore invalid colorInfo type " + name)
		return nil
	}
	o := object{demuxer: d, end: end, color: true}
	err := o.read(name, true, 0)
	d.color.ready = err == nil
	return err
}

// apply copies the description of the colors to a stream.
//
// Parameters:
//   - s: the stream.
func (c *colorInfo) apply(s *avformat.Stream) {
	if !c.ready {
		return
	}
	c.ready = false
	const reserved = 3 // The colors are zero if the description does not give them. Zero is reserved for two of them.
	integer := func(key string) int { return toInteger(c.values[key]) }
	if v := integer("matrixCoefficients"); v != reserved {
		s.Color.Space = avutil.KnownColor[avutil.ColorSpace](v)
	}
	if v := integer("colorPrimaries"); v != reserved && v != 0 {
		s.Color.Primaries = avutil.KnownColor[avutil.ColorPrimaries](v)
	}
	if v := integer("transferCharacteristics"); v != reserved && v != 0 {
		s.Color.Transfer = avutil.KnownColor[avutil.ColorTransfer](v)
	}
	if light := (avcodec.ContentLight{Max: uint32(uint16(integer("maxCLL"))), MaxAverage: uint32(uint16(integer("maxFall")))}); light.Max != 0 && light.MaxAverage != 0 {
		s.SideData.Set(avcodec.SideContentLightLevel, avcodec.PackSideData(light))
	}
	c.applyDisplay(s)
}

// applyDisplay copies the properties of the display on which the video was made.
//
// Parameters:
//   - s: the stream.
func (c *colorInfo) applyDisplay(s *avformat.Stream) {
	display := avcodec.NewMasteringDisplay()
	// get stores a list of numbers. The result is 1 if all numbers are positive.
	get := func(to map[string]*avcodec.SideRational) int32 {
		for key := range to {
			if !(float32(c.values[key]) > 0) {
				return 0
			}
		}
		for key, number := range to {
			*number = avcodec.NewSideRational(avutil.FromFloat(float64(float32(c.values[key])), math.MaxInt32))
		}
		return 1
	}
	display.HasLuminance = get(map[string]*avcodec.SideRational{
		"maxLuminance": &display.MaxLuminance, "minLuminance": &display.MinLuminance,
	})
	display.HasPrimaries = get(map[string]*avcodec.SideRational{
		"redX": &display.Primaries[0][0], "redY": &display.Primaries[0][1],
		"greenX": &display.Primaries[1][0], "greenY": &display.Primaries[1][1],
		"blueX": &display.Primaries[2][0], "blueY": &display.Primaries[2][1],
		"whitePointX": &display.WhitePoint[0], "whitePointY": &display.WhitePoint[1],
	})
	if display.HasLuminance != 0 || display.HasPrimaries != 0 {
		s.SideData.Set(avcodec.SideMasteringDisplay, avcodec.PackSideData(display))
	}
}
