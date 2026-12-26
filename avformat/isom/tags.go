// The codes of codecs in QuickTime and MP4 files
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2002 Francois Revol <revol@free.fr>
// Copyright (c) 2006 Baptiste Coudurier <baptiste.coudurier@free.fr>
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

// Ported to Go from libavformat/isom_tags.c in FFmpeg 9.1.

// Package isom contains the parts of the ISO base media format that MP4 files, QuickTime files and other formats have in
// common.
package isom

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
)

// VideoTags lists the codes of the video sample descriptions. The first code of a codec is the usual one.
var VideoTags = avformat.ParseTags(`
rawvideo: 0x20776172 yuv2 2vuy yuvs v308 v408 v410 L555 L565 B565 24BG BGRA RGBA ABGR b16g b48r b64a bxbg bxrg bxyv
rawvideo: NO16 DVOO R420 R411
r10k: R10k R10g
r210: r210
avui: AVUI
avrp: AVrp SUDS
v210: v210 bxy2
y41p: Y41P
yuv4: yuv4
targa_y216: Y216
mjpeg: jpeg mjpa AVDJ AVRn dmb1
mjpegb: mjpb
svq1: SVQ1 svq1 svqi
svq3: SVQ3
mpeg4: mp4v DIVX XVID 3IV2
h263: h263 s263
dvvideo: dvcp 0x20637664 dvlp 0x206C7664 dvpp dv5p dv5n AVdv AVd1 dvhq dvhp dvh1 dvh2 dvh4 dvh5 dvh6 dvh3
vp3: VP31
rpza: rpza
cinepak: cvid
8bps: 8BPS
smc: 0x20636D73
qtrle: 0x20656C72
sgirle: rle1
msrle: WRLE
qdraw: qdrw
cdtoons: QkBk
rawvideo: WRAW
vvc: vvc1 vvi1
hevc: hev1 hvc1 dvhe
h264: avc1 avc2 avc3 avc4 ai5p ai5q ai52 ai53 ai55 ai56 ai1p ai1q ai12 ai13 ai15 ai16 AVin aivx rv64 xalg avlg dva1
h264: dvav
evc: evc1
vp8: vp08
vp9: vp09
av1: av01 dav1
mpeg1video: 0x2076316D m1v1 mpeg mp1v
mpeg2video: m2v1 hdv1 hdv2 hdv3 hdv4 hdv5 hdv6 hdv7 hdv8 hdv9 hdva mx5n mx5p mx4n mx4p mx3n mx3p xd51 xd54 xd55 xd59
mpeg2video: xd5a xd5b xd5c xd5d xd5e xd5f xdv1 xdv2 xdv3 xdv4 xdv5 xdv6 xdv7 xdv8 xdv9 xdva xdvb xdvc xdvd xdve xdvf
mpeg2video: xdhd xdh2 AVmp mp2v
jpeg2000: mjp2
targa: 0x20616774
tiff: tiff
gif: 0x20666967
png: 0x20676E70 0x20474E4D
vc1: vc-1
cavs: avs2
dirac: drac
dnxhd: AVdn AVdh
h263: H263
msmpeg4v3: 3IVD
rawvideo: AV1x AVup
sgi: 0x20696773
dpx: 0x20787064
exr: 0x20727865
prores: apch apcn apcs apco ap4h ap4x
prores_raw: aprn aprh
flic: flic
aic: icod
hap: Hap1 Hap5 HapY HapA HapM
dxv: DXD3 DXDI
magicyuv: M0R0 M0RA M0RG M0Y0 M0Y2 M0Y4 M8RG M8RA M8G0 M8Y0 M8Y2 M8Y4 M8YA M2RA M2RG M4RA M4RG
sheervideo: Shr0 Shr1 Shr2 Shr3 Shr4 Shr5 Shr6 Shr7
pixlet: pxlt
notchlc: nclc
rawvideo: BGGR
media100: 601N 601P dtnt dtNT dtpa dtPA
cfhd: CFHD
lcevc: lvc1
avs3: avs3
apv: apv1
`)

// AudioTags lists the codes of the audio sample descriptions. The first code of a codec is the usual one.
var AudioTags = avformat.ParseTags(`
aac: mp4a
apple_apac: apac
ac3: ac-3 sac3
ac4: ac-4
adpcm_ima_qt: ima4
alac: alac
amr_nb: samr
amr_wb: sawb
dts: dtsc dtsh dtsl dtse 0x20535444
eac3: ec-3
dvaudio: vdva dvca
gsm: agsm
ilbc: ilbc
mace3: MAC3
mace6: MAC6
mp1: .mp1
mp2: .mp2
mp3: .mp3 0x2033706D 0x6D730055
nellymoser: nmos NELL
pcm_alaw: alaw
pcm_f32be: fl32
pcm_f32le: fl32
pcm_f64be: fl64
pcm_f64le: fl64
pcm_mulaw: ulaw
pcm_s16be: twos
pcm_s16le: sowt
pcm_s16be: lpcm
pcm_s16le: lpcm
pcm_s24be: in24
pcm_s24le: in24 42ni
pcm_s32be: in32
pcm_s32le: in32 23ni
pcm_s8: sowt
pcm_u8: 0x20776172 NONE
qcelp: Qclp Qclq sqcp
qdm2: QDM2
qdmc: QDMC
speex: spex SPXN
evrc: sevc
smv: ssmv
flac: fLaC
truehd: mlpa
opus: Opus
mpegh_3d_audio: mhm1
`)

// PCMFormat returns the codec for uncompressed audio.
//
// Parameters:
//   - bits: the number of bits in each sample.
//   - flags: 1 is for floating point, 2 is for the big-endian byte order, and 4 is for numbers with a sign.
func PCMFormat(bits, flags int) avcodec.ID {
	const isFloat, isBig, isSigned = 1, 2, 4
	order := "le"
	if flags&isBig != 0 {
		order = "be"
	}
	if flags&isFloat != 0 {
		switch bits {
		case 32:
			return avcodec.ID("pcm_f32" + order)
		case 64:
			return avcodec.ID("pcm_f64" + order)
		}
		return avcodec.None
	}
	kind, sizes := "u", []string{"8", "16", "24", "32"}
	if flags&isSigned != 0 {
		kind, sizes = "s", append(sizes, "", "", "", "64")
	}
	size := (bits + 7) >> 3
	if bits <= 0 || bits > 64 || size > len(sizes) || sizes[size-1] == "" {
		return avcodec.None
	}
	if size == 1 {
		order = ""
	}
	return avcodec.ID("pcm_" + kind + sizes[size-1] + order)
}
