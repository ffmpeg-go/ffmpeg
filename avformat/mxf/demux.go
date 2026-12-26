// The demuxer for MXF files
// Copyright (c) 2006 SmartJog S.A., Baptiste Coudurier <baptiste dot coudurier at smartjog dot com>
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

// Ported to Go from libavformat/mxfdec.c in FFmpeg 9.1.

// Package mxf reads MXF files, the format of professional cameras, of television stations and of digital cinema.
package mxf

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"sort"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	// largestChunk is the size of a packet if the demuxer cannot find the size of the edit units.
	largestChunk = 32 << 20
	// captions is the codec of the closed captions of American television.
	captions avcodec.ID = "eia_608"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "mxf", LongName: "MXF (Material eXchange Format)", Options: []string{"eia608_extract"}},
		SeekToPTS:  true, NoGenericSeek: true, Probe: probe, Open: open,
	})
}

// probe implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	most := min(len(start), longestRunIn+1+partitionKeySize)
	switch bytes.Index(start[:max(most-1, 0)], keyHeaderPartition[:partitionKeySize]) {
	case -1:
		return 0
	case 0:
		return avformat.ProbeScoreMax
	}
	return avformat.ProbeScoreMax - 1
}

// demuxer reads an MXF file.
type demuxer struct {
	in              *avformat.Input
	extractCaptions bool
	runIn           int64 // The number of bytes before the first partition.
	atom            bool  // The file has the pattern OPAtom: only one stream, and one part with all its essence.

	// The demuxer reads the metadata at the start of the file, and then the partitions from the end of the file backward.
	partitions   []*partition // In the order of the file.
	partition    *partition   // The present partition while the demuxer reads the metadata.
	footer       int64        // The position of the last partition after the run-in, or zero.
	backward     bool
	forwardCount int   // The number of partitions that the demuxer read forward.
	forwardEnd   int64 // The position at which it stopped to read forward.

	localTags  map[int]ul
	packages   []ul
	containers []ul
	sets       [setKinds]setGroup
	indexes    []*indexTable
	tracks     []*track // The track for each stream, or nil for a stream without data.

	present   klv // The part of the file with several edit units that the demuxer reads now.
	decrypter cipher.Block
}

// open reads the metadata and makes the streams.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	d := &demuxer{in: in, extractCaptions: options.Bool("eia608_extract", false), forwardEnd: math.MaxInt64}
	if err := d.findStart(); err != nil {
		return nil, err
	}
	d.findFooter()
	essence, err := d.readHeader()
	if err != nil {
		return nil, err
	}
	in.Reader.SeekTo(essence)
	if err := d.addStreams(); err != nil {
		return nil, err
	}
	for i, s := range in.Streams {
		d.guessIndex(s, d.tracks[i])
	}
	if err := d.makeIndexes(); err != nil {
		return nil, err
	}
	if len(d.indexes) == 0 && d.atom && in.Detection&avformat.DetectExplode != 0 {
		return nil, fmt.Errorf("a file with one stream has no index: %w", avutil.ErrInvalidData)
	}
	d.findEssence()
	for i, s := range in.Streams {
		d.setPacketSize(s, d.tracks[i])
	}
	return d, nil
}

// findStart goes to the first partition.
func (d *demuxer) findStart() error {
	r := d.in.Reader
	for position := int64(0); position <= longestRunIn; position++ {
		start := r.Peek(partitionKeySize)
		if len(start) < partitionKeySize {
			break
		}
		if string(start) == string(keyHeaderPartition[:partitionKeySize]) {
			d.runIn = r.Tell()
			return nil
		}
		r.Next(1)
	}
	return fmt.Errorf("the file has no header partition: %w", avutil.ErrInvalidData)
}

// isEssence tells if a key is for a part of the file that contains essence.
//
// Parameters:
//   - key: the key.
func isEssence(key *ul) bool {
	return key.hasPrefix(&keyEssence, essenceKeySize) || key.hasPrefix(&keyCanopusEssence, essenceKeySize) ||
		key.hasPrefix(&keyAvidEssence, essenceKeySize)
}

// startsContent tells if a key is for essence, for encrypted essence, or for the information before it.
//
// Parameters:
//   - key: the key.
func startsContent(key *ul) bool {
	return isEssence(key) || key.matches(&keyEncrypted, len(keyEncrypted)) ||
		key.hasPrefix(&keySystemItemContent, essenceKeySize+1) || key.hasPrefix(&keySystemItemGeneric, essenceKeySize+1)
}

// readHeader reads the metadata of all partitions. The result is the position of the first essence.
func (d *demuxer) readHeader() (essence int64, err error) {
	r := d.in.Reader
	for !r.EOF() {
		k, err := d.readKLV()
		if err != nil || k.key == keyRandomIndex {
			if d.backward && !d.goToPrevious() {
				break
			}
			continue
		}
		if startsContent(&k.key) {
			if d.partition == nil {
				return 0, fmt.Errorf("the file has data before the first partition: %w", avutil.ErrInvalidData)
			}
			if d.partition.firstEssence.offset == 0 {
				d.partition.firstEssence = k
			}
			if essence == 0 {
				essence = k.offset
			}
			if !d.leaveEssence() {
				break
			}
			continue
		}
		if d.backward && d.partition != nil && isPartition(&k.key) {
			if !d.goToPrevious() {
				break
			}
			continue
		}
		if err := d.readMetadata(k); err != nil {
			return 0, fmt.Errorf("read the metadata at %d: %w", k.offset, err)
		}
	}
	if essence == 0 {
		return 0, fmt.Errorf("the file has no media data: %w", avutil.ErrInvalidData)
	}
	return essence, nil
}

// readMetadata reads a part of the header. It ignores the parts that it does not know.
//
// Parameters:
//   - k: the part.
func (d *demuxer) readMetadata(k klv) error {
	switch k.key {
	case keyPrimer:
		return d.readValue(k, d.readPrimer)
	case keyPreface:
		return d.readProperties(k, d.readPreface)
	case keyIdentification:
		return d.readProperties(k, d.readIdentification)
	case keyStorage:
		return d.readProperties(k, d.readStorage)
	}
	if isReadablePartition(&k.key) {
		return d.readValue(k, func() error { return d.readPartition(k) })
	}
	if t, known := setTypes[k.key]; known {
		return d.readSet(k, t)
	}
	d.in.Reader.Skip(k.length)
	return nil
}

// findEssence calculates the position and the length of the essence in each partition.
func (d *demuxer) findEssence() {
	for i, p := range d.partitions {
		if p.bodySID == 0 {
			continue
		}
		clip := d.atom
		for _, t := range d.tracks {
			if t != nil && t.bodySID == p.bodySID && t.wrapping != wrappedUnknown {
				clip = clip || t.wrapping == wrappedClip
				break
			}
		}
		if clip {
			p.essenceStart, p.essenceLength = p.firstEssence.start(), p.firstEssence.length
			continue
		}
		// The keys are a part of the essence container. It continues to the next partition.
		p.essenceStart = p.firstEssence.offset
		if i+1 < len(d.partitions) {
			p.essenceLength = max(d.partitions[i+1].position-d.runIn-p.essenceStart, 0)
		}
	}
}

// setPacketSize sets the number of edit units for each packet. An edit unit of audio can be only one sample. Then a packet has
// more edit units.
//
// Parameters:
//   - s: the stream.
//   - t: the track of the stream.
func (d *demuxer) setPacketSize(s *avformat.Stream, t *track) {
	if t == nil {
		return
	}
	t.unitsPerPacket = 1
	const small = 32
	if t.wrapping != wrappedClip || s.Type != avcodec.Audio || !isPCM(s.ID) {
		return
	}
	if x := d.findIndex(t.indexSID); x != nil && len(x.segments) == 1 && x.segments[0].unitSize < small {
		t.unitsPerPacket = max(1, int64(t.editRate.Num/t.editRate.Den/25))
	}
}

// findStream returns the number of the stream for a part of the file, or -1.
//
// Parameters:
//   - k: the part.
func (d *demuxer) findStream(k *klv) int {
	// The partition gives the number of the essence container.
	bodySID := int32(0)
	if i := sort.Search(len(d.partitions), func(i int) bool { return d.partitions[i].position > k.offset }); i > 0 {
		bodySID = d.partitions[i-1].bodySID
	}
	for i, t := range d.tracks {
		if t != nil && (bodySID == 0 || t.bodySID == 0 || t.bodySID == bodySID) && string(k.key[essenceKeySize:]) == string(t.key[:]) {
			return i
		}
	}
	// Files of the pattern OPAtom can have a track without a number.
	if len(d.tracks) == 1 && d.tracks[0] != nil {
		return 0
	}
	return -1
}

// unitAt finds the edit unit of a track that starts at a position or after it.
//
// Parameters:
//   - t: the track.
//   - position: the position in the file.
//
// The second result is false if the index does not contain the position.
func (d *demuxer) unitAt(t *track, position int64) (int64, bool) {
	x := d.findIndex(t.indexSID)
	if x == nil || t.duration <= 0 {
		return 0, false
	}
	low, high := int64(-1), t.duration
	for high-1 > low {
		middle := int64((uint64(low) + uint64(high)) >> 1)
		at, err := d.locate(x, middle, t.editRate)
		if err != nil {
			return 0, false
		}
		if at.position < position {
			low = middle
		} else {
			high = middle
		}
	}
	return high, true
}

// timeOf converts an edit unit of a track to a time.
//
// Parameters:
//   - s: the stream of the track.
//   - t: the track.
//   - unit: the number of the edit unit.
func timeOf(s *avformat.Stream, t *track, unit int64) int64 {
	if s.Type != avcodec.Audio {
		return unit
	}
	return avutil.RescaleTime(unit, s.TimeBase.Inverse(), t.editRate)
}

// nextUnit returns the position of the edit unit after the present packet. If the time of the stream does not agree with the
// position, the function corrects the time.
//
// Parameters:
//   - s: the stream.
//   - t: the track of the stream.
//   - position: the position of the packet.
//
// The second result is false if the index does not give the position.
func (d *demuxer) nextUnit(s *avformat.Stream, t *track, position int64) (int64, bool) {
	x := d.findIndex(t.indexSID)
	if x == nil || t.wrapping == wrappedUnknown {
		return 0, false
	}
	for resynchronized := false; ; resynchronized = true {
		unit := avutil.RescaleTime(t.count, s.TimeBase, t.editRate.Inverse())
		if unit > math.MaxInt64-t.unitsPerPacket {
			return 0, false
		}
		var next int64
		if at, err := d.locate(x, unit+t.unitsPerPacket, t.editRate); err == nil {
			next = at.position
		} else if next = d.endOf(x.bodySID); next <= 0 {
			return 0, false
		}
		if next > position {
			return next, true
		}
		if resynchronized {
			return 0, false
		}
		found, ok := d.unitAt(t, position+1)
		if !ok || found <= 0 {
			return 0, false
		}
		t.count = timeOf(s, t, found-1)
	}
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	for {
		position := r.Tell()
		k := d.present
		if position < k.start() || position >= k.next {
			d.present = klv{}
			var err error
			if k, err = d.readKLV(); err != nil {
				if r.EOF() {
					return io.EOF
				}
				return err
			}
			position = k.start()
			if k.key.matches(&keyEncrypted, len(keyEncrypted)) {
				return d.readEncrypted(p, k)
			}
		}
		if isEssence(&k.key) {
			if i := d.findStream(&k); i >= 0 && d.in.Streams[i].Discard != avcodec.DiscardAll {
				err := d.readEssence(p, k, position, d.in.Streams[i], d.tracks[i])
				if err != nil {
					d.present = klv{}
				}
				return err
			}
		}
		r.Skip(k.next - position)
		d.present = klv{}
	}
}

// readEssence reads a packet from a part of the file.
//
// Parameters:
//   - p: receives the packet.
//   - k: the part of the file.
//   - position: the position of the packet, which is in the part.
//   - s: the stream.
//   - t: the track of the stream.
func (d *demuxer) readEssence(p *avcodec.Packet, k klv, position int64, s *avformat.Stream, t *track) error {
	size, end := k.length, k.next
	if next, known := d.nextUnit(s, t, position); t.wrapping != wrappedFrame {
		if size = k.next - position; known {
			size = min(size, next-position) // The next edit unit can be in a different part of the file.
		} else {
			if position == k.start() && size > largestChunk {
				s.Parsing = avformat.ParseFull
			}
			size = min(size, largestChunk)
		}
		d.present = k
		k.offset, end = position, position+size
	}
	if size > math.MaxInt32 {
		return fmt.Errorf("a frame has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	r := d.in.Reader
	var err error
	if string(k.key[essenceKeySize:essenceKeySize+3]) == "\x06\x01\x10" {
		err = readAES3(r, p, s, int(size))
	} else if s.ID == captions && d.extractCaptions {
		err = d.readCaptions(p, size)
	} else {
		err = r.ReadPacket(p, int(size))
	}
	if err != nil {
		return err
	}
	p.Stream, p.Position = s.Index, k.offset
	d.setTimes(p, s, t)
	r.SeekTo(end)
	return nil
}

// setTimes sets the times of a packet.
//
// Parameters:
//   - p: the packet.
//   - s: the stream.
//   - t: the track of the stream.
func (d *demuxer) setTimes(p *avcodec.Packet, s *avformat.Stream, t *track) {
	switch s.Type {
	case avcodec.Video:
		if x := d.findIndex(t.indexSID); x != nil && t.count >= 0 && t.count < int64(len(x.times)) {
			p.DTS, p.PTS = t.count+x.firstDTS, x.times[t.count]
		} else if t.intraOnly {
			p.PTS = t.count
		}
		t.count++
	case avcodec.Audio:
		p.PTS = t.count
		if frame := s.Layout.Channels * s.BitsPerCodedSample / 8; frame > 0 {
			t.count += int64(len(p.Data) / frame)
		} else {
			t.count = timeOf(s, t, avutil.RescaleTime(t.count, s.TimeBase, t.editRate.Inverse())+1)
		}
	default:
		p.DTS, p.PTS, p.Duration = t.count, t.count, 1
		t.count++
	}
}

// readAES3 reads audio in the format of the connection AES3. Each sample has 32 bits, and there are always 8 channels.
//
// Parameters:
//   - r: the file.
//   - p: receives the packet.
//   - s: the stream.
//   - size: the number of bytes in the file.
func readAES3(r *avformat.Reader, p *avcodec.Packet, s *avformat.Stream, size int) error {
	const (
		header, channels = 4, 8
		largest          = header + channels*4*1920 // One frame with 25 frames for each second.
	)
	used := s.Layout.Channels
	if size > largest || used > channels {
		return fmt.Errorf("an audio packet has %d bytes for %d channels: %w", size, used, avutil.ErrInvalidData)
	}
	if err := r.ReadPacket(p, size); err != nil {
		return err
	}
	written := 0
	for in := p.Data[min(header, len(p.Data)):]; len(in) > 0 && len(in) >= used*4; in = in[min(channels*4, len(in)):] {
		for c := range used {
			sample := binary.LittleEndian.Uint32(in[4*c:])
			if s.BitsPerCodedSample == 24 {
				sample >>= 4
				p.Data[written+2] = byte(sample >> 16)
			} else {
				sample >>= 12
			}
			binary.LittleEndian.PutUint16(p.Data[written:], uint16(sample))
			if written += 2; s.BitsPerCodedSample == 24 {
				written++
			}
		}
	}
	p.Data = p.Data[:written]
	return nil
}

// errCaptions is the error for captions that are not correct.
var errCaptions = fmt.Errorf("the captions are damaged: %w", avutil.ErrInvalidData)

// readCaptions reads the closed captions from the data between the pictures.
//
// Parameters:
//   - p: receives the packet. It is empty if the data has no captions.
//   - size: the number of bytes in the file.
func (d *demuxer) readCaptions(p *avcodec.Packet, size int64) error {
	const lineHeader, arrayHeader = 6, 8
	r := d.in.Reader
	for range r.Big16() {
		if size < lineHeader {
			return errCaptions
		}
		line := r.Big16()
		r.Byte() // The type of the wrapping.
		coding, samples := r.Byte(), r.Big16()
		size -= lineHeader + arrayHeader + int64(samples)
		// Captions are on the line 9 or 11, with 8 bits for each sample.
		if line != 9 && line != 11 || coding >= 7 && coding <= 9 {
			continue
		}
		if size < 0 {
			return errCaptions
		}
		r.Big64() // The number and the size of the samples.
		if kind, length := r.Big16(), int64(r.Byte()); kind == 0x6101 {
			return readCaptionPacket(r, p, length)
		}
	}
	return nil
}

// readCaptionPacket reads a packet of captions with its header.
//
// Parameters:
//   - r: the file.
//   - p: receives the packet.
//   - size: the size of the captions with their header.
func readCaptionPacket(r *avformat.Reader, p *avcodec.Packet, size int64) error {
	const (
		identifier, sectionCaptions, sectionFooter = 0x9669, 0x72, 0x74
		header, footer                             = 9, 4
	)
	if r.Big16() != identifier {
		return errCaptions
	}
	length := int(r.Byte())
	r.Big32() // The frame rate, the flags and the number of the packet.
	if r.Byte() != sectionCaptions {
		return errCaptions
	}
	data := int(r.Byte()&0x1F) * 3
	if err := r.ReadPacket(p, data); err != nil {
		return err
	}
	if length-header-footer < data {
		return errCaptions
	}
	r.Skip(size - header - footer - int64(data))
	if r.Byte() != sectionFooter {
		return errCaptions
	}
	return nil
}

// readEncrypted reads an encrypted packet. If the user did not give a key, the packet stays encrypted.
//
// Parameters:
//   - p: receives the packet.
//   - k: the part of the file.
func (d *demuxer) readEncrypted(p *avcodec.Packet, k klv) error {
	r, end := d.in.Reader, k.next
	if key := d.in.Key(); d.decrypter == nil && len(key) == aes.BlockSize {
		d.decrypter, _ = aes.NewCipher(key)
	}
	damaged := fmt.Errorf("encrypted data at %d: %w", k.offset, avutil.ErrInvalidData)
	context, err := readLength(r)
	if err != nil {
		return err
	}
	r.Skip(context)
	readLength(r)
	plain := r.Big64() // The number of bytes at the start that are not encrypted.
	readLength(r)
	k.key = readLabel(r)
	if !k.key.hasPrefix(&keyEssence, essenceKeySize) {
		return damaged
	}
	stream := d.findStream(&k)
	if stream < 0 {
		return damaged
	}
	readLength(r)
	original := r.Big64() // The size of the packet without padding.
	if original < plain {
		return damaged
	}
	// The data starts with a vector and with an encrypted text that shows if the key is correct.
	const vectors = 2 * aes.BlockSize
	size, err := readLength(r)
	if err != nil {
		return err
	}
	if size < vectors || uint64(size-vectors) < original || original > math.MaxInt32 || size-vectors > math.MaxInt32 {
		return damaged
	}
	var vector, check [aes.BlockSize]byte
	r.Read(vector[:])
	if r.Read(check[:]) < len(check) {
		return io.ErrUnexpectedEOF
	}
	var decrypter cipher.BlockMode
	if d.decrypter != nil {
		decrypter = cipher.NewCBCDecrypter(d.decrypter, vector[:])
		decrypter.CryptBlocks(check[:], check[:])
	}
	if string(check[:]) != "CHUKCHUKCHUKCHUK" {
		d.in.Warn("the key for the encrypted data is probably not correct")
	}
	if err := r.ReadPacket(p, int(size-vectors)); err != nil {
		return err
	}
	if uint64(len(p.Data)) < plain {
		return damaged
	}
	if encrypted := p.Data[plain:]; decrypter != nil {
		encrypted = encrypted[:len(encrypted)&^(aes.BlockSize-1)]
		decrypter.CryptBlocks(encrypted, encrypted)
	}
	p.Data = p.Data[:min(uint64(len(p.Data)), original)]
	p.Stream = stream
	r.SeekTo(end)
	return nil
}

// Seek implements [avformat.Seeker].
func (d *demuxer) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	t := d.tracks[s.Index]
	if t == nil {
		return nil
	}
	if s.Type == avcodec.Audio {
		time = avutil.RescaleTime(time, s.TimeBase, t.editRate.Inverse())
	}
	r := d.in.Reader
	if len(d.indexes) == 0 {
		// The bit rate gives an approximate position.
		rate := d.in.BitRate()
		if rate == 0 {
			return errNoPosition
		}
		time = max(time, 0)
		seconds := avutil.Rescale(time, int64(s.TimeBase.Num), int64(s.TimeBase.Den), avutil.RoundNearest)
		position := rate * seconds >> 3
		if err := r.SeekTo(position); err != nil {
			return err
		}
		d.present = klv{}
		d.in.SetNextTimes(s, time)
		d.setCounts(s, time, position)
		return nil
	}

	x := d.indexes[0]
	if x.indexSID != t.indexSID {
		// Use a stream to which the first index belongs.
		found := false
		for i, other := range d.tracks {
			if other != nil && other.indexSID == x.indexSID {
				time = avutil.RescaleTime(time, other.editRate, t.editRate)
				s, t, found = d.in.Streams[i], other, true
				break
			}
		}
		if !found {
			return errNoPosition
		}
	}
	if time = max(time, 0); len(x.shown) > 0 {
		// The first pictures on the display can need the first key frame, which is after them. Then start at the key frame.
		if first := x.times[0]; flags&avformat.SeekAny == 0 && flags&avformat.SeekBackward != 0 && first != avutil.NoTimestamp &&
			time < first && x.shown[first].Key {
			time = first
		}
		i := x.shown.Search(time, flags)
		if i < 0 {
			return errNoPosition
		}
		time = int64(i) + int64(x.reorder[i])
	} else {
		time = min(time, t.duration-1)
	}
	at, err := d.locate(x, time, t.editRate)
	if err != nil {
		return err
	}
	d.in.SetNextTimes(s, at.unit)
	present := klv{}
	if t.wrapping == wrappedClip {
		k := at.partition.firstEssence
		if at.position < k.start() || at.position >= k.next {
			return errNoPosition
		}
		present = k
	}
	d.present = present
	r.SeekTo(at.position)
	d.setCounts(s, at.unit, at.position)
	return nil
}

// setCounts sets the times of all streams after a seek operation.
//
// Parameters:
//   - s: the stream that has the edit unit.
//   - unit: the number of the edit unit.
//   - position: the new position in the file.
func (d *demuxer) setCounts(s *avformat.Stream, unit, position int64) {
	for i, t := range d.tracks {
		if t == nil {
			continue
		}
		present := unit
		if d.in.Streams[i] != s {
			if found, ok := d.unitAt(t, position); ok {
				present = found
			}
		}
		t.count = timeOf(d.in.Streams[i], t, present)
	}
}
