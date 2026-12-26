// The reader and the writer for the metadata of Dolby Vision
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

// Ported to Go from libavcodec/dovi_rpudec.c and libavcodec/dovi_rpuenc.c in FFmpeg 9.1.

package dovi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
)

// These are the largest numbers of blocks in an RPU.
const (
	mostStatic  = 7
	mostDynamic = 25
)

const (
	unitPrefix = 25   // The first byte of an RPU in an HEVC stream.
	endMark    = 0x80 // The last byte of an RPU.
	crcSize    = 4
)

// state contains the parts of the earlier pictures to which an RPU can refer.
type state struct {
	config   avcodec.DolbyVision
	mappings [mostID + 1]*Mapping
	color    *Color
	static   []Block
}

// Forget removes the earlier pictures. The program calls it when it goes to a different time, or after an error.
func (s *state) Forget() { *s = state{config: s.config} }

// offsetScale returns the denominator of the offsets for the colors.
//
// Parameters:
//   - profile: the profile of the stream.
func offsetScale(profile uint8) int {
	if profile == 4 {
		return 1 << 30
	}
	return 1 << 28
}

// profileOf finds the profile of an HEVC stream from an RPU. It is 0 if the function does not know it.
//
// Parameters:
//   - h: the header of the RPU.
func profileOf(h *Header) uint8 {
	switch {
	case h.Profile == 0 && h.FullRange:
		return 5
	case h.Profile != 1:
		return 0
	case !h.EnhancementSpatialResampling || h.NoResidual:
		return 8
	case h.Depth == 12:
		return 7
	}
	return 4
}

// Reader reads the metadata of the pictures of a stream.
type Reader struct {
	state
	warn func(text string)

	header  Header
	mapping *Mapping
	shown   *Color // The colors of the last picture. It can be usualColor.
	dynamic []Block
}

// NewReader makes a reader.
//
// Parameters:
//   - config: the configuration of the stream. It is zero if the program does not know it.
//   - warn: gets the messages.
func NewReader(config avcodec.DolbyVision, warn func(text string)) *Reader {
	return &Reader{state: state{config: config}, warn: warn}
}

// Forget removes the earlier pictures. The program calls it when it goes to a different time, or after an error.
func (r *Reader) Forget() { *r = *NewReader(r.config, r.warn) }

// Read reads the RPU of one picture. The result is nil if there is no metadata.
//
// Parameters:
//   - rpu: the RPU. In an HEVC stream, it is the contents of the unit without its header of 2 bytes. In an AV1 stream, it is the
//     metadata of the type T.35 after its codes.
func (r *Reader) Read(rpu []byte) (m *Metadata, err error) {
	if err := cbs.Try(func() { r.read(rpu) }); err != nil {
		r.Forget() // The next RPU cannot refer to parts that are not correct.
		return nil, fmt.Errorf("the RPU of Dolby Vision: %w", err)
	}
	if r.mapping == nil || r.shown == nil {
		return nil, nil
	}
	return &Metadata{
		Header: r.header, Mapping: *r.mapping, Color: *r.shown, Blocks: slices.Concat(r.static, r.dynamic),
	}, nil
}

// read reads one RPU and stops the coder at an error.
//
// Parameters:
//   - rpu: refer to [Reader.Read].
func (r *Reader) read(rpu []byte) {
	const shortest = 5
	if len(rpu) < shortest {
		cbs.NewReader(nil).Fail("it has only %d bytes", len(rpu))
	}
	c := cbs.NewReader(rpu)
	if r.config.Profile == profileAV1 {
		codeContainer(c, &rpu)
	} else {
		c.Fixed(8, "rpu_nal_prefix", unitPrefix)
		rpu = bytes.TrimRight(rpu[1:], "\x00")
	}
	c = cbs.NewReader(rpu)
	if kind := c.ReadBits(6, "rpu_type"); kind != usualType {
		r.warn(fmt.Sprintf("Unrecognized RPU type %d, ignoring", kind))
		return
	}
	h, p := &r.header, parts{}
	h.Type = usualType
	h.code(c, &p)

	profile := r.config.Profile
	if profile == 0 {
		profile = profileOf(h)
	}
	if profile == 5 && !h.NoResidual {
		c.Fail("the profile 5 does not permit an enhancement layer")
	}
	r.readMapping(c, p.sameMapping)
	if p.hasColor {
		r.readColor(c, offsetScale(profile), p.sameColor)
	} else {
		usual := usualColor
		r.shown, r.static, r.dynamic = &usual, nil, nil
	}
	checkEnd(c)
}

// readMapping reads the functions, or finds the earlier functions that the RPU uses.
//
// Parameters:
//   - c: the coder.
//   - same: true to use earlier functions.
func (r *Reader) readMapping(c *cbs.Coder, same bool) {
	id := 0
	c.UE("vdr_rpu_id", &id, 0, mostID)
	if same {
		if r.mapping = r.mappings[id]; r.mapping == nil {
			r.mapping = r.mappings[0]
		}
		if r.mapping == nil {
			c.Fail("it uses the functions %d, which do not exist", id)
		}
		return
	}
	m := &Mapping{ID: id}
	m.code(c, &r.header)
	r.mapping, r.mappings[id] = m, m
}

// readColor reads the colors and the blocks.
//
// Parameters:
//   - c: the coder.
//   - scale: refer to [offsetScale].
//   - same: true if the matrices and the static blocks do not change.
func (r *Reader) readColor(c *cbs.Coder, scale int, same bool) {
	const secondList = 3 + 1 + 8 + 32 + 8 // The fewest bits for a second list and the end of the RPU.
	if r.color == nil {
		r.color = &Color{}
	}
	r.color.code(c, scale, same)
	r.shown, r.dynamic = r.color, nil
	if !same {
		r.static = nil
	}
	r.readBlocks(c, 1, same)
	if c.Left() >= secondList {
		r.readBlocks(c, 2, same)
	}
}

// readBlocks reads a list of blocks.
//
// Parameters:
//   - c: the coder.
//   - version: the version of the list. Each version has different types of blocks.
//   - same: true if the static blocks do not change.
func (r *Reader) readBlocks(c *cbs.Coder, version int, same bool) {
	count := 0
	c.UE("num_ext_blocks", &count, 0, mostShort)
	align(c)
	for range count {
		size := 0
		c.UE("ext_block_length", &size, 0, mostShort)
		b := newBlock(int(c.ReadBits(8, "ext_block_level")))
		start := c.Position()
		if blockVersion(b) == version {
			codeBlock(c, b, size)
		} else {
			r.warn(fmt.Sprintf("The version %d of the Dolby Vision metadata does not have blocks of level %d", version, b.Number()))
		}
		rest := size*8 - (c.Position() - start)
		if rest < 0 {
			c.Fail("the block of level %d has only %d bytes", b.Number(), size)
		}
		for ; rest > 0; rest-- {
			c.ReadBits(1, "ext_block_reserved")
		}
		switch {
		case !isStatic(b.Number()):
			if r.dynamic = append(r.dynamic, b); len(r.dynamic) > mostDynamic {
				c.Fail("it has too many blocks")
			}
		case same:
			r.warn(fmt.Sprintf("Compressed DM RPU contains static extension block level %d", b.Number()))
		default:
			if r.static = append(r.static, b); len(r.static) > mostStatic {
				c.Fail("it has too many static blocks")
			}
		}
	}
}

// checkEnd finds the end mark after the checksum. FFmpeg does not examine the checksum. Some programs write a zero before it if the
// contents have a full number of bytes.
//
// Parameters:
//   - c: the coder.
func checkEnd(c *cbs.Coder) {
	canHaveZero := c.Aligned()
	align(c)
	rest := c.Rest()
	hasMark := func(position int) bool { return len(rest) > position && rest[position] == endMark }
	if !hasMark(crcSize) && !(canHaveZero && hasMark(crcSize+1) && rest[0] == 0) {
		c.Fail("it has no end mark")
	}
}

// codeContainer codes the format that an RPU has in an AV1 stream. The format comes from the metadata of AC-4, and all its elements
// except the size are constant.
//
// Parameters:
//   - c: the coder.
//   - rpu: the RPU.
func codeContainer(c *cbs.Coder, rpu *[]byte) {
	const (
		header        = 0x01BE6841
		protection    = 0x400
		least, most   = 6, 512
		bits, moreBit = 8, 1
	)
	c.Fixed(27, "emdf_header", header)
	size := len(*rpu)
	if c.Writing() {
		if size > 0xFF {
			c.WriteBits(bits, uint32(size>>bits-1))
			c.WriteBits(moreBit, 1)
		}
		c.WriteBits(bits, uint32(size&0xFF))
		c.WriteBits(moreBit, 0)
	} else {
		size = int(c.ReadBits(bits, "emdf_payload_size"))
		for c.ReadBits(moreBit, "emdf_payload_size") != 0 {
			size = (size+1)<<bits | int(c.ReadBits(bits, "emdf_payload_size"))
			c.Check("emdf_payload_size", size, 0, most)
		}
		c.Check("emdf_payload_size", size, least, most)
		*rpu = make([]byte, size) // The position is not at the start of a byte. Thus a copy is necessary.
	}
	c.Bytes("emdf_payload", *rpu, 0)
	c.Fixed(17, "emdf_protection", protection)
}

// Writer writes the metadata of the pictures of a stream.
type Writer struct{ state }

// NewWriter makes a writer.
//
// Parameters:
//   - config: the configuration of the stream.
func NewWriter(config avcodec.DolbyVision) *Writer { return &Writer{state{config: config}} }

// Write writes the RPU of one picture, without the prefix or the container of a codec.
//
// Parameters:
//   - m: the metadata.
//   - refer: true if the RPU can refer to earlier pictures. It must be false for a key frame.
func (w *Writer) Write(m *Metadata, refer bool) (rpu []byte, err error) {
	if err := cbs.Try(func() { rpu = w.write(m, refer) }); err != nil {
		w.Forget()
		return nil, fmt.Errorf("cannot write the RPU of Dolby Vision: %w", err)
	}
	return rpu, nil
}

// write writes one RPU and stops the coder at an error.
//
// Parameters:
//   - m, refer: refer to [Writer.Write].
func (w *Writer) write(m *Metadata, refer bool) []byte {
	c := cbs.NewWriter()
	if w.config.Profile == 0 {
		c.Stop(errors.New("the configuration of the stream has no profile"))
	}
	if m.Header.Type != usualType {
		c.Fail("the RPU has the type %d", m.Header.Type)
	}
	c.Check("vdr_rpu_id", m.Mapping.ID, 0, mostID)
	p := parts{hasColor: len(m.Blocks) > 0 || m.Color != usualColor}
	if refer {
		w.findSame(m, &p)
	}
	id := m.Mapping.ID
	if w.config.MetadataPacking != PackingExtended {
		// The other functions are not necessary, because no RPU can refer to them.
		stored := w.mappings[id]
		clear(w.mappings[:])
		w.mappings[id] = stored
	}

	c.WriteBits(6, usualType)
	header, mapping, color := m.Header, m.Mapping, m.Color // The coder can change them.
	header.code(c, &p)
	c.UE("vdr_rpu_id", &id, 0, mostID)
	if !p.sameMapping {
		mapping.code(c, &header)
		w.mappings[id] = &mapping
	}
	if p.hasColor {
		color.code(c, offsetScale(w.config.Profile), p.sameColor)
		w.color = &color
		w.writeBlocks(c, m.Blocks, p.sameColor)
	} else {
		w.static = nil
	}
	data := c.Take()
	data = binary.BigEndian.AppendUint32(data, crc.IEEE32.Update(0xFFFFFFFF, data))
	return append(data, endMark)
}

// findSame finds the parts that are the same as in the earlier pictures.
//
// Parameters:
//   - m: the metadata.
//   - p: the parts of the RPU.
func (w *Writer) findSame(m *Metadata, p *parts) {
	id := m.Mapping.ID
	switch w.config.MetadataPacking {
	case PackingNone:
		return
	case PackingLimited, PackingExtended:
		canRefer := id == 0 || w.config.MetadataPacking == PackingExtended
		p.sameMapping = canRefer && w.mappings[id] != nil && *w.mappings[id] == m.Mapping
	}
	if !p.hasColor || w.color == nil {
		return
	}
	last := *w.color
	last.ID, last.SceneRefresh = m.Color.ID, m.Color.SceneRefresh // The RPU always contains these elements.
	p.sameColor = last == m.Color && sameStatic(w.static, m.Blocks)
}

// sameStatic tells if a list contains the same static blocks as before. The order is not important.
//
// Parameters:
//   - before: the static blocks before.
//   - blocks: all blocks of the new picture.
func sameStatic(before, blocks []Block) bool {
	rest := slices.Clone(before)
	for _, b := range blocks {
		if !isStatic(b.Number()) {
			continue
		}
		i := slices.IndexFunc(rest, func(other Block) bool { return reflect.DeepEqual(b, other) })
		if i < 0 {
			return false
		}
		rest = slices.Delete(rest, i, i+1)
	}
	return len(rest) == 0
}

// writeBlocks writes the two lists of blocks.
//
// Parameters:
//   - c: the coder.
//   - blocks: the blocks.
//   - same: true if the static blocks do not change. Then the function does not write them.
func (w *Writer) writeBlocks(c *cbs.Coder, blocks []Block, same bool) {
	var lists [2][]Block
	var static []Block
	for _, b := range blocks {
		version := blockVersion(b)
		if version == 0 {
			c.Fail("the block has the level %d, which the program does not know", b.Number())
		}
		if isStatic(b.Number()) {
			if static = append(static, b); same {
				continue
			}
		}
		lists[version-1] = append(lists[version-1], b)
	}
	if len(static) > mostStatic || len(blocks)-len(static) > mostDynamic {
		c.Fail("it has too many blocks")
	}
	w.static = static
	for i, list := range lists {
		count := len(list)
		if i > 0 && count == 0 {
			return
		}
		c.UE("num_ext_blocks", &count, 0, mostStatic+mostDynamic)
		align(c)
		for _, b := range list {
			size := blockSize(b)
			c.UE("ext_block_length", &size, 0, mostShort)
			c.WriteBits(8, uint32(b.Number()))
			start := c.Position()
			codeBlock(c, b, size)
			for rest := size*8 - (c.Position() - start); rest > 0; rest-- {
				c.WriteBits(1, 0)
			}
		}
	}
}

// These are the codes of the metadata of the type T.35 that contain an RPU in an AV1 stream.
const (
	CountryUSA   = 0xB5
	ProviderCode = "\x00\x3B" + "\x00\x00\x08\x00" // Dolby, and the type of the data.
)

// Pack adds the parts that an RPU has in a stream, in the form for [Reader.Read].
//
// Parameters:
//   - rpu: the RPU from [Writer.Write].
//   - profile: the profile of the stream.
func Pack(rpu []byte, profile uint8) []byte {
	if profile != profileAV1 {
		return append([]byte{unitPrefix}, rpu...)
	}
	c := cbs.NewWriter()
	codeContainer(c, &rpu)
	for !c.Aligned() {
		c.WriteBits(1, 1)
	}
	return c.Take()
}
