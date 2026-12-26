// The codes of codecs in AVI and WAVE files
// Copyright (c) 2000 Fabrice Bellard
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

// Ported to Go from libavformat/riff.c in FFmpeg 9.1.

package riff

import "github.com/avsuite-go/ffmpeg/avformat"

// VideoTags lists the codes in a BITMAPINFOHEADER. The first code of a codec is the usual one.
var VideoTags = avformat.ParseTags(`
h264: H264 h264 X264 x264 avc1 DAVC SMV2 VSSH Q264 V264 GAVC UMSV tshd INMC
h263: H263 X263 T263 L263 VX1K ZyGo M263 lsvm
h263p: H263
h263i: I263
h261: H261
h263: U263 VSM4
mpeg4: FMP4 DIVX DX50 XVID MP4S M4S2 0x4 ZMP4 DIV1 BLZ0 mp4v UMP4 WV1F SEDG RMP4 3IV2 WAWV FFDS FVFW DCOD MVXM PM4V
mpeg4: SMP4 DXGM VIDM M4T3 GEOX G264 HDX4 DM4V DMK2 DYM4 DIGI EPHV EM4A M4CC SN40 VSPX ULDX GEOV SIPP SM4V XVIX DreX
mpeg4: QMP4 PLV1 GLV4 GMP4 MNM4 GTM4
msmpeg4v3: MP43 DIV3 MPG3 DIV5 DIV6 DIV4 DVX3 AP41 COL1 COL0
msmpeg4v2: MP42 DIV2
msmpeg4v1: MPG4 MP41
wmv1: WMV1
wmv2: WMV2 GXVE
dvvideo: dvsd dvhd dvh1 dvsl dv25 dv50 cdvc CDVH CDV5 0x20637664 dvcs dvh1 dvis pdvc SL25 SLDV AVd1
mpeg1video: mpg1
mpeg2video: mpg2 MPEG
mpeg1video: PIM1
mpeg2video: PIM2 VCR2
mpeg1video: 0x10000001
mpeg2video: 0x10000002
mpeg4: 0x10000004
mpeg2video: 0x20525644 MMES LMP2 slif EM2V M701 M702 M703 M704 M705 mpgv
mpeg1video: BW10 XMPG
mjpeg: MJPG MSC2 LJPG dmb1 mjpa JR24
ljpeg: LJPG
mjpeg: JPGL
jpegls: MJLS MJPG
mjpeg: MJLS jpeg IJPG
avrn: AVRn
mjpeg: ACDV QIVG SLMJ CJPG IJLV MVJP AVI1 AVI2 MTSJ ZJPG MMJP
huffyuv: HFYU
ffvhuff: FFVH
cyuv: CYUV
rawvideo: 0x0 0x3 I420 YUY2 Y210 Y216 Y416 Y422 V422 Y410 YUNV UYNV UYNY uyv1 2Vu1 2vuy yuvs yuv2 P422 YV12 YV16 YV24
rawvideo: UYVY VYUY IYUV AYUV Y800 0x20203859 HDYC YVU9 VDTZ Y411 NV12 NV21 Y41B Y42B YUV9 YVU9 auv2 YVYU YUYV I410
rawvideo: I411 I422 I440 I444 J420 J422 J440 J444 YUVA I40A I42A RGB2 RV15 RV16 RV24 RV32 RGBA AV32 GREY I09L I09B I29L
rawvideo: I29B I49L I49B I0AL I0AB I2AL I2AB I4AL I4AB I4FL I4FB I0CL I0CB I2CL I2CB I4CL I4CB I0FL I0FB v308 v408 v410
rawvideo: y408
frwu: FRWU
r10k: R10k
r210: r210
v210: v210 C210
yuv4: yuv4
indeo3: IV31 IV32
indeo4: IV41
indeo5: IV50
vp3: VP31 VP30
vp4: VP40
vp5: VP50
vp6: VP60 VP61 VP62
vp6a: VP6A
vp6f: VP6F FLV4
vp7: VP70 VP71
vp8: VP80
vp9: VP90
asv1: ASV1
asv2: ASV2
vcr1: VCR1
ffv1: FFV1
xan_wc4: Xxan
mimic: LM20
msrle: mrle 0x1 0x2
msvideo1: MSVC msvc CRAM cram WHAM wham
cinepak: cvid
truemotion1: DUCK PVEZ
mszh: MSZH
zlib: ZLIB
snow: SNOW
4xm: 4XMV
flv1: FLV1 S263
flashsv: FSV1
svq1: svq1
tscc: tscc
ulti: ULTI
vixl: VIXL
qpeg: QPEG Q1.0 Q1.1
wmv3: WMV3
wmv3image: WMVP
vc1: WVC1 WMVA
vc1image: WVP2
loco: LOCO
wnv1: WNV1 YUV8
aasc: AAS4 AASC
indeo2: RT21
fraps: FPS1
theora: theo
truemotion2: TM20
truemotion2rt: TR20
cscd: CSCD
zmbv: ZMBV
kmvc: KMVC
cavs: CAVS
avs2: AVS2
jpeg2000: mjp2 MJ2C LJ2C LJ2K IPJ2 AVj2
vmnc: VMnc
targa: 0x20616774
png: MPNG PNG1 0x20676E70
cljr: CLJR
dirac: drac
rpza: azpr RPZA rpza
sp5x: SP54
aura: AURA
aura2: AUR2
dpx: 0x20787064
kgv1: KGV1
lagarith: LAGS
amv: AMVF
utvideo: ULRA ULRG ULY0 ULY2 ULY4 ULH0 ULH2 ULH4 UQY0 UQY2 UQRA UQRG UMY2 UMH2 UMY4 UMH4 UMRA UMRG
vble: VBLE
escape130: E130
dxtory: xtor
zerocodec: ZECO
y41p: Y41P
flic: AFLC
mss1: MSS1
msa1: MSA1
tscc2: TSC2
mts2: MTS2
cllc: CLLC
mss2: MSS2
svq3: SVQ3
012v: 012v a12v
g2m: G2M2 G2M3 G2M4 G2M5
fic: FICV
hqx: CHQX
tdsc: TDSC
hq_hqa: CUVC
rv40: RV40
screenpresso: SPV1
rscc: RSCC ISCC
cfhd: CFHD
m101: M101 M102
magicyuv: MAGY M8RG M8RA M8G0 M8Y0 M8Y2 M8Y4 M8YA M0RA M0RG M0G0 M0Y0 M0Y2 M0Y4 M2RA M2RG M4RA M4RG
ylc: YLC0
speedhq: SHQ0 SHQ1 SHQ2 SHQ3 SHQ4 SHQ5 SHQ7 SHQ9
fmvc: FMVC
scpr: SCPR
clearvideo: UCOD
av1: AV01
mscc: MSCC
srgc: SRGC
imm4: IMM4
prosumer: BT20
mwsc: MWSC
wcmv: WCMV
rasc: RASC
hymt: HYMT
arbc: ARBC
agm: AGM0 AGM1 AGM2 AGM3 AGM4 AGM5 AGM6 AGM7
lscr: LSCR
imm5: IMM5
imm6: IMM6
mvdv: MVDV
mvha: MVHA
mv30: MV30
notchlc: nlc1
vqc: VQC1 VQC2
rtv1: RTV1
vmix: VMX1
lead: LEAD
evc: evc1
rv60: RV60
`)

// UnofficialTags lists codes for video that only some programs use.
var UnofficialTags = avformat.ParseTags("hevc: HEVC H265")

// AudioTags lists the codes in a WAVE header. The first code of a codec is the usual one.
var AudioTags = avformat.ParseTags(`
pcm_s16le: 0x1
pcm_u8: 0x1
pcm_s24le: 0x1
pcm_s32le: 0x1
pcm_s64le: 0x1
adpcm_ms: 0x2
pcm_f32le: 0x3
pcm_f64le: 0x3
pcm_alaw: 0x6
pcm_mulaw: 0x7
wmavoice: 0xA
adpcm_ima_oki: 0x10
adpcm_ima_wav: 0x11
adpcm_zork: 0x11
adpcm_ima_oki: 0x17
adpcm_yamaha: 0x20
truespeech: 0x22
gsm_ms: 0x31 0x32
amr_nb: 0x38
g723_1: 0x42
adpcm_g726: 0x45 0x14 0x40
g728: 0x41
mp2: 0x50
mp3: 0x55
amr_nb: 0x57
amr_wb: 0x58
adpcm_ima_dk4: 0x61
adpcm_ima_dk3: 0x62
adpcm_g726: 0x64
adpcm_ima_xbox: 0x69
metasound: 0x75
g729: 0x83
aac: 0xFF
adpcm_rhetorex: 0x100
g723_1: 0x111
adpcm_sanyo: 0x125
sipr: 0x130
acelp.kelvin: 0x135
wmav1: 0x160
wmav2: 0x161
wmapro: 0x162
wmalossless: 0x163
xma1: 0x165
xma2: 0x166
ftr: 0x180
adpcm_ct: 0x200
dvaudio: 0x215 0x216
atrac3: 0x270
msnsiren: 0x28E
adpcm_g722: 0x28F
misc4: 0x350
adpcm_citrix: 0x400
imc: 0x401
iac: 0x402
avc: 0x500 0x501
gsm_ms: 0x1500
truespeech: 0x1501
aac: 0x1600
aac_latm: 0x1602
aac: 0x1610
ac3: 0x2000
eac3: 0x2000
dts: 0x2001
sonic: 0x2048
sonicls: 0x2048
g729: 0x2222
pcm_mulaw: 0x6C75
aac: 0x706D 0x4143
ftr: 0x4180
xan_dpcm: 0x594A
g729: 0x729A
ftr: 0x8180
g723_1: 0xA100
aac: 0xA106
speex: 0xA109
g728: 0xCD02
flac: 0xF1AC
adpcm_swf: 0x5346
vorbis: 0x566F
dfpwm: 0xFFFE
`)
