// Demuxers for the files of samplers and programs for sound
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

// Ported to Go from libavformat/epafdec.c, libavformat/pvfdec.c, libavformat/nistspheredec.c, libavformat/soxdec.c, libavformat/hcom.c, libavformat/sdsdec.c, libavformat/sdxdec.c and libavformat/dauddec.c in FFmpeg 9.1.

// Package recorder reads and writes the audio files of sound recorders, telephones, samplers and other devices and programs that make sound.
// Most of these files contain uncompressed audio after a header.
package recorder

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

func init() {
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "epaf", LongName: "Ensoniq Paris Audio File", Extensions: []string{"paf", "fap"}},
		GenericIndex: true,
	}, probeEPAF, openEPAF)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "pvf", LongName: "PVF (Portable Voice Format)", Extensions: []string{"pvf"}},
		GenericIndex: true,
	}, probePVF, openPVF)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "nistsphere", LongName: "NIST SPeech HEader REsources", Extensions: []string{"nist", "sph"}},
		GenericIndex: true,
	}, probeNIST, openNIST)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "sox", LongName: "SoX (Sound eXchange) native"},
	}, probeSoX, openSoX)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "hcom", LongName: "Macintosh HCOM"},
	}, probeHCOM, openHCOM)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "sds", LongName: "MIDI Sample Dump Standard", Extensions: []string{"sds"}},
		GenericIndex: true,
	}, probeSDS, openSDS)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "sdx", LongName: "Sample Dump eXchange", Extensions: []string{"sdx"}},
		GenericIndex: true,
	}, probeSDX, openSDX)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "daud", LongName: "D-Cinema audio", Extensions: []string{"302", "daud"}},
	}, nil, openDAUD)
}

var little, big = binary.LittleEndian, binary.BigEndian

// pcmCodec returns the codec for samples with a sign, or [avcodec.None].
//
// Parameters:
//   - bits: the number of bits of a sample.
//   - order: the order of the bytes.
func pcmCodec(bits int, order binary.ByteOrder) avcodec.ID {
	size, suffix := (bits+7)/8, "le"
	if order == big {
		suffix = "be"
	}
	switch {
	case bits <= 0:
		return avcodec.None
	case size == 1:
		return "pcm_s8"
	case size <= 4, size == 8:
		return avcodec.ID("pcm_s" + strconv.Itoa(8*size) + suffix)
	}
	return avcodec.None
}

func probeEPAF(start audiofile.Head) int {
	order := start.Has(0, "fap ") && start.Number(little, 8) == 1 || start.Has(0, " paf") && start.Number(little, 8) == 0
	if order && start.Number(little, 4) == 0 && start.Number(little, 12) != 0 && start.Number(little, 20) != 0 {
		return avformat.ProbeScoreMax / 4 * 3
	}
	return 0
}

func openEPAF(f *audiofile.File) error {
	f.Skip(4)
	zero, order := f.Unsigned(), f.Unsigned()
	if zero != 0 || order > 1 {
		return fmt.Errorf("the start of the header is not correct: %w", avutil.ErrInvalidData)
	}
	if order == 0 {
		f.Order = big
	}
	if err := f.ReadRate(); err != nil {
		return err
	}
	codec := f.Unsigned()
	if err := f.SetChannels(f.Int(), audiofile.MostChannels); err != nil {
		return err
	}
	switch codec {
	case 0:
		f.Format.ID = pcmCodec(16, f.Order)
	case 2:
		f.Format.ID = "pcm_s8"
	default:
		return fmt.Errorf("the codec %d: %w", codec, avutil.ErrInvalidData)
	}
	f.Format.BitsPerCodedSample = f.Format.ID.BitsPerSample()
	f.Format.BlockAlign, f.PCM = f.Format.BitsPerCodedSample/8*f.Format.Layout.Channels, audiofile.PCM
	return f.Skip(2024)
}

func probePVF(start audiofile.Head) int {
	if start.Has(0, "PVF1\n") {
		return avformat.ProbeScoreMax
	}
	return 0
}

func openPVF(f *audiofile.File) error {
	f.Skip(5)
	var channels, rate, bits int
	if cscan.Scan(f.Line(31), "%d %d %d", &channels, &rate, &bits) != 3 || rate <= 0 || bits <= 0 || bits > math.MaxInt32/audiofile.MostChannels {
		return fmt.Errorf("the line with the format is not correct: %w", avutil.ErrInvalidData)
	}
	if err := f.SetChannels(channels, audiofile.MostChannels); err != nil {
		return err
	}
	f.Format.SampleRate, f.Format.ID, f.Format.BitsPerCodedSample = rate, pcmCodec(bits, big), bits
	f.Format.BlockAlign, f.PCM = bits*channels/8, audiofile.PCM
	return nil
}

func probeNIST(start audiofile.Head) int {
	if start.Has(0, "NIST_1A\n") {
		return avformat.ProbeScoreMax
	}
	return 0
}

// openNIST reads the lines of the header. Each line has a name, a type and a value.
//
// Parameters:
//   - f: the file.
func openNIST(f *audiofile.File) error {
	const longest = 255
	f.Line(longest)
	size := 0
	if cscan.Scan(f.Line(longest), "%d", &size) != 1 || size <= 0 {
		return fmt.Errorf("the size of the header is not known: %w", avutil.ErrInvalidData)
	}
	h := nist{coding: "pcm", order: little}
	for !f.EOF() {
		line := f.Line(longest)
		if f.Tell() >= int64(size) {
			break
		}
		if strings.HasPrefix(line, "end_head") {
			h.finish(f)
			f.Skip(int64(size) - f.Tell())
			return nil
		}
		if err := h.readLine(f, line); err != nil {
			return err
		}
	}
	return fmt.Errorf("the header has no end: %w", avutil.ErrInvalidData)
}

// nist contains the values in the header of a NIST file that need other values.
type nist struct {
	coding string
	order  binary.ByteOrder
	bytes  int // The number of bytes of a sample.
}

// readLine reads a line of the header.
//
// Parameters:
//   - f: the file. It receives the value.
//   - line: the line.
func (h *nist) readLine(f *audiofile.File, line string) error {
	const (
		notSpace  = "[^ \t\n\v\f\r]"
		skipNames = " %*" + notSpace + " %*" + notSpace + " " // The name of the value and its type.
		text      = "%31" + notSpace
	)
	number := func(value any) { cscan.Scan(line, skipNames+"%d", value) } // A value that is not correct has no effect.
	is := func(name string) bool { return strings.HasPrefix(line, name) }
	p := &f.Format
	switch {
	case is("channel_count"):
		number(&p.Layout.Channels)
		return f.SetChannels(p.Layout.Channels, math.MaxInt16)
	case is("sample_byte_format"):
		format := ""
		cscan.Scan(line, skipNames+text, &format)
		switch strings.ToLower(format) {
		case "", "01":
			h.order = little
		case "10":
			h.order = big
		case "mu-law":
			p.ID = avcodec.PCMMulaw
		case "1":
		default:
			return fmt.Errorf("the order of the bytes is %q: %w", format, avutil.ErrUnsupported)
		}
	case is("sample_coding"):
		cscan.Scan(line, skipNames+text, &h.coding)
	case is("sample_count"):
		number(&f.Duration)
	case is("sample_n_bytes"):
		if number(&h.bytes); h.bytes < 0 || h.bytes > math.MaxInt16/8 {
			return fmt.Errorf("a sample has %d bytes: %w", h.bytes, avutil.ErrInvalidData)
		}
	case is("sample_rate"):
		number(&p.SampleRate)
	case is("sample_sig_bits"):
		if number(&p.BitsPerCodedSample); p.BitsPerCodedSample <= 0 || p.BitsPerCodedSample > math.MaxInt16 {
			return fmt.Errorf("a sample has %d bits: %w", p.BitsPerCodedSample, avutil.ErrInvalidData)
		}
	default:
		name, value := "", ""
		if cscan.Scan(line, " "+text+" %*"+notSpace+" "+text, &name, &value) != 2 {
			f.In.Warn(fmt.Sprintf("the line %q of the header is not correct", strings.TrimSpace(line)))
			return nil
		}
		old, _ := f.In.Metadata.Get(name)
		f.In.Metadata.Set(name, old+value)
	}
	return nil
}

// finish sets the codec and the size of a sample after the last line of the header.
//
// Parameters:
//   - f: the file.
func (h *nist) finish(f *audiofile.File) {
	const shorten = "pcm,embedded-shorten"
	p := &f.Format
	if p.BitsPerCodedSample == 0 {
		p.BitsPerCodedSample = 8 * h.bytes
	}
	switch coding := strings.ToLower(h.coding); {
	case coding == "pcm":
		if p.ID == "" {
			p.ID = pcmCodec(p.BitsPerCodedSample, h.order)
		}
	case coding == "alaw":
		p.ID = avcodec.PCMAlaw
	case coding == "ulaw", coding == "mu-law":
		p.ID = avcodec.PCMMulaw
	case strings.HasPrefix(coding, shorten):
		p.ID, p.Extradata = "shorten", []byte{1}
	default:
		f.In.Warn(fmt.Sprintf("the codec %q is not in the port", h.coding))
	}
	p.BlockAlign, f.PCM = p.BitsPerCodedSample*p.Layout.Channels/8, audiofile.PCM
}

func probeSoX(start audiofile.Head) int {
	if (start.Has(0, ".SoX") || start.Has(0, "XoS.")) && start.Number(little, 4) != 0 && start.Number(little, 24) != 0 {
		return avformat.ProbeScoreMax
	}
	return 0
}

func openSoX(f *audiofile.File) error {
	const fixed = 28 // The number of bytes before the comment.
	if f.Tag() == "XoS." {
		f.Order = big
	}
	size := f.Unsigned()
	f.Skip(8) // The number of samples.
	rate, channels, comment := math.Float64frombits(f.Uint64(f.Order)), f.Int(), f.Unsigned()
	if !(rate > 0 && rate <= math.MaxInt32) {
		return fmt.Errorf("the sample rate is %f: %w", rate, avutil.ErrInvalidData)
	}
	if fraction := rate - math.Floor(rate); fraction != 0 {
		f.In.Warn(fmt.Sprintf("the demuxer ignores the fraction %f of the sample rate", fraction))
	}
	if (size+4)%8 != 0 || int64(size) < fixed+int64(comment) {
		return fmt.Errorf("the header has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	if err := f.SetChannels(channels, math.MaxUint16); err != nil {
		return err
	}
	if comment > 0 {
		text, err := f.Bytes(int64(comment))
		if err != nil {
			return fmt.Errorf("the comment is too short: %w", avutil.ErrInvalidData)
		}
		value, _, _ := strings.Cut(string(text), "\x00")
		f.In.Metadata.Set("comment", value)
	}
	f.Skip(int64(size - fixed - comment))
	p := &f.Format
	p.ID, p.SampleRate, p.BitsPerCodedSample, p.BlockAlign = pcmCodec(32, f.Order), int(rate), 32, 4*channels
	p.BitRate, f.PCM = 32*int64(channels)*int64(p.SampleRate), audiofile.PCM
	return nil
}

func probeHCOM(start audiofile.Head) int {
	if start.Has(65, "FSSD") && start.Has(128, "HCOM") {
		return avformat.ProbeScoreMax
	}
	return 0
}

// openHCOM reads the header of a file of the Macintosh, and the table for its Huffman codes.
//
// Parameters:
//   - f: the file.
func openHCOM(f *audiofile.File) error {
	f.Order = big
	f.Skip(140) // The header of the file, and the sizes.
	method, divisor, entries := f.Unsigned(), f.Unsigned(), f.Big16()
	if method > 1 || divisor == 0 || divisor > 4 {
		return fmt.Errorf("the compression %d with the divisor %d: %w", method, divisor, avutil.ErrInvalidData)
	}
	table, err := f.Bytes(4 * int64(entries))
	if err != nil {
		return fmt.Errorf("the table is too short: %w", avutil.ErrInvalidData)
	}
	f.Skip(1)
	p := &f.Format
	p.Extradata = append(big.AppendUint32(big.AppendUint16(nil, entries), method), table...)
	p.Extradata = append(p.Extradata, f.Byte())
	p.ID, p.Layout.Channels, p.SampleRate, p.BitsPerCodedSample, p.BlockAlign = "hcom", 1, 22050/int(divisor), 8, 4
	f.PCM = audiofile.PCMPackets
	return nil
}

func probeSDS(start audiofile.Head) int {
	if len(start) > 20 && start.Number(big, 0) == 0xF07E0001 && start[20] == 0xF7 && start[6] >= 8 && start[6] <= 28 {
		return avformat.ProbeScoreExtension
	}
	return 0
}

// openSDS reads the header of a file with MIDI messages. All bytes of a message have only 7 bits of data.
//
// Parameters:
//   - f: the file.
func openSDS(f *audiofile.File) error {
	const (
		header  = 21
		message = 127 // The number of bytes of a message with samples.
	)
	f.Skip(6)
	bits := f.Byte()
	if bits < 8 || bits > 28 {
		return fmt.Errorf("a sample has %d bits: %w", bits, avutil.ErrInvalidData)
	}
	size := min(int(bits)/7+1, 4) // The number of bytes of a sample in the file.
	period := int(f.Byte()&0x7F) | int(f.Byte()&0x7F)<<7 | int(f.Byte()&0x7F)<<14
	f.Format.ID, f.Format.Layout.Channels, f.Format.SampleRate = "pcm_u32le", 1, 16000
	if period != 0 {
		f.Format.SampleRate = 1000000000 / period
	}
	f.Skip(11)
	f.Duration = (f.Size() - header) / message * int64(120/size)
	f.ReadBlock = func(p *avcodec.Packet) error { return readSDS(f, p, size) }
	return nil
}

// readSDS reads a message with samples.
//
// Parameters:
//   - f: the file.
//   - p: receives the packet. Its samples have 32 bits.
//   - size: the number of bytes of a sample in the file.
func readSDS(f *audiofile.File, p *avcodec.Packet, size int) error {
	if f.EOF() {
		return io.EOF
	}
	position := f.Tell()
	start := f.Big16()
	f.Skip(3)
	var data [120]byte
	read := f.Read(data[:])
	f.Skip(1) // The checksum.
	if start != 0xF07E || f.Byte() != 0xF7 {
		return fmt.Errorf("a message is not correct: %w", avutil.ErrInvalidData)
	}
	if read == 0 {
		return io.EOF
	}
	p.Allocate(len(data) / size * 4)
	for i := 0; i < len(data); i += size {
		sample := uint32(0)
		for j, b := range data[i : i+size] {
			sample |= uint32(b) << (25 - 7*j)
		}
		if size == 2 { // FFmpeg adds these bytes. The result is different only if the highest bit of a byte is set.
			sample = uint32(data[i])<<25 + uint32(data[i+1])<<18
		}
		little.PutUint32(p.Data[i/size*4:], sample)
	}
	p.Position = position
	return nil
}

func probeSDX(start audiofile.Head) int {
	if start.Has(0, "SDX:") {
		return avformat.ProbeScoreExtension
	}
	return 0
}

func openSDX(f *audiofile.File) error {
	f.Skip(4)
	for !f.EOF() && f.Byte() != 0x1A {
	}
	if version := f.Byte(); version != 1 {
		return fmt.Errorf("version %d of the format: %w", version, avutil.ErrInvalidData)
	}
	f.Skip(int64(f.Byte()))
	f.Skip(4)
	bits := int(f.Byte())
	switch bits {
	case 8:
		f.Format.ID = "pcm_u8"
	case 16, 24, 32:
		f.Format.ID = avcodec.ID("pcm_u" + strconv.Itoa(bits) + "le")
	default:
		return fmt.Errorf("a sample has %d bits: %w", bits, avutil.ErrInvalidData)
	}
	f.Format.SampleRate, f.Format.Layout.Channels, f.Format.BlockAlign = f.Int(), 1, bits/8
	f.Skip(16)
	f.NoRate, f.PCM = true, audiofile.PCM
	return nil
}

func openDAUD(f *audiofile.File) error {
	const channels, sampleSize, rate = 6, 3, 96000
	layout, err := avutil.ParseLayout("5.1(side)")
	if err != nil {
		return err
	}
	f.Format = avcodec.Parameters{
		Type: avcodec.Audio, ID: "pcm_s24daud", Tag: avformat.MakeTag("daud"), Layout: layout, SampleRate: rate,
		BitRate: channels * sampleSize * 8 * rate, BlockAlign: channels * sampleSize, BitsPerCodedSample: 8 * sampleSize,
	}
	f.ReadBlock = func(p *avcodec.Packet) error {
		if f.EOF() {
			return io.EOF
		}
		size := int(f.Big16())
		f.Big16() // Do not use Skip, because it changes the result of EOF at the end of the file.
		return f.ReadPacket(p, size)
	}
	return nil
}
