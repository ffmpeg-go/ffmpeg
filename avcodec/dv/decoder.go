// Decoder for DV video
// Copyright (c) 2002 Fabrice Bellard
// Copyright (c) 2004 Roman Shaposhnik
// Copyright (c) 2006 Daniel Maas <dmaas@maasdigital.com>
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

// Ported to Go from libavcodec/dvdec.c in FFmpeg 9.1.

package dv

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	picture.Register(avcodec.Descriptor{Name: "dvvideo", LongName: "DV (Digital Video)", Options: []string{"threads"}}, openDecoder)
}

// decoder makes pictures from DV frames.
type decoder struct {
	picture.Base
	threads  picture.Threads
	profile  *Profile
	segments []segment
	factors  factorTable
	codes    *bitio.VLC
}

// openDecoder makes a decoder.
//
// Parameters: refer to [avcodec.DecoderDescriptor].
func openDecoder(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error) {
	d := &decoder{Base: picture.NewBase(stream), threads: picture.ReadThreads(options), codes: coefficientCodes()}
	d.Stream.Color.Location = avutil.ChromaTopleft
	return d, nil
}

// isHD tells if the frames have high resolution.
func (p *Profile) isHD() bool { return p.Type&0x10 != 0 }

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	const (
		video        = 5*blockSize + 48 // The position of the first pack with information about the video.
		videoControl = 0x61             // The type of the pack after it.
	)
	data := packet.Data
	if p := d.findProfile(data); p == nil || len(data) < p.FrameSize {
		return nil, picture.Invalid("header")
	} else if p != d.profile {
		d.setProfile(p)
	}
	p := d.profile
	if err := d.SetSize(p.Width, p.Height); err != nil {
		return nil, err
	}
	control := data[video+5:]
	hasControl := control[0] == videoControl
	if hasControl {
		d.Stream.SampleAspect = p.Aspects[0]
		if shape := control[2] & 7; shape == 2 || shape == 7 && data[4]&7 == 0 {
			d.Stream.SampleAspect = p.Aspects[1]
		}
	}
	f, err := d.NewFrame()
	if err != nil {
		return nil, err
	}
	switch flags := control[3]; {
	case !hasControl || p.Height == 720:
	case p.Height == 1080:
		f.Interlaced, f.TopFieldFirst = true, flags&0x40 != 0
	default:
		f.Interlaced, f.TopFieldFirst = flags&0x10 != 0, flags&0x40 == 0
	}
	d.threads.Each(len(d.segments), func(i int) {
		s := segmentReader{decoder: d}
		s.decode(f, data, &d.segments[i])
	})
	return f, nil
}

// findProfile finds the profile of a frame. The result is nil if there is no profile.
//
// Parameters:
//   - data: the frame.
func (d *decoder) findProfile(data []byte) *Profile {
	if len(data) > typePosition && data[typePosition]&0x1f == 0x1f && d.Tag() == "SL25" && d.Stream.Width == 720 && d.Stream.Height == 576 {
		return FindProfile(720, 576, avutil.PixelFormatYUV411P, avutil.Rational{})
	}
	return FrameProfile(d.profile, data)
}

// setProfile changes the profile of the stream.
//
// Parameters:
//   - p: the profile.
func (d *decoder) setProfile(p *Profile) {
	d.profile, d.segments = p, p.segments()
	d.Stream.PixelFormat, d.Stream.FrameRate = p.Format, p.TimeBase.Inverse()
	d.Stream.BitRate = avutil.RescaleTime(int64(p.FrameSize), avutil.Rational{Num: 8, Den: 1}, p.TimeBase)
	switch {
	case !p.isHD():
		d.factors = standardFactors()
	case p.Height == 720:
		d.factors = factors720()
	default:
		d.factors = factors1080()
	}
}

// mostBlocks is the largest number of blocks in a macroblock.
const mostBlocks = 8

// segmentReader decodes a video segment.
type segmentReader struct {
	*decoder
	blocks [segmentSize][mostBlocks]block
	// hasFields tells for each macroblock with high resolution if its blocks have the rows of one field.
	hasFields [segmentSize]bool

	isDamaged      bool              // The function read must not use the bits that the macroblocks share.
	damagedMembers [segmentSize]bool // The function read must not use the bits that the blocks of these macroblocks share.
	memberBits     [segmentSize * blockSize]byte
	sharedBits     [segmentSize * blockSize]byte
}

// block has the state of a block. Its bits can be in three different parts of the segment.
type block struct {
	coefficients blocks.Block
	factors      *[64]uint32
	order        *[64]uint8
	isMixed      bool // The block has separate coefficients for two fields.
	at           int  // The position of the last coefficient. It is at least 64 after the last code.

	// These are the bits from the start of a code that continues in a different part. The first bit is the highest one.
	pending     uint64
	pendingSize int
}

// isComplete tells if the block has all of its coefficients.
func (b *block) isComplete() bool { return b.at >= len(b.coefficients) }

// isDamaged tells if the coefficients do not end with the correct code.
func (b *block) isDamaged() bool { return b.isComplete() && b.at < endRun }

// readCoefficients reads coefficients until the end of the block or of the data.
//
// Parameters:
//   - r: the bitstream.
//   - end: the position after the last bit.
//   - codes: the codes for the coefficients.
func (b *block) readCoefficients(r *bitio.Reader, end int, codes *bitio.VLC) {
	const weightBits = 14
	for {
		bits := b.pending | r.Window()>>b.pendingSize
		symbol, size := codes.Find(bits)
		if left := end - r.Position() + b.pendingSize; size > left {
			r.SetPosition(end)
			b.pending, b.pendingSize = bits&^(math.MaxUint64>>left), left
			return
		}
		r.Skip(size - b.pendingSize)
		b.pending, b.pendingSize = 0, 0
		if b.at += int(symbol >> levelBits); b.at >= len(b.order) {
			return
		}
		level := symbol&(1<<levelBits-1) - levelStart
		b.coefficients[b.order[b.at]] = int16((uint32(level)*b.factors[b.at] + 1<<(weightBits-1)) >> weightBits)
	}
}

// moveBits writes the remaining bits of a reader.
//
// Parameters:
//   - w: gets the bits.
//   - r: the bitstream.
//   - end: the position after the last bit.
func moveBits(w *bitio.Writer, r *bitio.Reader, end int) {
	for left := end - r.Position(); left > 0; left = end - r.Position() {
		n := min(left, 32)
		w.Bits(n, r.Bits(n))
	}
}

// decode decodes a video segment and writes its pixels.
//
// Parameters:
//   - f: gets the pixels.
//   - data: the frame.
//   - s: the segment.
func (r *segmentReader) decode(f *avutil.Frame, data []byte, s *segment) {
	bits := data[s.offset*blockSize:][:segmentSize*blockSize]
	if r.read(bits); r.isDamaged {
		r.read(bits) // The function now ignores the shared bits, because these can be from a different block.
	}
	for m, place := range s.places {
		if r.profile.Height == 720 && data[1]&0x0c == 0 { // The macroblocks of this half of the frame have different rows.
			if place.y > 17 {
				place.y -= 18
			} else {
				place.y += 72
			}
		}
		r.write(f, m, place)
	}
}

// read reads the coefficients of a segment. If the function finds damaged data, it sets the fields for this. Then the caller calls
// the function again.
//
// Parameters:
//   - data: the macroblocks.
func (r *segmentReader) read(data []byte) {
	const damagedStatus = 0x0e
	shared := bitio.NewWriter(r.sharedBits[:])
	status := data[3] >> 4
	for m := range r.blocks {
		member := data[m*blockSize:][:blockSize]
		if s := member[3] >> 4; s == damagedStatus || s != status {
			r.isDamaged = true
		}
		// Each block uses its own bits first. The bits after the last code are for the other blocks of the macroblock.
		unused := bitio.NewWriter(r.memberBits[:])
		r.readBlocks(m, member, &unused)
		if r.damagedMembers[m] {
			continue
		}
		end := unused.Len()
		bits := bitio.NewReader(unused.Bytes())
		if r.continueBlocks(m, &bits, end) {
			moveBits(&shared, &bits, end) // These bits are for the other macroblocks.
		}
	}
	end := shared.Len()
	bits := bitio.NewReader(shared.Bytes())
	for m := range r.blocks {
		for j := range r.profile.Blocks {
			b := &r.blocks[m][j]
			if !b.isComplete() && bits.Position() < end && !r.isDamaged {
				b.readCoefficients(&bits, end, r.codes)
			}
			r.isDamaged = r.isDamaged || b.isDamaged()
		}
	}
}

// readBlocks reads the parts of a macroblock that each of its blocks has.
//
// Parameters:
//   - m: the number of the macroblock.
//   - data: the macroblock.
//   - unused: gets the bits that the blocks do not use.
func (r *segmentReader) readBlocks(m int, data []byte, unused *bitio.Writer) {
	const header = 4
	quantizer := int(data[3] & 0x0f)
	r.hasFields[m] = false
	bits := bitio.NewReader(data)
	start := header * 8
	for j := range r.profile.Blocks {
		b := &r.blocks[m][j]
		*b = block{order: &blocks.Zigzag}
		bits.SetPosition(start)
		start += r.profile.BlockBits[j]

		const middle = 1024 // The transform does not add the middle of the range of the pixels.
		b.coefficients[0] = int16(bits.Signed(9)*4 + middle)
		hasFields, class := bits.Flag(), int(bits.Bits(2))
		if r.profile.isHD() {
			r.hasFields[m] = r.hasFields[m] || j == 0 && hasFields
			part := 0
			if j >= 4 {
				part = classes
			}
			b.factors = &r.factors[(part+class)*quantizersHD+quantizer]
		} else {
			part := 0
			if hasFields {
				b.isMixed, b.order, part = true, &fieldOrder, 1
			}
			if class == classes-1 {
				part += 2
			}
			b.factors = &r.factors[part*quantizers+quantizer+[classes]int{6, 3, 0, 1}[class]]
		}
		b.readCoefficients(&bits, start, r.codes)
		if b.isComplete() {
			moveBits(unused, &bits, start)
		}
		r.checkBlock(m, b)
	}
}

// checkBlock remembers if a block is damaged.
//
// Parameters:
//   - m: the number of the macroblock.
//   - b: the block.
func (r *segmentReader) checkBlock(m int, b *block) {
	if b.isDamaged() {
		r.isDamaged, r.damagedMembers[m] = true, true
	}
}

// continueBlocks reads the remaining coefficients of a macroblock from the bits that its blocks share. The result is false if a block
// needs more bits.
//
// Parameters:
//   - m: the number of the macroblock.
//   - bits: the shared bits.
//   - end: the position after the last bit.
func (r *segmentReader) continueBlocks(m int, bits *bitio.Reader, end int) bool {
	for j := range r.profile.Blocks {
		b := &r.blocks[m][j]
		if b.isComplete() || bits.Position() >= end {
			continue
		}
		if b.readCoefficients(bits, end, r.codes); !b.isComplete() {
			return false
		}
		r.checkBlock(m, b)
	}
	return true
}

// write writes the pixels of a block.
//
// Parameters:
//   - dst: the pixels.
//   - stride: the distance between two rows.
func (b *block) write(dst []byte, stride int) {
	if b.isMixed {
		blocks.WriteFields(dst, stride, &b.coefficients)
	} else {
		blocks.Inverse.Best(&b.coefficients)
		blocks.Write.Best(dst, stride, &b.coefficients)
	}
}

// write writes the pixels of a macroblock.
//
// Parameters:
//   - f: gets the pixels.
//   - m: the number of the macroblock.
//   - place: its position.
func (r *segmentReader) write(f *avutil.Frame, m int, place position) {
	const pixels = 8 // The width and the height of a block.
	p, hasFields := r.profile, r.hasFields[m]
	isLast := place.y == lastRow1080
	is411 := p.Format == avutil.PixelFormatYUV411P
	isRight411 := is411 && place.x >= 88 // The macroblock has two rows of blocks, and not one.
	shiftX, shiftY := 1, 0
	if is411 {
		shiftX = 2
	} else if p.Format == avutil.PixelFormatYUV420P {
		shiftY = 1
	}

	// Each plane has a group of blocks. The sequence of the planes is Y, Cr, Cb.
	list := r.blocks[m][:p.Blocks]
	for _, plane := range [...]int{0, 2, 1} {
		stride, x, y, count := f.Linesize[plane], place.x, place.y, 4
		if plane != 0 {
			x, y, count = x>>shiftX, y>>shiftY, (p.Blocks-4)/2
		}
		dst := f.Data[plane][(y*stride+x)*pixels:]
		group := list[:count]
		list = list[count:]
		switch {
		case isLast && hasFields:
			writeLastRow(dst, stride, group)
		case isRight411 && plane != 0:
			writeRight411(dst, stride, &group[0])
		case p.Format == avutil.PixelFormatYUV422P && !p.isHD() && plane == 0:
			group[0].write(dst, stride) // The blocks 1 and 3 do not have pixels.
			group[2].write(dst[pixels:], stride)
		case hasFields:
			// The blocks of the second row have the second field.
			columns := max(count/2, 1)
			for i := range group {
				group[i].write(dst[i/columns*stride+i%columns*pixels:], 2*stride)
			}
		default:
			columns := max(count/2, 1)
			if isLast || is411 && !isRight411 {
				columns = count
			}
			for i := range group {
				group[i].write(dst[(i/columns*stride+i%columns)*pixels:], stride)
			}
		}
	}
}

// writeRight411 writes a chroma block at the right side of a picture with 4:1:1 sampling. The right half of the block is below the
// left half in the picture.
//
// Parameters:
//   - dst: the pixels.
//   - stride: the distance between two rows.
//   - b: the block.
func writeRight411(dst []byte, stride int, b *block) {
	const size, half = 8, 4
	var pixels [size * size]byte
	b.write(pixels[:], size)
	for y := range size {
		row := pixels[y*size:][:size]
		copy(dst[y*stride:], row[:half])
		copy(dst[(y+size)*stride:], row[half:])
	}
}

// writeLastRow writes blocks into the last row of macroblocks of a picture with 1080 rows. This row has only half of the usual height.
// The first half of the blocks has the first field. The lower half of a block is to the right of the upper halves.
//
// Parameters:
//   - dst: the pixels.
//   - stride: the distance between two rows.
//   - group: the blocks.
func writeLastRow(dst []byte, stride int, group []block) {
	const size, half = 8, 4
	columns := len(group) / 2
	for i := range group {
		var pixels [size * size]byte
		group[i].write(pixels[:], size)
		field := dst[i/columns*stride+i%columns*size:]
		for y := range half {
			copy(field[2*y*stride:], pixels[y*size:][:size])
			copy(field[2*y*stride+columns*size:], pixels[(y+half)*size:][:size])
		}
	}
}
