// Structure of MP4 and QuickTime files
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Baptiste Coudurier <baptiste.coudurier@gmail.com>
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

// Ported to Go from libavformat/mov.c in FFmpeg 9.1.

package mov

import (
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// atom is the start of one element in a file. An element contains data or other elements. MP4 has the name "box" for it.
type atom struct {
	kind string // The name, which has 4 bytes.
	size int64  // The number of bytes after the start.
}

// handler reads the contents of an atom. It can stop before the end of the atom.
type handler func(d *demuxer, a atom) error

// handlers gives the function for each known atom. The function init fills it, because the functions also use it.
var handlers map[string]handler

func init() {
	handlers = map[string]handler{
		// These atoms contain only other atoms.
		"dinf": (*demuxer).readAtoms, "edts": (*demuxer).readAtoms, "mdia": (*demuxer).readAtoms,
		"minf": (*demuxer).readAtoms, "mvex": (*demuxer).readAtoms, "stbl": (*demuxer).readAtoms,
		"traf": (*demuxer).readAtoms, "tref": (*demuxer).readAtoms, "udta": (*demuxer).readAtoms,
		"sinf": (*demuxer).readAtoms, "schi": (*demuxer).readAtoms,

		// These atoms describe the file and the tracks.
		"ftyp": (*demuxer).readFileType, "moov": (*demuxer).readMovie, "mvhd": (*demuxer).readMovieHeader,
		"cmov": (*demuxer).readCompressedMovie, "mdat": (*demuxer).readMediaData, "wide": (*demuxer).readWide,
		"free": (*demuxer).readFree, "trak": (*demuxer).readTrack, "tkhd": (*demuxer).readTrackHeader,
		"mdhd": (*demuxer).readMediaHeader, "hdlr": (*demuxer).readHandler, "dref": (*demuxer).readDataReferences,
		"elst": (*demuxer).readEditList, "vmhd": (*demuxer).readVideoHeader, "tmcd": (*demuxer).readTimecodeInfo,
		"cdsc": (*demuxer).readReference, "rndr": (*demuxer).readReference, "sbas": (*demuxer).readReference,
		"vdep": (*demuxer).readReference, "uuid": (*demuxer).readUUID,

		// These atoms contain the metadata.
		"ilst": (*demuxer).readItemList, "meta": (*demuxer).readMeta, "----": (*demuxer).readCustom,
		"kind": (*demuxer).readKind, "chpl": (*demuxer).readChapterList, "chap": (*demuxer).readChapterTracks,

		// These atoms contain the positions and the times of the samples.
		"stco": (*demuxer).readChunkOffsets, "co64": (*demuxer).readChunkOffsets, "stsc": (*demuxer).readSampleToChunk,
		"stsz": (*demuxer).readSampleSizes, "stz2": (*demuxer).readSampleSizes, "stts": (*demuxer).readDurations,
		"ctts": (*demuxer).readTimeOffsets, "stss": (*demuxer).readKeyFrames, "stps": (*demuxer).readPartialKeyFrames,
		"sdtp": (*demuxer).readDependencies, "sgpd": (*demuxer).readGroupDescriptions, "sbgp": (*demuxer).readGroups,
		"stsd": (*demuxer).readDescriptions,

		// These atoms belong to fragments.
		"moof": (*demuxer).readFragment, "tfhd": (*demuxer).readFragmentHeader, "trex": (*demuxer).readDefaults,
		"tfdt": (*demuxer).readFragmentTime, "trun": (*demuxer).readRun, "sidx": (*demuxer).readSegmentIndex,

		// These atoms describe the codec.
		"avcC": (*demuxer).readGlobal, "hvcC": (*demuxer).readGlobal, "vvcC": (*demuxer).readGlobal,
		"evcC": (*demuxer).readGlobal, "av1C": (*demuxer).readGlobal, "lvcC": (*demuxer).readGlobal,
		"apvC": (*demuxer).readGlobal, "glbl": (*demuxer).readGlobal, "alac": keepAtom("alac"),
		"avss": keepAtom("cavs"), "jp2h": keepAtom("jpeg2000"), "DpxE": keepAtom("r10k"), "SMI ": keepAtom("svq3"),
		"APRG": keepAtom("avui", "dnxhd"), "AALP": keepAtom("avui", "dnxhd"), "ARES": (*demuxer).readAvidResolution,
		"ACLR": (*demuxer).readAvidRange, "Cin\x8e": (*demuxer).readTarga, "strf": (*demuxer).readBitmapInfo,
		"dvc1": (*demuxer).readVC1, "vpcC": (*demuxer).readVPX, "esds": (*demuxer).readStreamDescriptor,
		"wave": (*demuxer).readWave, "wfex": (*demuxer).readWaveFormat, "enda": (*demuxer).readEndian,
		"pcmC": (*demuxer).readPCMConfig, "dac3": (*demuxer).readAC3, "dec3": (*demuxer).readEAC3,
		"ddts": (*demuxer).readDTS, "chan": (*demuxer).readChannels, "chnl": (*demuxer).readChannelLayout,
		"dfLa": (*demuxer).readFLAC, "dOps": (*demuxer).readOpus, "dmlp": (*demuxer).readTrueHD,
		"mhaC": (*demuxer).readMPEGH, "iacb": (*demuxer).readImmersive, "srat": (*demuxer).readSampleRate,
		"dvcC": (*demuxer).readDolbyVision, "dvvC": (*demuxer).readDolbyVision, "dvwC": (*demuxer).readDolbyVision,
		"hvcE": (*demuxer).readEnhancementConfig, "lhvC": (*demuxer).readLayeredConfig,

		// These atoms describe the picture and the sound.
		"colr": (*demuxer).readColor, "fiel": (*demuxer).readFields, "pasp": (*demuxer).readPixelAspect,
		"clap": (*demuxer).readAperture, "SmDm": (*demuxer).readMatroskaMastering, "mdcv": (*demuxer).readMastering,
		"CoLL": (*demuxer).readMatroskaLight, "clli": (*demuxer).readLight, "amve": (*demuxer).readAmbient,
		"st3d": (*demuxer).readStereo, "sv3d": (*demuxer).readSpherical, "vexu": (*demuxer).readVideoExtension,
		"hfov": (*demuxer).readFieldOfView, "SA3D": (*demuxer).readAmbisonics, "SAND": (*demuxer).readNonDiegetic,

		// These atoms describe still pictures.
		"pitm": (*demuxer).readPrimaryItem, "idat": (*demuxer).readItemData, "iloc": (*demuxer).readItemLocations,
		"iinf": (*demuxer).readItemInfos, "iref": (*demuxer).readItemReferences, "iprp": (*demuxer).readItemProperties,
		"auxC": editItem((*demuxer).readAuxiliaryType), "ispe": (*demuxer).readItemSize,
		"irot": editItem((*demuxer).readRotation), "imir": editItem((*demuxer).readMirror),

		// These atoms describe the encryption.
		"adrm": (*demuxer).readAudibleKey, "frma": (*demuxer).readOriginalFormat, "schm": (*demuxer).readScheme,
		"tenc": (*demuxer).readTrackEncryption, "senc": (*demuxer).readSampleEncryption,
		"saiz": (*demuxer).readAuxiliarySizes, "saio": (*demuxer).readAuxiliaryOffsets,
		"pssh": (*demuxer).readProtectionHeader,
	}
}

// maxDepth is the largest number of atoms that can contain each other.
const maxDepth = 10

// root is the name of the file in the parameters of a handler.
const root = "root"

// kindName returns the name of an atom for messages.
//
// Parameters:
//   - kind: the name.
func kindName(kind string) string {
	var text strings.Builder
	for _, c := range []byte(kind) {
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || strings.IndexByte("- _.,:;/", c) >= 0 {
			text.WriteByte(c)
		} else {
			fmt.Fprintf(&text, "[%d]", c)
		}
	}
	return text.String()
}

// damaged returns the error for a part of the file that is not correct.
//
// Parameters:
//   - format, values: the description, as in [fmt.Errorf].
func damaged(format string, values ...any) error { return fmt.Errorf("mov: "+format, values...) }

// warn shows a message about a problem that does not stop the operation.
//
// Parameters:
//   - format, values: the message, as in [fmt.Sprintf].
func (d *demuxer) warn(format string, values ...any) { d.in.Warn(fmt.Sprintf(format, values...)) }

// stops tells if the program has the data that it needs, and must not go past the media data.
func (d *demuxer) stops() bool {
	return !d.r.Seekable() || d.in.Flags&avformat.FlagIgnoreIndex != 0 || d.fragments.complete
}

// readAtoms reads the atoms in a container.
//
// Parameters:
//   - parent: the container. The size is negative if it is not known.
func (d *demuxer) readAtoms(parent atom) error {
	if d.depth > maxDepth {
		return damaged("too many atoms contain each other")
	}
	d.depth++
	defer func() { d.depth-- }()

	if parent.size < 0 {
		parent.size = math.MaxInt64
	}
	r, total := d.r, int64(0)
	for total <= parent.size-8 {
		a := atom{size: int64(r.Big32()), kind: r.Tag()}
		if r.EOF() {
			break
		}
		if d.hidesMovie(a) {
			d.warn("Detected moov in a free or hoov atom.")
			a.kind = "moov"
		}
		if parent.kind != root && parent.kind != "moov" && (a.kind == "trak" || a.kind == "mdat") {
			d.warn("Broken file, trak/mdat not at top-level")
			r.Skip(-8)
			return nil
		}
		total += 8
		if a.size == 1 && total+8 <= parent.size { // The size has 64 bits.
			a.size = int64(r.Big64()) - 8
			total += 8
		}
		if a.size == 0 { // The atom continues until the end of its container.
			a.size = parent.size - total + 8
		}
		if a.size < 8 {
			break
		}
		a.size = min(a.size-8, parent.size-total)

		stopped, err := d.readAtom(parent, a)
		if err != nil || stopped {
			return err
		}
		total += a.size
	}
	if total < parent.size && parent.size < 0x7ffff {
		r.Skip(parent.size - total)
	}
	return nil
}

// hidesMovie tells if an atom that programs must ignore contains the description of the file. Some programs mark an old
// description in this way.
//
// Parameters:
//   - a: the atom. The reader is at the start of its contents.
func (d *demuxer) hidesMovie(a atom) bool {
	if a.kind != "hoov" && (a.kind != "free" || !d.retried) || a.size < 8 || d.in.Strict >= avutil.ComplianceStrict {
		return false
	}
	start := d.r.Peek(8)
	return len(start) == 8 && (string(start[4:]) == "mvhd" || string(start[4:]) == "cmov")
}

// readAtom reads one atom and goes to its end.
//
// Parameters:
//   - parent: the container.
//   - a: the atom.
//
// The first result is true if the program has all necessary data. Then it stays in the atom.
func (d *demuxer) readAtom(parent, a atom) (stopped bool, err error) {
	read := handlers[a.kind]
	switch {
	case read != nil:
	case parent.kind == "udta" || parent.kind == "ilst":
		read = (*demuxer).readText
	case d.keyed && parent.kind == "meta" && a.kind == "keys" && len(d.keys) == 0:
		read = (*demuxer).readKeys
	default:
		d.r.Skip(a.size)
		return false, nil
	}

	r := d.r
	start := r.Tell()
	if err := read(d, a); err != nil {
		return false, err
	}
	if d.foundMovie && d.foundData && a.size <= math.MaxInt64-start && (d.stops() || start+a.size == r.Size()) {
		if d.stops() {
			d.nextRoot = start + a.size
		}
		return true, nil
	}
	left := a.size - r.Tell() + start
	if left < 0 {
		d.warn("overread end of atom '%s' by %d bytes", kindName(a.kind), -left)
	}
	r.Skip(left)
	return false, nil
}

// bytes reads the next bytes into new memory.
//
// Parameters:
//   - size: the number of bytes.
func (d *demuxer) bytes(size int64) ([]byte, error) {
	if size < 0 || size > 1<<30 {
		return nil, damaged("the size %d is not correct", size)
	}

	// A damaged file can give a large size. Thus do not allocate the memory before the data is there.
	const block = 1 << 20
	data := make([]byte, 0, min(size, block))
	for int64(len(data)) < size {
		part := d.r.Next(int(min(size-int64(len(data)), block)))
		if len(part) == 0 {
			return nil, io.ErrUnexpectedEOF
		}
		data = append(data, part...)
	}
	return data, nil
}

// entries reads the entries of a table.
//
// Parameters:
//   - count: the number of entries.
//   - width: the number of bytes in one entry.
//   - use: the function gets each entry. It is valid until the function returns.
//
// The result is the number of entries that the file has.
func (d *demuxer) entries(count, width int, use func(entry []byte)) int {
	const block = 1 << 12
	for done := 0; done < count; {
		data := d.r.Next(min(count-done, block) * width)
		complete := len(data) / width
		for i := range complete {
			use(data[i*width : (i+1)*width])
		}
		done += complete
		if d.r.EOF() {
			return done
		}
	}
	return count
}
