// Atoms that describe stereoscopic and spherical video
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
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

// setStereo returns the stereoscopic properties of a track. It adds them if they do not exist.
func (t *track) setStereo() *avcodec.Stereo3D {
	if t.stereo == nil {
		stereo := avcodec.NewStereo3D(avcodec.Stereo2D)
		t.stereo = &stereo
	}
	return t.stereo
}

// readStereo reads the arrangement of the two views.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readStereo(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	if a.size < 5 || t.stereo != nil {
		return damaged("the st3d atom is not correct")
	}
	d.r.Skip(4)
	types := [...]avcodec.StereoType{avcodec.Stereo2D, avcodec.StereoTopBottom, avcodec.StereoSideBySide}
	mode := d.r.Byte()
	if int(mode) >= len(types) {
		d.warn("Unknown st3d mode value %d", mode)
		return nil
	}
	t.setStereo().Type = types[mode]
	return nil
}

// readSpherical reads the projection of spherical video. The atoms in it have a fixed order.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readSpherical(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	if a.size < 8 {
		return damaged("the sv3d atom is empty")
	}
	r := d.r

	// start reads the start of an atom. The result known is false if the atom has a different type.
	start := func(kind string) (size int64, known bool, err error) {
		size = int64(int32(r.Big32()))
		if size > a.size {
			return 0, false, damaged("the size of an atom in sv3d is not correct")
		}
		if found := r.Tag(); found != kind {
			d.warn("Missing atom '%s' in the spherical video box", kind)
			return size, false, nil
		}
		return size, true, nil
	}
	// supported reads the version and the flags of an atom.
	supported := func() bool {
		version, _ := d.readVersion()
		if version != 0 {
			d.warn("Unknown spherical version %d", version)
		}
		return version == 0
	}

	size, known, err := start("svhd")
	if err != nil {
		return err
	}
	if size <= 12 {
		return damaged("the svhd atom is too short")
	}
	if !known || !supported() {
		return nil
	}
	r.Skip(size - 12)
	if _, known, err = start("proj"); err != nil || !known {
		return err
	}
	if _, known, err = start("prhd"); err != nil || !known || !supported() {
		return err
	}
	view := avcodec.Spherical{Yaw: int32(r.Big32()), Pitch: int32(r.Big32()), Roll: int32(r.Big32())}

	if int64(int32(r.Big32())) > a.size {
		return damaged("the size of the projection is not correct")
	}
	kind := r.Tag()
	if !supported() {
		return nil
	}
	switch kind {
	case "cbmp":
		if layout := r.Big32(); layout != 0 {
			d.warn("Unsupported cubemap layout %d", layout)
			return nil
		}
		view.Projection, view.Padding = avcodec.ProjectionCubeMap, r.Big32()
	case "equi":
		view.Top, view.Bottom, view.Left, view.Right = r.Big32(), r.Big32(), r.Big32(), r.Big32()
		if view.Bottom >= math.MaxUint32-view.Top || view.Right >= math.MaxUint32-view.Left {
			return damaged("the part of the sphere is not correct")
		}
		view.Projection = avcodec.ProjectionEquirectangular
		if view.Top|view.Bottom|view.Left|view.Right != 0 {
			view.Projection = avcodec.ProjectionEquirectangularTile
		}
	default:
		d.warn("Unknown projection type: %s", kindName(kind))
		return nil
	}
	t.spherical = &view
	return nil
}

// readParts reads the atoms in an atom that belongs to the video extension of QuickTime.
//
// Parameters:
//   - a: the container.
//   - read: this function reads one atom. The size includes the 8 bytes at the start of the atom. The result is false if the
//     atom is not known.
func (d *demuxer) readParts(a atom, read func(part atom) (known bool, err error)) error {
	for left := a.size; left > 0; {
		size := int64(int32(d.r.Big32()))
		if size < 8 || size > left {
			return damaged("the size of an atom in '%s' is not correct", kindName(a.kind))
		}
		part := atom{kind: d.r.Tag(), size: size}
		known, err := read(part)
		if err != nil {
			return err
		}
		if !known {
			d.warn("Unknown tag in %s: %s", kindName(a.kind), kindName(part.kind))
			d.r.Skip(size - 8)
		}
		left -= size
	}
	return nil
}

// readVideoExtension reads the extension of QuickTime for stereoscopic and spherical video.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readVideoExtension(a atom) error {
	if d.last() == nil {
		return nil
	}
	if a.size < 8 {
		return damaged("the vexu atom is empty")
	}
	return d.readParts(a, func(part atom) (bool, error) {
		part.size -= 8
		switch part.kind {
		case "proj":
			return true, d.readProjection(part)
		case "eyes":
			return true, d.readEyes(part)
		case "pack":
			return true, d.readPacking(part)
		}
		return false, nil
	})
}

// projections gives the projection for each code of QuickTime.
var projections = map[string]avcodec.Projection{
	"rect": avcodec.ProjectionRectilinear, "equi": avcodec.ProjectionEquirectangular,
	"hequ": avcodec.ProjectionHalfEquirectangular, "fish": avcodec.ProjectionFisheye,
	"prim": avcodec.ProjectionParametricImmersive,
}

// readProjection reads the projection of the video.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readProjection(a atom) error {
	const size = 16 // The size of the "prji" atom.
	if a.size < size {
		return damaged("the size of the proj atom is not correct")
	}
	if found := int32(d.r.Big32()); found < size {
		return damaged("the size of the prji atom is not correct")
	} else if found > size {
		d.warn("Box has more bytes (%d) than prji box required (16) ", found)
	}
	if kind := d.r.Tag(); kind != "prji" {
		return damaged("the proj atom contains '%s'", kindName(kind))
	}
	if version := d.r.Big32(); version != 0 {
		return damaged("the version of the prji atom is not supported")
	}
	kind := d.r.Tag()
	projection, known := projections[kind]
	if !known {
		return damaged("the projection '%s' is not known", kindName(kind))
	}
	d.last().spherical = &avcodec.Spherical{Projection: projection}
	return nil
}

// readPacking reads the arrangement of the two views in the picture.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readPacking(a atom) error {
	arrangement := avcodec.Stereo2D
	err := d.readParts(a, func(part atom) (bool, error) {
		if part.kind != "pkin" {
			return false, nil
		}
		if part.size != 16 {
			return true, damaged("the size of the pkin atom is not correct")
		}
		d.r.Skip(4)
		switch kind := d.r.Tag(); kind {
		case "side":
			arrangement = avcodec.StereoSideBySide
		case "over":
			arrangement = avcodec.StereoTopBottom
		case noFormat: // A different layer gives the value.
		default:
			d.warn("Unknown tag in pkin: %s", kindName(kind))
			d.r.Skip(part.size - 8)
		}
		return true, nil
	})
	if err == nil && arrangement != avcodec.Stereo2D {
		d.last().setStereo().Type = arrangement
	}
	return err
}

// readNested reads the start of the only atom in a different atom.
//
// Parameters:
//   - part: the container. Its size includes the 8 bytes at its start.
//   - kind: the necessary type of the atom.
func (d *demuxer) readNested(part atom, kind string) error {
	const size = 16
	if part.size != size+8 || d.r.Big32() != size || d.r.Tag() != kind {
		return damaged("the atom '%s' is not correct", kindName(part.kind))
	}
	d.r.Skip(4)
	return nil
}

// readEyes reads which views the video has, and the distance between the lenses.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readEyes(a atom) error {
	found := avcodec.NewStereo3D(avcodec.Stereo2D)
	found.View, found.DisparityAdjustment = avcodec.ViewUnspecified, avcodec.SideRational{Den: 1}
	err := d.readParts(a, func(part atom) (bool, error) {
		r := d.r
		switch part.kind {
		case "stri", "hero":
			if part.size != 13 {
				return true, damaged("the size of the '%s' atom is not correct", part.kind)
			}
			r.Skip(4)
			value := r.Byte()
			if part.kind == "stri" {
				const left, right, inverse = 1, 2, 8
				if value&inverse != 0 {
					found.Flags |= 1
				}
				if value&(left|right) != 0 {
					found.Type = avcodec.StereoUnspecified
				}
				switch value & (left | right) {
				case left | right:
					found.View = avcodec.ViewPacked
				case left:
					found.View = avcodec.ViewLeft
				case right:
					found.View = avcodec.ViewRight
				}
			} else if eye := avcodec.StereoEye(value); eye <= avcodec.EyeRight {
				found.PrimaryEye = eye
			} else {
				d.warn("Unknown hero eye type: %d", value)
			}
		case "cams":
			if err := d.readNested(part, "blin"); err != nil {
				return true, err
			}
			found.Baseline = r.Big32()
		case "cmfy":
			if err := d.readNested(part, "dadj"); err != nil {
				return true, err
			}
			found.DisparityAdjustment = sideRational(r.Big32(), 10000)
		default:
			return false, nil
		}
		return true, nil
	})
	if err != nil || found.Type == avcodec.Stereo2D {
		return err
	}

	// The atom does not give the arrangement of the views. Thus keep the arrangement from a different atom.
	stereo := d.last().setStereo()
	if stereo.Type != avcodec.Stereo2D {
		found.Type = stereo.Type
	}
	found.FieldOfView = stereo.FieldOfView
	*stereo = found
	return nil
}

// readFieldOfView reads the horizontal field of view.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readFieldOfView(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	if a.size != 4 {
		return damaged("the size of the hfov atom is not correct")
	}
	t.setStereo().FieldOfView = sideRational(d.r.Big32(), 1000)
	return nil
}

// readSphericalText reads the description of spherical video from the old format, which is XML.
//
// Parameters:
//   - text: the text.
func (t *track) readSphericalText(text string) {
	text = strings.ToLower(text)
	// after returns the text that starts at an element.
	after := func(element string) string {
		if i := strings.Index(text, "<gspherical:"+element+">"); i >= 0 {
			return text[i:]
		}
		return ""
	}
	if t.spherical != nil || after("stitchingsoftware") == "" || !strings.Contains(after("spherical"), "true") ||
		!strings.Contains(after("stitched"), "true") || !strings.Contains(after("projectiontype"), "equirectangular") {
		return
	}
	t.spherical = &avcodec.Spherical{Projection: avcodec.ProjectionEquirectangular}
	if after("stereomode") != "" && t.stereo == nil {
		switch stereo := t.setStereo(); {
		case strings.Contains(text, "left-right"):
			stereo.Type = avcodec.StereoSideBySide
		case strings.Contains(text, "top-bottom"):
			stereo.Type = avcodec.StereoTopBottom
		}
	}
	// The text also gives the orientation of the view, but FFmpeg always gets zero from it.
}
