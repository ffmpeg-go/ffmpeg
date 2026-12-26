// Bitstream filter side_data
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

// Ported to Go from libavcodec/bsf/side_data.c and libavcodec/packet_internal.h in FFmpeg 9.1.

package bsf

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() { register("side_data", []string{"remove", "select"}, newSideData) }

// sideDataTypes gives the names of the types of side data for the options of the filter side_data.
var sideDataTypes = map[string]avcodec.SideDataType{
	"palette": avcodec.SidePalette, "new_extradata": avcodec.SideNewExtradata, "param_change": avcodec.SideParameterChange,
	"h263_mb_info": avcodec.SideH263Macroblocks, "replaygain": avcodec.SideReplayGain, "displaymatrix": avcodec.SideDisplayMatrix,
	"stereo3d": avcodec.SideStereo3D, "audio_service_type": avcodec.SideAudioService, "quality_stats": avcodec.SideQualityStats,
	"fallback_track": avcodec.SideFallbackTrack, "cpb_properties": avcodec.SideCPBProperties, "skip_samples": avcodec.SideSkipSamples,
	"jp_dualmono": avcodec.SideJapaneseDualMono, "strings_metadata": avcodec.SideStrings,
	"subtitle_position": avcodec.SideSubtitlePosition, "matroska_blockadditional": avcodec.SideMatroskaBlockAdditional,
	"webvtt_identifier": avcodec.SideWebVTTIdentifier, "webvtt_settings": avcodec.SideWebVTTSettings,
	"metadata_update": avcodec.SideMetadataUpdate, "mpegts_stream_id": avcodec.SideMPEGTSStreamID,
	"mastering_display_metadata": avcodec.SideMasteringDisplay, "content_light_level": avcodec.SideContentLightLevel,
	"spherical": avcodec.SideSpherical, "a53_cc": avcodec.SideClosedCaptions, "encryption_init_info": avcodec.SideEncryptionInit,
	"encryption_info": avcodec.SideEncryption, "afd": avcodec.SideActiveFormat, "prft": avcodec.SideProducerTime,
	"icc_profile": avcodec.SideICCProfile, "dovi_conf": avcodec.SideDolbyVision, "s12m_timecode": avcodec.SideTimecode,
	"hdr10_plus": avcodec.SideHDR10Plus, "hdr_smpte_2094_app5": avcodec.SideHDR2094App5,
	"ambient_viewing_environment": avcodec.SideAmbientViewing, "iamf_mix_gain_param": avcodec.SideIAMFMixGain,
	"iamf_demixing_info_param": avcodec.SideIAMFDemixing, "iamf_recon_gain_info_param": avcodec.SideIAMFReconGain,
	"frame_cropping": avcodec.SideFrameCropping, "lcevc": avcodec.SideLCEVC, "3d_reference_displays": avcodec.SideReferenceDisplays,
	"rtcp_sr": avcodec.SideRTCPSenderReport, "exif": avcodec.SideEXIF, "hevc_conf": avcodec.SideHEVCConfiguration,
	"gain_map_params": avcodec.SideGainMap,
}

// newSideData makes the filter side_data. It removes types of side data from the packets and from the stream. It can also
// remove the packets that do not have a type of side data.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newSideData(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	list := func(name string) []avcodec.SideDataType {
		return avutil.List(options, name, "+", func(text string) (avcodec.SideDataType, error) {
			one := avutil.NewOptions(map[string]string{name: text})
			return avutil.Choice(one, name, 0, sideDataTypes), one.Err()
		})
	}
	remove, selected := list("remove"), list("select")
	for _, t := range remove {
		format.SideData.Delete(t)
	}
	return avcodec.PacketFilter(func(p *avcodec.Packet) error {
		has := func(t avcodec.SideDataType) bool {
			if t == avcodec.SideSkipSamples {
				return p.SkipStart > 0 || p.SkipEnd > 0
			}
			return p.SideData.Has(t)
		}
		if len(selected) > 0 && !slices.ContainsFunc(selected, has) {
			return avcodec.ErrDropped
		}
		for _, t := range remove {
			if p.SideData.Delete(t); t == avcodec.SideSkipSamples {
				p.SkipStart, p.SkipEnd = 0, 0
			}
		}
		return nil
	}), nil
}
