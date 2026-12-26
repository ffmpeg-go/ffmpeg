// Immersive audio in the output
// Copyright (c) 2007-2010 Stefano Sabatini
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

// Ported to Go from fftools/ffprobe.c in FFmpeg 9.1.

package main

import (
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/iamf"
	"github.com/avsuite-go/ffmpeg/internal/textformat"
)

// These are the sections for the parts of a group. Each section contains a list of the next one.
const (
	partSection    = "subcomponent"
	pieceSection   = "stream_group_piece"
	detailSection  = "subpiece"
	partsSection   = "subcomponents"
	piecesSection  = "stream_group_pieces"
	detailsSection = "subpieces"
)

// nestedSections gives the names of the list and of its elements in each section that can contain a parameter.
var nestedSections = map[string][2]string{
	partSection:   {piecesSection, pieceSection},
	pieceSection:  {detailsSection, detailSection},
	detailSection: {"blocks", "block"},
}

// showAnnotations writes the descriptions of a presentation. It writes nothing if there are none.
//
// Parameters:
//   - w: the output.
//   - section: the name of the section.
//   - annotations: the descriptions.
func showAnnotations(w *textformat.Writer, section string, annotations *avutil.Dict) {
	if annotations.Len() == 0 {
		return
	}
	w.BeginType(section, "IAMF Annotations")
	defer w.End()
	for language, text := range annotations.All() {
		w.String(language, text)
	}
}

// showAudioElement writes the parameters of an audio element.
//
// Parameters:
//   - w: the output.
//   - e: the audio element.
func showAudioElement(w *textformat.Writer, e *iamf.AudioElement) {
	w.BeginType("stream_group_component", e.GroupName())
	defer w.End()
	w.Integer("nb_layers", int64(len(e.Layers)))
	w.Integer("audio_element_type", int64(e.Kind))
	w.Integer("default_w", int64(e.DefaultWeight))
	w.Begin(partsSection)
	defer w.End()
	for _, l := range e.Layers {
		w.BeginType(partSection, "IAMF Audio Layer")
		w.String("channel_layout", l.Layout.String())
		if e.Kind == iamf.ElementChannels {
			w.Integer("output_gain_flags", int64(l.GainChannels))
			w.Rational("output_gain", l.OutputGain, "/")
		} else {
			w.Integer("ambisonics_mode", int64(l.AmbisonicsMode))
			if l.AmbisonicsMode == iamf.AmbisonicsProjection {
				w.String("demixing_matrix", fractions(l.Matrix))
			}
		}
		w.End()
	}
	showParameter(w, partSection, "demixing_info", e.Demixing)
	showParameter(w, partSection, "recon_gain_info", e.ReconGain)
}

// fractions returns numbers as text, with a space between them.
//
// Parameters:
//   - numbers: the numbers.
func fractions(numbers []avutil.Rational) string {
	list := make([]string, len(numbers))
	for i, n := range numbers {
		list[i] = strconv.Itoa(n.Num) + "/" + strconv.Itoa(n.Den)
	}
	return strings.Join(list, " ")
}

// showParameter writes values that change with time. It writes nothing if there is no parameter.
//
// Parameters:
//   - w: the output.
//   - section: the name of the section. It must be in [nestedSections].
//   - name: the purpose of the parameter.
//   - p: the parameter, or nil.
func showParameter(w *textformat.Writer, section, name string, p *iamf.Parameter) {
	if p == nil {
		return
	}
	w.BeginType(section, "IAMF Param Definition")
	defer w.End()
	w.String("name", name)
	w.Integer("nb_subblocks", int64(len(p.Blocks)))
	w.Integer("type", int64(p.Kind))
	w.Integer("parameter_id", int64(p.ID))
	w.Integer("parameter_rate", int64(p.Rate))
	w.Integer("duration", int64(p.Duration))
	w.Integer("constant_subblock_duration", int64(p.ConstantDuration))
	if len(p.Blocks) == 0 {
		return
	}
	nested := nestedSections[section]
	w.Begin(nested[0])
	defer w.End()
	for _, b := range p.Blocks {
		showBlock(w, nested[1], b)
	}
}

// showBlock writes the values of a parameter for a part of its time.
//
// Parameters:
//   - w: the output.
//   - section: the name of the section.
//   - b: the values.
func showBlock(w *textformat.Writer, section string, b iamf.Block) {
	defer w.End()
	switch v := b.Values.(type) {
	case *iamf.MixGain:
		w.BeginType(section, "IAMF Mix Gain Parameters")
		w.Integer("subblock_duration", int64(b.Duration))
		w.Integer("animation_type", int64(v.Animation))
		w.Rational("start_point_value", v.Start, "/")
		w.Rational("end_point_value", v.End, "/")
		w.Rational("control_point_value", v.Control, "/")
		w.Rational("control_point_relative_time", v.ControlTime, "/")
	case *iamf.Demixing:
		w.BeginType(section, "IAMF Demixing Info")
		w.Integer("subblock_duration", int64(b.Duration))
		w.Integer("dmixp_mode", int64(v.Mode))
	case *iamf.ReconGain:
		w.BeginType(section, "IAMF Recon Gain")
		w.Integer("subblock_duration", int64(b.Duration))
	}
}

// showMixPresentation writes the parameters of a mix presentation.
//
// Parameters:
//   - w: the output.
//   - p: the mix presentation.
func showMixPresentation(w *textformat.Writer, p *iamf.MixPresentation) {
	w.BeginType("stream_group_component", p.GroupName())
	defer w.End()
	w.Integer("nb_submixes", int64(len(p.Submixes)))
	w.Begin(partsSection)
	defer w.End()
	showAnnotations(w, partSection, &p.Annotations)
	for _, s := range p.Submixes {
		showSubmix(w, s)
	}
}

// showSubmix writes the parameters of one sum of audio elements.
//
// Parameters:
//   - w: the output.
//   - s: the sum.
func showSubmix(w *textformat.Writer, s *iamf.Submix) {
	w.BeginType(partSection, "IAMF Submix")
	defer w.End()
	w.Integer("nb_elements", int64(len(s.Elements)))
	w.Integer("nb_layouts", int64(len(s.Layouts)))
	w.Rational("default_mix_gain", s.DefaultGain, "/")
	w.Begin(piecesSection)
	defer w.End()
	for _, e := range s.Elements {
		w.BeginType(pieceSection, "IAMF Submix Element")
		w.Integer("stream_id", int64(e.Element))
		w.Rational("default_mix_gain", e.DefaultGain, "/")
		w.Integer("headphones_rendering_mode", int64(e.Headphones))
		w.Begin(detailsSection)
		showAnnotations(w, detailSection, &e.Annotations)
		showParameter(w, detailSection, "element_mix_config", e.Gain)
		w.End()
		w.End()
	}
	showParameter(w, pieceSection, "output_mix_config", s.Output)
	for _, l := range s.Layouts {
		w.BeginType(pieceSection, "IAMF Submix Layout")
		w.String("sound_system", l.System.String())
		w.Rational("integrated_loudness", l.IntegratedLoudness, "/")
		w.Rational("digital_peak", l.DigitalPeak, "/")
		w.Rational("true_peak", l.TruePeak, "/")
		w.Rational("dialogue_anchored_loudness", l.DialogueLoudness, "/")
		w.Rational("album_anchored_loudness", l.AlbumLoudness, "/")
		w.End()
	}
}
