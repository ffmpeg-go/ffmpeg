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

package avutil

import (
	"slices"
	"testing"
)

// colorNote is information that can depend on the colors.
type colorNote bool

func (colorNote) FrameDataName() string   { return "note" }
func (colorNote) DependsOnChannels() bool { return false }
func (c colorNote) DependsOnColor() bool  { return bool(c) }

// TestFrameDataWithoutColor removes the information that depends on the colors.
func TestFrameDataWithoutColor(t *testing.T) {
	list := FrameDataList{colorNote(false), colorNote(true), MatrixEncodingDolby}
	if left := list.WithoutColor(); !slices.Equal(left, FrameDataList{colorNote(false), MatrixEncodingDolby}) {
		t.Errorf("got %v", left)
	}
}

// TestFrameData changes the information about a frame. A frame that shares the information must not change.
func TestFrameData(t *testing.T) {
	var f Frame
	f.SideData = SetFrameData(f.SideData, MatrixEncodingDolby)
	shared := f.Share()
	f.SideData = SetFrameData(f.SideData, DownmixInfo{Center: 0.5})
	f.SideData = SetFrameData(f.SideData, MatrixEncodingDPLII)
	if got, found := FindFrameData[MatrixEncoding](f.SideData); !found || got != MatrixEncodingDPLII || len(f.SideData) != 2 {
		t.Errorf("got %v", f.SideData)
	}
	if !slices.Equal(shared.SideData, FrameDataList{MatrixEncodingDolby}) {
		t.Errorf("the other frame has %v", shared.SideData)
	}
	if _, found := FindFrameData[DownmixInfo](shared.SideData); found {
		t.Error("the other frame has information about a mix")
	}
	if left := f.SideData.WithoutChannels(); len(left) != 0 {
		t.Errorf("without channels: got %v", left)
	}
}
