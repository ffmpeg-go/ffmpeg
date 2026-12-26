// The numbers in transport streams
// Copyright (c) 2002-2003 Fabrice Bellard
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

// Ported to Go from libavformat/mpegts.h and libavformat/mpegts.c in FFmpeg 9.1.

// Package mpegts reads and writes MPEG-2 transport streams, which television signals, Blu-ray discs and streaming services
// use.
package mpegts

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
)

// These are the sizes of the packets in different types of files. The larger packets have the time before the packet (a
// Blu-ray disc or a digital tape), or an error correction code after it.
const (
	packetSize   = 188
	tapeSize     = 192
	fecSize      = 204
	payloadSize  = packetSize - 4 // The size of the data in a packet without an adaptation field.
	syncByte     = 0x47
	stuffing     = 0xFF
	pidCount     = 8192
	sectionLimit = 4096
)

// clockDivider converts the clock of 27 MHz to the unit of the times, which is 90 kHz.
const clockDivider = 300

// These are the numbers of the packets (PID) with tables.
const (
	pidPAT  = 0x0000 // The list of programs.
	pidNIT  = 0x0010 // The information about the network.
	pidSDT  = 0x0011 // The names of the services.
	pidEIT  = 0x0012 // The program guide.
	pidNull = 0x1FFF // The packets that have no contents.
)

// These are the numbers of the streams on a Blu-ray disc.
const (
	discPMT          = 0x0100
	discClock        = 0x1001
	discVideo        = 0x1011
	discEnhancement  = 0x1015 // The second layer of Dolby Vision.
	discAudio        = 0x1100
	discGraphics     = 0x1200
	discTextSubtitle = 0x1800
)

// These are the numbers of the tables.
const (
	tablePAT = 0x00
	tablePMT = 0x02
	tableOD  = 0x05 // The object descriptors of MPEG-4 systems.
	tableNIT = 0x40
	tableSDT = 0x42
	// The program guide has all numbers in this range.
	tableEITFirst = 0x4E
	tableEITLast  = 0x6F
)

// These are the types of the streams in the table of a program.
const (
	typeMPEG1Video   = 0x01
	typeMPEG2Video   = 0x02
	typeMPEG1Audio   = 0x03
	typeMPEG2Audio   = 0x04
	typeSection      = 0x05
	typePrivate      = 0x06 // A descriptor gives the codec.
	typeAAC          = 0x0F
	typeMPEG4Video   = 0x10
	typeLATM         = 0x11
	typeSystems      = 0x12 // MPEG-4 systems in PES packets.
	typeSystemsTable = 0x13 // MPEG-4 systems in sections.
	typeMetadata     = 0x15
	typeH264         = 0x1B
	typeMPEG4Audio   = 0x1C
	typeMVC          = 0x20
	typeJPEG2000     = 0x21
	typeHEVC         = 0x24
	typeJPEGXS       = 0x32
	typeVVC          = 0x33
	typeLCEVC        = 0x36
	typeCAVS         = 0x42
	typeAC3          = 0x81
	typeSCTE35       = 0x86 // The start and the end of advertisements.
	typeEAC3         = 0x87
	typeDirac        = 0xD1
	typeAVS2         = 0xD2
	typeAVS3         = 0xD4
	typeVC1          = 0xEA

	// These types are only for Blu-ray discs.
	typeDiscPCM      = 0x80
	typeDiscDTS      = 0x82
	typeDiscTrueHD   = 0x83
	typeDiscEAC3     = 0x84
	typeDiscDTSHD    = 0x85
	typeDiscMaster   = 0x86
	typeDiscGraphics = 0x90
	typeDiscText     = 0x92
)

// These are the types of the data in the header of a PES packet.
const (
	streamProgramMap       = 0xBC
	streamPrivate1         = 0xBD
	streamPadding          = 0xBE
	streamPrivate2         = 0xBF
	streamAudio            = 0xC0
	streamVideo            = 0xE0
	streamECM              = 0xF0
	streamEMM              = 0xF1
	streamDSMCC            = 0xF2
	streamTypeE            = 0xF8
	streamMetadata         = 0xFC
	streamExtended         = 0xFD
	streamProgramDirectory = 0xFF
)

// These are the types of the descriptors.
const (
	descriptorVideo         = 0x02
	descriptorRegistration  = 0x05
	descriptorLanguage      = 0x0A
	descriptorIOD           = 0x1D // The initial object descriptor of MPEG-4 systems.
	descriptorSyncLayer     = 0x1E
	descriptorFlexMux       = 0x1F
	descriptorMetadata      = 0x26
	descriptorExtension     = 0x3F
	descriptorNetworkName   = 0x40
	descriptorServiceList   = 0x41
	descriptorService       = 0x48
	descriptorIdentifier    = 0x52
	descriptorTeletext      = 0x56
	descriptorSubtitles     = 0x59
	descriptorAC3           = 0x6A
	descriptorEAC3          = 0x7A
	descriptorDTS           = 0x7B
	descriptorDVBExtension  = 0x7F
	descriptorDolbyVision   = 0xB0
	descriptorDataComponent = 0xFD

	// These are the types in the first byte of an extension.
	extensionJPEGXS             = 0x14
	extensionLCEVC              = 0x17
	extensionLCEVCLinkage       = 0x18
	extensionDVBAC4             = 0x15
	extensionDVBSupplementAudio = 0x06
	extensionDVBOpus            = 0x80 // It is not in the standard.
)

// These registrations tell who defined the types of the streams in a program.
var (
	registrationDisc   = avformat.MakeTag("HDMV")
	registrationDiscPR = avformat.MakeTag("HDPR")
	registrationSCTE   = avformat.MakeTag("CUEI")
)

// codecs gives the codec for the number of a stream type, a descriptor or a registration.
type codecs map[uint32]avcodec.ID

// These are the lists of codecs in the order in which the demuxer uses them.
var (
	standardCodecs = codecs{
		typeMPEG1Video: avcodec.MPEG2Video, typeMPEG2Video: avcodec.MPEG2Video, typeMPEG1Audio: avcodec.MP3,
		typeMPEG2Audio: avcodec.MP3, typeAAC: avcodec.AAC, typeMPEG4Video: avcodec.MPEG4, typeH264: avcodec.H264,
		typeMPEG4Audio: avcodec.AAC, typeMVC: avcodec.H264, typeJPEG2000: avcodec.JPEG2000, typeHEVC: avcodec.HEVC,
		typeJPEGXS: "jpegxs", typeLCEVC: avcodec.LCEVC, typeVVC: avcodec.VVC, typeCAVS: "cavs", typeDirac: "dirac",
		typeAVS2: "avs2", typeAVS3: "avs3", typeVC1: avcodec.VC1,
		// Some programs use the type LATM for AAC with ADTS headers. Thus the data gives the codec for that type.
	}
	discCodecs = codecs{
		typeDiscPCM: "pcm_bluray", typeAC3: avcodec.AC3, typeDiscDTS: avcodec.DTS, typeDiscTrueHD: avcodec.TrueHD,
		typeDiscEAC3: avcodec.EAC3, typeDiscDTSHD: avcodec.DTS, typeDiscMaster: avcodec.DTS, 0xA1: avcodec.EAC3,
		0xA2: avcodec.DTS, typeDiscGraphics: avcodec.PGSSubtitle, typeDiscText: "hdmv_text_subtitle",
	}
	otherCodecs = codecs{typeAC3: avcodec.AC3, typeEAC3: avcodec.EAC3, 0x8A: avcodec.DTS}

	// encryptedCodecs lists the types for the sample encryption of HTTP live streaming.
	encryptedCodecs = codecs{0xDB: avcodec.H264, 0xCF: avcodec.AAC, 0xC1: avcodec.AC3, 0xC2: avcodec.EAC3}

	registeredCodecs = codecs{
		avformat.MakeTag("drac"): "dirac", avformat.MakeTag("AC-3"): avcodec.AC3, avformat.MakeTag("AC-4"): "ac4",
		avformat.MakeTag("BSSD"): "s302m", avformat.MakeTag("DTS1"): avcodec.DTS, avformat.MakeTag("DTS2"): avcodec.DTS,
		avformat.MakeTag("DTS3"): avcodec.DTS, avformat.MakeTag("EAC3"): avcodec.EAC3, avformat.MakeTag("HEVC"): avcodec.HEVC,
		avformat.MakeTag("VVC "): avcodec.VVC, avformat.MakeTag("KLVA"): "klv", avformat.MakeTag("VANC"): "smpte_2038",
		avformat.MakeTag("ID3 "): "timed_id3", avformat.MakeTag("VC-1"): avcodec.VC1, avformat.MakeTag("Opus"): avcodec.Opus,
	}
	metadataCodecs   = codecs{avformat.MakeTag("KLVA"): "klv", avformat.MakeTag("ID3 "): "timed_id3"}
	descriptorCodecs = codecs{
		descriptorAC3: avcodec.AC3, descriptorEAC3: avcodec.EAC3, descriptorDTS: avcodec.DTS,
		descriptorTeletext: avcodec.DVBTeletext, descriptorSubtitles: avcodec.DVBSubtitle,
	}
)

// These lists give the type of a stream for a codec. The muxer uses the type for private data if a list does not have the
// codec.
var (
	broadcastTypes = map[avcodec.ID]byte{
		avcodec.MPEG1Video: typeMPEG2Video, avcodec.MPEG2Video: typeMPEG2Video, avcodec.MPEG4: typeMPEG4Video,
		avcodec.H264: typeH264, avcodec.HEVC: typeHEVC, avcodec.VVC: typeVVC, avcodec.LCEVC: typeLCEVC, "cavs": typeCAVS,
		"avs2": typeAVS2, "avs3": typeAVS3, "dirac": typeDirac, avcodec.VC1: typeVC1, avcodec.MP2: typeMPEG1Audio,
		avcodec.MP3: typeMPEG1Audio, avcodec.AAC: typeAAC, "aac_latm": typeLATM, avcodec.AC3: typeAC3, avcodec.EAC3: typeEAC3,
		avcodec.DTS: typeDiscDTS, avcodec.TrueHD: typeDiscTrueHD, avcodec.Opus: typePrivate, "timed_id3": typeMetadata,
		"smpte_2038": typePrivate, avcodec.DVBSubtitle: typePrivate, avcodec.DVBTeletext: typePrivate,
		"arib_caption": typePrivate, "klv": typePrivate,
	}
	discTypes = map[avcodec.ID]byte{
		avcodec.MPEG2Video: typeMPEG2Video, avcodec.H264: typeH264, avcodec.VC1: typeVC1, avcodec.HEVC: typeHEVC,
		avcodec.LCEVC: typeLCEVC, "pcm_bluray": typeDiscPCM, avcodec.AC3: typeAC3, avcodec.DTS: typeDiscDTS,
		avcodec.TrueHD: typeDiscTrueHD, avcodec.EAC3: typeDiscEAC3, avcodec.PGSSubtitle: typeDiscGraphics,
		"hdmv_text_subtitle": typeDiscText,
	}
)

// find sets the codec of a stream if the list has it.
//
// Parameters:
//   - s: the stream.
//   - number: the number in the list.
func (c codecs) find(s *avformat.Stream, number uint32) {
	id, known := c[number]
	if !known {
		return
	}
	if kind := id.Info().Type; s.ID != id || s.Type != kind {
		s.ID, s.Type = id, kind
		s.Changed()
	}
	s.ProbeCodec(0)
}
