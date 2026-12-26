// Filter that changes the metadata of H.264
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

// Ported to Go from libavcodec/bsf/h264_metadata.c in FFmpeg 9.1.

package h264

import (
	"encoding/hex"
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "h264_metadata", New: newMetadata, Codecs: []avcodec.ID{avcodec.H264},
		Options: slices.Concat([]string{"aud"}, h2645.ChangeOptions, []string{
			"overscan_appropriate_flag", "fixed_frame_rate_flag", "zero_new_constraint_set_flags", "sei_user_data",
			"delete_filler", "display_orientation", "rotate", "flip", "level",
		}),
	})
}

// These are special values of the option for the level.
const (
	levelKeep = -2
	levelAuto = -1
)

// levelNames contains the names of the levels.
var levelNames = map[string]int{
	"auto": levelAuto, "1": 10, "1b": level1b, "1.1": 11, "1.2": 12, "1.3": 13, "2": 20, "2.1": 21, "2.2": 22, "3": 30,
	"3.1": 31, "3.2": 32, "4": 40, "4.1": 41, "4.2": 42, "5": 50, "5.1": 51, "5.2": 52, "6": 60, "6.1": 61, "6.2": 62,
}

// flips tells how a player inverts the picture.
type flips int

// These are the values of [flips].
const (
	flipHorizontal flips = 1 << iota
	flipVertical
)

// metadata changes the headers and the messages of a stream. A negative number keeps the value of the stream.
type metadata struct {
	change             h2645.Change
	delimiter          cbs.Element
	overscan           int
	fixedRate          int
	clearConstraints   bool
	level              int
	userData           *h2645.RawUserDataUnregistered
	deleteFiller       bool
	orientation        cbs.Element // The change to the messages about the rotation.
	rotation           float64     // In degrees. It is not a number if the rotation does not change.
	flip               flips
	currentOrientation RawDisplayOrientation // The last message that the filter added.

	started bool // The filter had a packet.
	warn    func(text string)
}

// newMetadata makes the filter h264_metadata.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newMetadata(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	m := &metadata{
		delimiter:        cbs.ElementOption(options, "aud"),
		change:           h2645.NewChange(options, mostSamples),
		overscan:         options.Int("overscan_appropriate_flag", -1, -1, 1),
		fixedRate:        options.Int("fixed_frame_rate_flag", -1, -1, 1),
		clearConstraints: options.Bool("zero_new_constraint_set_flags", false),
		userData:         avutil.Option(options, "sei_user_data", nil, parseUserData),
		deleteFiller:     options.Int("delete_filler", 0, 0, 1) > 0,
		orientation:      cbs.ElementOption(options, "display_orientation", cbs.Extract),
		rotation:         options.Float("rotate", math.NaN(), -360, 360),
		flip:             avutil.Flags(options, "flip", 0, map[string]flips{"horizontal": flipHorizontal, "vertical": flipVertical}),
		level:            options.NamedInt("level", levelKeep, levelKeep, 0xFF, levelNames),
		warn:             format.Warn,
	}
	if err := options.Err(); err != nil {
		return nil, err
	}
	return cbs.NewFilter(format, m.update)
}

// parseUserData reads the text of a message with a UUID before it, such as "086f3693-b7b3-4f2c-9653-21492feee5b8+hello".
//
// Parameters:
//   - s: the text.
func parseUserData(s string) (*h2645.RawUserDataUnregistered, error) {
	uuid, text, found := strings.Cut(s, "+")
	id, err := hex.DecodeString(strings.ReplaceAll(uuid, "-", ""))
	h := new(h2645.RawUserDataUnregistered)
	if !found || err != nil || len(id) != len(h.UUID) {
		return nil, errors.New(`the user data must have the form "UUID+text"`)
	}
	copy(h.UUID[:], id)
	h.Data = append([]byte(text), 0)
	return h, nil
}

// update is a [cbs.Update].
func (m *metadata) update(units []cbs.Unit, p *avcodec.Packet) ([]cbs.Unit, error) {
	units = m.updateDelimiter(units, p != nil)
	hasSPS := false
	for _, u := range units {
		if sps, ok := u.Content.(*RawSPS); ok {
			if err := m.updateSPS(sps); err != nil {
				return nil, err
			}
			hasSPS = true
		}
	}

	// A player can start to read the stream at a seek point. Thus such a packet must have the messages.
	isSeekPoint := p != nil && (!m.started || hasSPS || p.Key)
	if m.userData != nil && isSeekPoint {
		units = addMessage(units, h2645.MessageUserDataUnregistered, m.userData)
	}
	if m.deleteFiller {
		units = slices.DeleteFunc(units, func(u cbs.Unit) bool { return u.Type == unitFiller })
		h2645.DeleteMessages(units, h2645.MessageFiller)
	}
	if p != nil && m.orientation != cbs.Pass {
		units = m.updateOrientation(units, p, isSeekPoint)
	}
	m.started = m.started || p != nil
	return units, nil
}

// addMessage adds a message to a packet.
//
// Parameters:
//   - units: the units of the packet.
//   - kind: the type of the message.
//   - payload: the elements.
func addMessage(units []cbs.Unit, kind int, payload any) []cbs.Unit {
	empty := cbs.Unit{Type: unitMessages, Content: &RawSEI{RawNALUnitHeader: RawNALUnitHeader{NALUnitType: unitMessages}}}
	return h2645.AddMessage(units, h2645.Message{Type: kind, Payload: payload}, empty, unitKeySlice)
}

// updateDelimiter adds or removes the delimiter before a picture.
//
// Parameters:
//   - units: the units of the packet.
//   - isPacket: false for the global header, which gets no delimiter.
func (m *metadata) updateDelimiter(units []cbs.Unit, isPacket bool) []cbs.Unit {
	switch {
	case m.delimiter == cbs.Remove:
		return slices.DeleteFunc(units, func(u cbs.Unit) bool { return u.Type == unitDelimiter })
	case m.delimiter != cbs.Insert || !isPacket:
		return units
	}

	// permitted contains the types of slices for each value of primary_pic_type. The bit i is the type i. The last value
	// permits all types.
	permitted := [...]int{0x084, 0x0a5, 0x0e7, 0x210, 0x318, 0x294, 0x3bd, 0x3ff}
	used := 0
	for _, u := range units {
		if slice, ok := u.Content.(*RawSlice); ok && u.Type != unitAuxiliarySlice {
			used |= 1 << uint(slice.SliceType)
		}
	}
	kind := slices.IndexFunc(permitted[:], func(types int) bool { return used&^types == 0 })
	header := RawNALUnitHeader{NALUnitType: unitDelimiter}
	delimiter := cbs.Unit{Type: unitDelimiter, Content: &RawAUD{RawNALUnitHeader: header, PrimaryPicType: kind}}
	return slices.Insert(units, 0, delimiter)
}

// updateSPS changes a sequence parameter set.
//
// Parameters:
//   - sps: the set.
func (m *metadata) updateSPS(sps *RawSPS) error {
	vui := &sps.VUI
	changed := m.change.Display(&vui.RawDisplay)
	changed = m.change.Ticks(&vui.TimingInfoPresentFlag, &vui.TimeScale, &vui.NumUnitsInTick) || changed
	if m.overscan >= 0 {
		vui.OverscanAppropriateFlag, vui.OverscanInfoPresentFlag, changed = m.overscan > 0, true, true
	}
	if m.fixedRate >= 0 {
		vui.FixedFrameRateFlag, changed = m.fixedRate > 0, true
	}
	sps.VUIParametersPresentFlag = sps.VUIParametersPresentFlag || changed
	if m.clearConstraints {
		sps.ConstraintSetFlag[4], sps.ConstraintSetFlag[5] = false, false
	}

	unitX, unitY := 1, 1
	if !sps.SeparateColourPlaneFlag {
		switch sps.ChromaFormatIDC {
		case 1:
			unitX, unitY = 2, 2
		case 2:
			unitX = 2
		}
	}
	if !sps.FrameMBsOnlyFlag {
		unitY *= 2
	}
	if err := m.change.Window(&sps.FrameCrop, unitX, unitY); err != nil {
		return err
	}
	if m.level != levelKeep {
		m.setLevel(sps)
	}
	return nil
}

// setLevel changes the level of a sequence.
//
// Parameters:
//   - sps: the parameter set.
func (m *metadata) setLevel(sps *RawSPS) {
	level, isAuto := m.level, m.level == levelAuto
	if isAuto {
		if level = sps.likelyLevel(); level == 0 {
			m.warn("Warning: Stream does not appear to conform to any level: using level 6.2.")
			level = levelMost
		}
	}
	switch sps.ProfileIDC {
	case profileBaseline, profileMain, profileExtended:
		// The old profiles show the level 1b as the level 1.1 and a flag. FFmpeg does not set the flag for a level that it
		// calculates.
		if level == level1b {
			level = level11
			sps.ConstraintSetFlag[3] = sps.ConstraintSetFlag[3] || !isAuto
		}
	}
	sps.LevelIDC = level
}

// likelyLevel calculates the level from the size of the picture, the bit rate and the frame rate. The result is 0 if no level
// is sufficient.
func (h *RawSPS) likelyLevel() int {
	vui := &h.VUI
	var bitRate int64
	if hrd := vui.hrd(); hrd != nil {
		bitRate = int64(hrd.BitRateValueMinus1[0]+1) << uint(hrd.BitRateScale+6)
		if !vui.NALHRDParametersPresentFlag {
			bitRate = bitRate * 6 / 5 // The limits are for full units, but this rate is for the pictures only.
		}
	}
	frames := mostFrames
	if vui.BitstreamRestrictionFlag {
		frames = vui.MaxDecFrameBuffering
	}
	width, height := h.PicWidthInMBsMinus1+1, h.PicHeightInMapUnitsMinus1+1
	if !h.FrameMBsOnlyFlag {
		height *= 2
	}
	frameRate := 0
	if vui.TimingInfoPresentFlag {
		frameRate = vui.TimeScale / vui.NumUnitsInTick / 2
	}
	return guessLevel(h.ProfileIDC, bitRate, frameRate, width, height, frames)
}

// updateOrientation changes the messages about the rotation of the picture.
//
// Parameters:
//   - units: the units of the packet.
//   - p: the packet. The function adds the rotation of the stream to its side data.
//   - isSeekPoint: true if the packet must have the rotation from the options.
func (m *metadata) updateOrientation(units []cbs.Unit, p *avcodec.Packet, isSeekPoint bool) []cbs.Unit {
	for h := range h2645.Messages[RawDisplayOrientation](units) {
		// A player inverts the picture before it rotates the picture, but the matrix does it in the opposite sequence. Thus
		// each inversion changes the direction of the rotation. FFmpeg calculates one half of the correct angle, and this
		// function does the same.
		angle := -float64(float64(h.AnticlockwiseRotation)*180) / 65536
		if h.HorFlip != h.VerFlip {
			angle = -angle
		}
		matrix := avcodec.NewRotation(angle)
		matrix.Flip(h.HorFlip, h.VerFlip)
		p.SideData.Set(avcodec.SideDisplayMatrix, avcodec.PackSideData(matrix))
	}
	if m.orientation == cbs.Extract {
		return units
	}
	h2645.DeleteMessages(units, h2645.MessageDisplayOrientation)
	if m.orientation == cbs.Remove {
		return units
	}

	h := &m.currentOrientation
	changed := false
	if matrix, ok := avcodec.UnpackSideData[avcodec.DisplayMatrix](p.SideData.Get(avcodec.SideDisplayMatrix)); ok {
		if changed = h.set(matrix); !changed {
			m.warn("Warning: Input display matrix is not representable in H.264 parameters.")
		}
	}
	if isSeekPoint && !math.IsNaN(m.rotation) {
		angle := m.rotation
		if angle < 0 {
			angle += 360
		}
		h.AnticlockwiseRotation, changed = rotationCode(float64(angle*65536)/360), true
	}
	if isSeekPoint && m.flip != 0 {
		h.HorFlip, h.VerFlip, changed = m.flip&flipHorizontal != 0, m.flip&flipVertical != 0, true
	}
	if changed {
		h.RepetitionPeriod = 1
		payload := *h
		units = addMessage(units, h2645.MessageDisplayOrientation, &payload)
	}
	return units
}

// rotationCode returns the value of the element for an angle.
//
// Parameters:
//   - angle: the angle in units of 1/65536 of a turn. A full turn gives 0.
func rotationCode(angle float64) int { return int(math.RoundToEven(angle)) & 0xFFFF }

// set calculates the elements from a matrix. The result is false if the elements cannot show the matrix.
//
// Parameters:
//   - matrix: the matrix.
func (h *RawDisplayOrientation) set(matrix avcodec.DisplayMatrix) bool {
	var m [9]float64
	for i, v := range matrix {
		m[i] = float64(v) / 65536
	}
	// Remove the scale of each axis. A negative scale inverts the picture, so that the elements of the diagonal are positive.
	scaleX, scaleY := math.Hypot(m[0], m[3]), math.Hypot(m[1], m[4])
	horizontal, vertical := m[0] < 0, m[4] < 0
	if horizontal {
		scaleX = -scaleX
	}
	if vertical {
		scaleY = -scaleY
	}
	angle := math.Atan2(m[3]/scaleX, m[0]/scaleX)
	if math.IsNaN(angle) || matrix[2] != 0 || matrix[5] != 0 || matrix[6] != 0 || matrix[7] != 0 {
		return false
	}
	if angle < 0 {
		angle += 2 * math.Pi
	}
	h.HorFlip, h.VerFlip = horizontal, vertical
	h.AnticlockwiseRotation = rotationCode(float64(angle*32768) / math.Pi)
	return true
}
