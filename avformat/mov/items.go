// Streams and groups for still pictures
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
	"errors"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/exif"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// addPictures completes the streams for the coded pictures, and makes the groups for the pictures that are made from others.
func (d *demuxer) addPictures() error {
	p := &d.pictures
	for _, i := range p.items {
		if i.track != nil {
			if err := d.finishItemTrack(i); err != nil {
				return err
			}
		}
	}
	for _, derived := range p.derivations {
		if derived.item.kind != "tmap" {
			if err := d.addTiles(derived); err != nil {
				return err
			}
		}
	}
	for _, derived := range p.derivations {
		if derived.item.kind == "tmap" {
			if err := d.addGainMap(derived); err != nil {
				return err
			}
		}
	}
	for _, i := range p.items {
		for _, link := range i.links {
			switch {
			case link.kind != "auxl":
			case i.alpha:
				d.addAlpha(link.item, i)
			case i.gainMap:
				d.addAppleGainMap(link.item, i)
			}
		}
	}
	return nil
}

// itemPosition returns the position of the data of an item in the file.
//
// Parameters:
//   - i: the item.
func (d *demuxer) itemPosition(i *item) (int64, error) {
	start := int64(0)
	if i.inside {
		if start = d.pictures.data; start == 0 {
			return 0, damaged("Missing idat box for item %d", i.id)
		}
	}
	if start > math.MaxInt64-i.position {
		return 0, damaged("the position of the item %d is not correct", i.id)
	}
	return start + i.position, nil
}

// readItem goes to the data of an item and reads it. After this, the reader is at the same position as before.
//
// Parameters:
//   - i: the item.
//   - read: the function that reads the data.
func (d *demuxer) readItem(i *item, read func() error) error {
	if !d.r.Seekable() {
		return damaged("the program cannot read the item %d, because the input is not seekable", i.id)
	}
	position, err := d.itemPosition(i)
	if err != nil {
		return err
	}
	before := d.r.Tell()
	if err := d.r.SeekTo(position); err != nil {
		return err
	}
	return errors.Join(read(), d.r.SeekTo(before))
}

// finishItemTrack completes the stream for a coded picture.
//
// Parameters:
//   - i: the picture.
func (d *demuxer) finishItemTrack(i *item) error {
	t, s := i.track, i.track.stream
	position, err := d.itemPosition(i)
	if err != nil {
		return err
	}
	s.Width, s.Height = i.width, i.height
	t.sampleSize = uint32(i.size)
	t.fixedSize, t.sampleCount = t.sampleSize, 1
	t.chunks, t.chunkCount = []int64{position}, 1
	if missing, _ := t.check(); missing {
		return damaged("the picture %d has no data", i.id)
	}
	if err := d.describeItem(i, &s.SideData); err != nil {
		return err
	}
	d.describe(i, &s.Metadata, &s.Disposition)
	d.buildIndex(t)
	t.sampleTables = sampleTables{sampleSize: t.sampleSize, runs: t.runs}
	return nil
}

// describe gives the name and the purpose of an item to its stream or group.
//
// Parameters:
//   - i: the item.
//   - metadata, disposition: the destinations.
func (d *demuxer) describe(i *item, metadata *avutil.Dict, disposition *avformat.Disposition) {
	if i.name != "" {
		metadata.Set("title", i.name)
	}
	if int64(i.id) == d.pictures.primary {
		*disposition |= avformat.DispositionDefault
	}
}

// describeItem reads the metadata of an item. Then it gives the properties of the item to its stream or group.
//
// Parameters:
//   - i: the item.
//   - list: the side data of the stream or the group.
func (d *demuxer) describeItem(i *item, list *avcodec.SideDataList) error {
	for _, source := range i.describedBy {
		if source.kind != "Exif" {
			continue
		}
		if err := d.readItem(source, func() error { return d.readEXIF(i, source.size) }); err != nil {
			d.warn("Unable to parse Exif metadata")
			if d.in.Detection&avformat.DetectExplode != 0 {
				return err
			}
		}
	}
	i.addSideData(list, true)
	return nil
}

// readEXIF reads the EXIF metadata of an item.
//
// Parameters:
//   - i: the item.
//   - size: the number of bytes of the metadata.
func (d *demuxer) readEXIF(i *item, size int64) error {
	i.metadata = nil
	data, err := d.bytes(size)
	if err != nil {
		return err
	}
	metadata, err := exif.Parse(data, exif.Offset)
	if err != nil {
		return err
	}
	metadata.Remove(exif.Orientation) // Only the property of the item gives the correct rotation.
	i.metadata = metadata
	return nil
}

// addSideData gives the properties of an item to a list of side data. It does not replace the elements of the list.
//
// Parameters:
//   - list: the list.
//   - metadata: also add the EXIF metadata.
func (i *item) addSideData(list *avcodec.SideDataList, metadata bool) {
	add := func(kind avcodec.SideDataType, data []byte) {
		if !list.Has(kind) {
			list.Set(kind, data)
		}
	}
	if metadata && i.metadata != nil && len(i.metadata.Entries) != 0 {
		add(avcodec.SideEXIF, i.metadata.Append(nil, exif.TIFF))
	}
	if i.rotation != 0 || i.flipHorizontal || i.flipVertical {
		m := avcodec.NewRotation(float64(-i.rotation))
		m.Flip(i.flipHorizontal, i.flipVertical)
		add(avcodec.SideDisplayMatrix, avcodec.PackSideData(m))
	}
	if len(i.profile) != 0 {
		add(avcodec.SideICCProfile, i.profile)
	}
}

// addTo adds the stream or the group of an item to a group. The result is false if the item has neither of them, or if the group
// already contains it.
//
// Parameters:
//   - g: the group.
func (i *item) addTo(g *avformat.StreamGroup) bool {
	before := len(g.Entries)
	switch {
	case i.track != nil:
		g.AddStreams(i.track.stream)
	case i.group != nil:
		g.AddGroups(i.group)
	}
	return len(g.Entries) != before
}

// addTiles makes a group for a picture that consists of tiles.
//
// Parameters:
//   - derived: the picture.
func (d *demuxer) addTiles(derived derivation) error {
	i := derived.item
	grid := &avformat.TileGrid{Tiles: make([]avformat.Tile, len(derived.inputs))}
	tiles := make([]*item, len(derived.inputs))
	group := avformat.StreamGroup{}
	for n, id := range derived.inputs {
		tile := d.pictures.find(id)
		if tile == nil || tile.track == nil {
			d.warn("HEIF item id %d referenced by grid id %d doesn't exist or has no stream", id, i.id)
			return nil
		}
		s := tile.track.stream
		grid.Tiles[n].Entry = group.Add(s) // One picture can be in the grid many times.
		tiles[n] = tile
		if int64(tile.id) != d.pictures.primary {
			s.Disposition |= avformat.DispositionDependent
		}
	}
	read := func() error { return d.readGrid(grid, tiles) }
	if i.kind == "iovl" {
		read = func() error { return d.readOverlay(grid) }
	}
	if err := d.readItem(i, read); err != nil {
		return err
	}
	i.group = d.in.AddGroup(int64(i.id), grid)
	i.group.Entries = group.Entries
	if err := d.describeItem(i, &i.group.SideData); err != nil {
		return err
	}
	d.describe(i, &i.group.Metadata, &i.group.Disposition)
	return nil
}

// readLong tells how many bytes the numbers in the description of a grid have.
func (d *demuxer) readLong() (long bool) {
	d.r.Skip(1) // The version.
	return d.r.Byte()&1 != 0
}

// readGrid reads the number of rows and columns of a grid, and calculates the position of each tile.
//
// Parameters:
//   - grid: the destination. It already contains the tiles without a position.
//   - tiles: the items of the tiles.
func (d *demuxer) readGrid(grid *avformat.TileGrid, tiles []*item) error {
	long := d.readLong()
	rows, columns := int(d.r.Byte())+1, int(d.r.Byte())+1
	grid.Width, grid.Height = int(int32(d.readItemID(long))), int(int32(d.readItemID(long)))
	if len(tiles) != rows*columns {
		return damaged("the number of tiles is not correct")
	}
	for i := range columns {
		grid.CodedWidth += tiles[i].width
	}
	for i := range rows {
		grid.CodedHeight += tiles[i*columns].height
	}
	if grid.CodedWidth == 0 || grid.CodedHeight == 0 || grid.CodedWidth > math.MaxInt32 || grid.CodedHeight > math.MaxInt32 {
		return damaged("the size of the picture is not correct")
	}
	next, y := 0, 0
	for y < grid.CodedHeight {
		first, x := next, 0
		for ; x < grid.CodedWidth && next < len(tiles); next++ {
			grid.Tiles[next].Horizontal, grid.Tiles[next].Vertical = x, y
			x += tiles[next].width
		}
		if x != grid.CodedWidth || first == next {
			return damaged("Non uniform HEIF tiles")
		}
		y += tiles[first].height
	}
	if y > grid.CodedHeight || next != len(tiles) {
		return damaged("Non uniform HEIF tiles")
	}
	return nil
}

// readOverlay reads the description of a picture on which other pictures lie at given positions.
//
// Parameters:
//   - grid: the destination. It already contains the tiles without a position.
func (d *demuxer) readOverlay(grid *avformat.TileGrid) error {
	long := d.readLong()
	for i := range grid.Background {
		grid.Background[i] = uint8(d.r.Big16())
	}
	number := func() int {
		if long {
			return int(int32(d.r.Big32()))
		}
		return int(d.r.Big16())
	}
	grid.Width, grid.Height = number(), number()
	grid.CodedWidth, grid.CodedHeight = grid.Width, grid.Height
	for i := range grid.Tiles {
		grid.Tiles[i].Horizontal, grid.Tiles[i].Vertical = number(), number()
	}
	return nil
}

// addGainMap makes a group for a picture and the map that changes its brightness, as in ISO 21496-1.
//
// Parameters:
//   - derived: the result of the change.
func (d *demuxer) addGainMap(derived derivation) error {
	i := derived.item
	if !d.r.Seekable() {
		d.warn("tmap box with non seekable input")
		return nil
	}
	layers := &avformat.LayeredVideo{Kind: avformat.LayerGainMap, Width: i.width, Height: i.height}
	group := avformat.StreamGroup{}
	parts := make([]*item, len(derived.inputs))
	for n, id := range derived.inputs {
		part := d.pictures.find(id)
		if part == nil || part.track == nil && part.group == nil {
			d.warn("HEIF item id %d referenced by tmap id %d doesn't exist or has no stream", id, i.id)
			return nil
		}
		if !part.addTo(&group) {
			return damaged("the picture %d changes its own brightness", id)
		}
		if parts[n] = part; part.hidden {
			*part.disposition() |= avformat.DispositionDependent
		}
	}

	var data []byte
	err := d.readItem(i, func() (err error) {
		d.r.Skip(1) // The version.
		if data, err = d.bytes(i.size - 1); err == nil && int64(len(data)) != i.size-1 {
			err = io.ErrUnexpectedEOF
		}
		return err
	})
	if err != nil {
		return err
	}
	gain, err := avcodec.ParseGainMap(data)
	if err != nil {
		d.warn("Invalid ISO 21496-1 gain map payload")
		if d.in.Detection&(avformat.DetectExplode|avformat.DetectCompliant&^avformat.DetectCareful) != 0 {
			return err
		}
		return nil
	}
	for n, part := range parts {
		if part.hidden {
			layers.Enhancement = n
			part.sideData().Set(avcodec.SideGainMap, avcodec.PackSideData(gain))
			part.unlink(parts[1-n]) // Thus the program does not make a second group for the same pictures.
			break
		}
	}
	i.group = d.in.AddGroup(int64(i.id), layers)
	i.group.Entries = group.Entries
	if err := d.describeItem(i, &i.group.SideData); err != nil {
		return err
	}
	d.describe(i, &i.group.Metadata, &i.group.Disposition)
	return nil
}

// disposition returns the purpose of the stream or the group of an item.
func (i *item) disposition() *avformat.Disposition {
	if i.track != nil {
		return &i.track.stream.Disposition
	}
	return &i.group.Disposition
}

// sideData returns the side data of the stream or the group of an item.
func (i *item) sideData() *avcodec.SideDataList {
	if i.track != nil {
		return &i.track.stream.SideData
	}
	return &i.group.SideData
}

// unlink removes the reference that tells that an item is an auxiliary picture for a different item.
//
// Parameters:
//   - other: the different item.
func (i *item) unlink(other *item) {
	for n, link := range i.links {
		if link.kind == "auxl" && link.item == other {
			last := len(i.links) - 1
			i.links[n] = i.links[last]
			i.links = i.links[:last]
			return
		}
	}
}

// addPair makes a group for a picture and a second picture that belongs to it. The result is nil if one of them has no stream.
//
// Parameters:
//   - base, extra: the pictures.
//   - kind: the purpose of the second picture.
func (d *demuxer) addPair(base, extra *item, kind avformat.LayerKind) *avformat.StreamGroup {
	group := avformat.StreamGroup{}
	if !base.addTo(&group) || !extra.addTo(&group) {
		d.warn("HEIF item %d or its base doesn't reference a stream or group", extra.id)
		return nil
	}
	g := d.in.AddGroup(int64(extra.id), &avformat.LayeredVideo{Kind: kind, Enhancement: 1, Width: base.width, Height: base.height})
	g.Entries = group.Entries
	return g
}

// addAlpha makes a group for a picture and its alpha channel.
//
// Parameters:
//   - base: the picture.
//   - alpha: the alpha channel.
func (d *demuxer) addAlpha(base, alpha *item) {
	if g := d.addPair(base, alpha, avformat.LayerAlpha); g != nil {
		base.addSideData(&g.SideData, true)
	}
}

// addAppleGainMap makes a group for a picture and the map that changes its brightness, as in the files from a telephone of Apple.
// The private data of the camera gives the parameters.
//
// Parameters:
//   - base: the picture.
//   - gainMap: the map.
func (d *demuxer) addAppleGainMap(base, gainMap *item) {
	room, known := appleHeadroom(base.metadata)
	if !known {
		return
	}
	g := d.addPair(base, gainMap, avformat.LayerGainMap)
	if g == nil {
		return
	}
	zero, one := avcodec.SideRational{Num: 0, Den: 1}, avcodec.SideRational{Num: 1, Den: 1}
	first := avcodec.GainMapChannel{
		Min: zero, Max: avcodec.NewSideRational(avutil.FromFloat(room, math.MaxInt32)), Gamma: one, BaseOffset: zero, AlternateOffset: zero,
	}
	gain := avcodec.GainMap{BaseColors: 1, BaseRoom: zero, AlternateRoom: first.Max, ChannelCount: 1}
	gain.Channels[0] = first
	gainMap.sideData().Set(avcodec.SideGainMap, avcodec.PackSideData(gain))
	base.addSideData(&g.SideData, false)
}

// appleHeadroom calculates the brightness that a gain map of Apple can add, as a power of two. The document "Applying Apple HDR
// effect to your photos" gives the formula.
//
// Parameters:
//   - metadata: the metadata of the picture. It can be nil.
//
// The second result is false if the metadata does not have the necessary values.
func appleHeadroom(metadata *exif.Directory) (room float64, known bool) {
	private := metadata.Find(exif.Camera, exif.MakerNote)
	if private == nil || private.Directory == nil {
		return 0, false
	}
	var values [2]float64
	for i, tag := range []uint16{0x21, 0x30} {
		e := private.Directory.Get(tag)
		if e == nil {
			continue
		}
		numbers := e.Rationals()
		if e.Type != exif.SignedRational || len(numbers) == 0 {
			return 0, false
		}
		values[i], known = numbers[0].Float(), true
	}
	if !known {
		return 0, false
	}
	switch bright, dark := values[0] >= 1, values[1] <= 0.01; {
	case !bright && dark:
		room = float64(-20*values[1]) + 1.8
	case !bright:
		room = float64(-0.101*values[1]) + 1.601
	case dark:
		room = float64(-70*values[1]) + 3
	default:
		room = float64(-0.303*values[1]) + 2.303
	}
	return room, room > 0
}
