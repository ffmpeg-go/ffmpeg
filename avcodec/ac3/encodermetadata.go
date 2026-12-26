// Metadata of the AC-3 and E-AC-3 encoders
// Copyright (c) 2000 Fabrice Bellard
// Copyright (c) 2006-2010 Justin Ruggles <justin.ruggles@gmail.com>
// Copyright (c) 2006-2010 Prakash Punnoor <prakash@punnoor.de>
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

// Ported to Go from libavcodec/ac3enc.c and libavcodec/eac3enc.c in FFmpeg 9.1.

package ac3

import (
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// absent is the value of an option that the user did not give.
const absent = -1

// metadata contains the options that the encoder writes to the header of each frame. The encoder does not use them for the
// calculation of the audio.
type metadata struct {
	service        avcodec.AudioService
	dialog         int // The level of the dialog in dB.
	copyright      int
	original       int
	surroundMode   int
	surroundEXMode int
	headphoneMode  int
	converter      int // The type of the converter from analog to digital.
	mixingLevel    int // The level of the sound in the studio, in dB.
	roomType       int
	downmix        int // The best method for a mix to stereo.

	center, surround         mixLevel // The levels in AC-3.
	centerLtRt, surroundLtRt mixLevel // The levels for a mix to a matrix encoding, in both codecs.
	centerLoRo, surroundLoRo mixLevel // The levels for a mix to normal stereo, in both codecs.

	// These fields tell which parts of the header are necessary.
	hasProduction, hasMixing, hasInformation bool
}

// mixLevel is the level of a channel for a mix to stereo.
type mixLevel struct {
	name  string
	level float32 // The level that the user wants. A negative value means that the user did not give one.
	code  int     // The code of the best level in the table.
}

// choose finds the code of the level. If the level is not in the table, the function selects the usual level.
//
// Parameters:
//   - choices: the permitted levels.
//   - usual: the code of the usual level.
//   - first: the smallest code that is permitted.
//   - options: the options, which get a warning about a bad level.
func (m *mixLevel) choose(choices []float32, usual, first int, options *avutil.Options) {
	const tolerance = 0.01
	m.code = usual
	isFound := false
	for i, choice := range choices {
		if v := float64(m.level); v < float64(choice)+tolerance && v > float64(choice)-tolerance {
			if isFound = i >= first; isFound {
				m.code = i
			}
			break
		}
	}
	if !isFound && m.level >= 0 {
		options.Warnings = append(options.Warnings, fmt.Sprintf("requested %s is not valid. using default value: %0.3f", m.name, choices[usual]))
	}
	m.level = choices[m.code]
}

// These are the names of some values.
var (
	switchNames   = map[string]int{"notindicated": 0, "off": 1, "on": 2}
	exNames       = map[string]int{"notindicated": 0, "off": 1, "on": 2, "dpliiz": 3}
	roomNames     = map[string]int{"notindicated": 0, "large": 1, "small": 2}
	downmixNames  = map[string]int{"notindicated": 0, "ltrt": 1, "loro": 2, "dplii": 3}
	converterName = map[string]int{"standard": 0, "hdcd": 1}
	serviceNames  = map[string]avcodec.AudioService{
		"ma": avcodec.ServiceMain, "ef": avcodec.ServiceEffects, "vi": avcodec.ServiceVisuallyImpaired,
		"hi": avcodec.ServiceHearingImpaired, "di": avcodec.ServiceDialogue, "co": avcodec.ServiceCommentary,
		"em": avcodec.ServiceEmergency, "vo": avcodec.ServiceVoiceOver, "ka": avcodec.ServiceKaraoke,
	}
)

// metadataOptions lists the options that newMetadata reads for the two codecs. levelOptions are only for AC-3.
var (
	metadataOptions = []string{
		"audio_service_type", "dialnorm", "copyright", "original", "dsur_mode", "dsurex_mode", "dheadphone_mode", "ad_conv_type",
		"mixing_level", "room_type", "dmix_mode", "ltrt_cmixlev", "ltrt_surmixlev", "loro_cmixlev", "loro_surmixlev",
	}
	levelOptions = []string{"center_mixlev", "surround_mixlev"}
)

// newMetadata reads the options.
//
// Parameters:
//   - options: the options.
//   - isEnhanced: true for E-AC-3.
func newMetadata(options *avutil.Options, isEnhanced bool) metadata {
	level := func(option, name string, usual, low, high float64) mixLevel {
		return mixLevel{name: name, level: float32(options.Float(option, usual, low, high))}
	}
	m := metadata{
		service:        avutil.Choice(options, "audio_service_type", avcodec.ServiceMain, serviceNames),
		dialog:         options.Int("dialnorm", -31, -31, -1),
		copyright:      options.Int("copyright", absent, absent, 1),
		original:       options.Int("original", absent, absent, 1),
		surroundMode:   options.NamedInt("dsur_mode", absent, absent, 2, switchNames),
		surroundEXMode: options.NamedInt("dsurex_mode", absent, absent, 3, exNames),
		headphoneMode:  options.NamedInt("dheadphone_mode", absent, absent, 2, switchNames),
		converter:      options.NamedInt("ad_conv_type", absent, absent, 1, converterName),
		mixingLevel:    options.Int("mixing_level", absent, absent, 111),
		roomType:       options.NamedInt("room_type", absent, absent, 2, roomNames),
		downmix:        options.NamedInt("dmix_mode", absent, absent, 3, downmixNames),
		centerLtRt:     level("ltrt_cmixlev", "ltrt_center_mix_level", absent, absent, 2),
		surroundLtRt:   level("ltrt_surmixlev", "ltrt_surround_mix_level", absent, absent, 2),
		centerLoRo:     level("loro_cmixlev", "loro_center_mix_level", absent, absent, 2),
		surroundLoRo:   level("loro_surmixlev", "loro_surround_mix_level", absent, absent, 2),
	}
	if !isEnhanced {
		m.center = level("center_mixlev", "center_mix_level", float64(gainLevels[5]), 0, 1)
		m.surround = level("surround_mixlev", "surround_mix_level", float64(gainLevels[6]), 0, 1)
	}
	return m
}

// setUsual replaces the values that the user did not give with a usual value.
//
// Parameters:
//   - usual: the usual value.
//   - values: the values.
func setUsual(usual int, values ...*int) {
	for _, v := range values {
		if *v == absent {
			*v = usual
		}
	}
}

// complete finds which parts of the header are necessary, and gives each value in these parts a usual value.
//
// Parameters:
//   - f: the arrangement of the channels.
//   - isEnhanced: true for E-AC-3.
//   - options: the options, which get the warnings.
func (m *metadata) complete(f *channelFormat, isEnhanced bool, options *avutil.Options) error {
	isStereo, isSurround := f.mode == ModeStereo, f.mode >= Mode2F2R
	m.hasMixing = f.mode > ModeStereo && m.downmix != absent ||
		f.hasCenter() && (m.centerLtRt.level >= 0 || m.centerLoRo.level >= 0) ||
		f.hasSurround() && (m.surroundLtRt.level >= 0 || m.surroundLoRo.level >= 0)
	m.hasProduction = m.mixingLevel != absent || m.roomType != absent
	hasEffects := isSurround && m.surroundEXMode != absent || isStereo && m.headphoneMode != absent
	if isEnhanced {
		m.hasProduction = m.hasProduction || m.converter != absent
		m.hasInformation = m.hasProduction || hasEffects || isStereo && m.surroundMode != absent ||
			m.service != avcodec.ServiceMain || m.copyright != absent || m.original != absent
	} else {
		m.hasInformation = hasEffects || m.converter != absent
		if f.hasCenter() {
			m.center.choose(centerChoices, 1, 0, options)
		}
		if f.hasSurround() {
			m.surround.choose(surroundChoices, 1, 0, options)
		}
	}

	if m.hasMixing {
		setUsual(0, &m.downmix)
		if !isEnhanced || f.hasCenter() {
			m.centerLtRt.choose(gainLevels[:8], 5, 0, options)
			m.centerLoRo.choose(gainLevels[:8], 5, 0, options)
		}
		if !isEnhanced || f.hasSurround() {
			m.surroundLtRt.choose(gainLevels[:8], 6, 3, options)
			m.surroundLoRo.choose(gainLevels[:8], 6, 3, options)
		}
	}
	switch m.service {
	case avcodec.ServiceKaraoke:
		if f.count == 1 {
			return errService
		}
	case avcodec.ServiceCommentary, avcodec.ServiceEmergency, avcodec.ServiceVoiceOver:
		if f.count > 1 {
			return errService
		}
	}
	if m.hasInformation {
		setUsual(0, &m.headphoneMode, &m.surroundEXMode, &m.converter)
	}
	if !isEnhanced || m.hasInformation {
		setUsual(0, &m.copyright, &m.surroundMode)
		setUsual(1, &m.original)
	}
	if m.hasProduction {
		if m.mixingLevel == absent {
			return errors.New("mixing_level must be set if room_type is set")
		}
		if m.mixingLevel < 80 {
			return errors.New("invalid mixing level. must be between 80dB and 111dB")
		}
		setUsual(0, &m.roomType)
	}
	return nil
}

// errService is the error for a service that must have a different number of channels.
var errService = errors.New("invalid audio service type for the specified number of channels")

// serviceCode returns the code of the service.
func (m *metadata) serviceCode() uint32 {
	if m.service == avcodec.ServiceKaraoke {
		return 7
	}
	return uint32(m.service)
}

// writeProduction writes the information about the studio.
//
// Parameters:
//   - w: the writer.
//   - hasConverter: true if the information contains the type of the converter.
func (m *metadata) writeProduction(w *bitio.Writer, hasConverter bool) {
	w.Flag(m.hasProduction)
	if !m.hasProduction {
		return
	}
	w.Bits(5, uint32(m.mixingLevel-80))
	w.Bits(2, uint32(m.roomType))
	if hasConverter {
		w.Bits(1, uint32(m.converter))
	}
}

// write writes the metadata of AC-3. They start after the flag for the low-frequency channel.
//
// Parameters:
//   - w: the writer.
//   - version: the identification of the bitstream. The value 6 has more metadata.
func (m *metadata) write(w *bitio.Writer, version int) {
	w.Bits(5, uint32(-m.dialog))
	w.Bits(1, 0) // There is no gain for a small dynamic range.
	w.Bits(1, 0) // There is no language code.
	m.writeProduction(w, false)
	w.Bits(1, uint32(m.copyright))
	w.Bits(1, uint32(m.original))
	if version != 6 {
		w.Bits(2, 0) // There is no time code.
		return
	}
	w.Flag(m.hasMixing)
	if m.hasMixing {
		w.Bits(2, uint32(m.downmix))
		for _, level := range [...]*mixLevel{&m.centerLtRt, &m.surroundLtRt, &m.centerLoRo, &m.surroundLoRo} {
			w.Bits(3, uint32(level.code))
		}
	}
	w.Flag(m.hasInformation)
	if m.hasInformation {
		w.Bits(2, uint32(m.surroundEXMode))
		w.Bits(2, uint32(m.headphoneMode))
		w.Bits(1, uint32(m.converter))
		w.Bits(9, 0) // These bits are reserved.
	}
}

// writeEnhanced writes the metadata of E-AC-3. They start after the identification of the bitstream.
//
// Parameters:
//   - w: the writer.
//   - f: the arrangement of the channels.
func (m *metadata) writeEnhanced(w *bitio.Writer, f *channelFormat) {
	w.Bits(5, uint32(-m.dialog))
	w.Bits(1, 0) // There is no gain for a small dynamic range.
	w.Flag(m.hasMixing)
	if m.hasMixing {
		if f.mode > ModeStereo {
			w.Bits(2, uint32(m.downmix))
		}
		if f.hasCenter() {
			w.Bits(3, uint32(m.centerLtRt.code))
			w.Bits(3, uint32(m.centerLoRo.code))
		}
		if f.hasSurround() {
			w.Bits(3, uint32(m.surroundLtRt.code))
			w.Bits(3, uint32(m.surroundLoRo.code))
		}
		if f.hasLow {
			w.Bits(1, 0) // There is no level for the low-frequency channel.
		}
		w.Bits(4, 0) // There are no factors for the program, and no parameters to mix two programs.
		if f.mode < ModeStereo {
			w.Bits(1, 0) // There is no position for a mono program.
		}
		w.Bits(1, 0) // There is no information about each block.
	}
	w.Flag(m.hasInformation)
	if m.hasInformation {
		w.Bits(3, m.serviceCode())
		w.Bits(1, uint32(m.copyright))
		w.Bits(1, uint32(m.original))
		if f.mode == ModeStereo {
			w.Bits(2, uint32(m.surroundMode))
			w.Bits(2, uint32(m.headphoneMode))
		}
		if f.mode >= Mode2F2R {
			w.Bits(2, uint32(m.surroundEXMode))
		}
		m.writeProduction(w, true)
		w.Bits(1, 0) // The source did not have a sample rate two times as high.
	}
}
