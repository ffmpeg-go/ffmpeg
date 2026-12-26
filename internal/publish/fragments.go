// Streams that have one file for each fragment
// Copyright (c) 2012, 2013 Martin Storsjo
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

// Ported to Go from libavformat/hdsenc.c and libavformat/smoothstreamingenc.c in FFmpeg 9.1.

package publish

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// FragmentOptions are the names of the options that [Fragmenter] reads.
var FragmentOptions = []string{"window_size", "extra_window_size", "min_frag_duration", "remove_at_exit"}

// Fragmenter is the common part of the formats that write each fragment into its own file, in a directory with a manifest. A muxer
// embeds it.
type Fragmenter struct {
	Site
	Window int // The largest number of fragments in the manifest, or zero for all fragments.

	out          *avformat.Output
	extra        int   // The number of fragments that stay on the disk after the manifest does not have them.
	shortest     int64 // The shortest duration of a fragment in microseconds.
	removeAtExit bool
	first        []int64 // The first decoding time of each stream, or avutil.NoTimestamp.
}

// Fragment is a complete fragment.
type Fragment struct {
	Number          int
	Start, Duration int64    // In the time base of the stream.
	Files           []string // The addresses of its files.
}

// Open reads the options and makes the directory.
//
// Parameters:
//   - out: the output. Its address is the directory.
//   - o: the options.
//   - shortest: the usual value for the shortest duration of a fragment in microseconds.
func (f *Fragmenter) Open(out *avformat.Output, o *avutil.Options, shortest int) error {
	f.Window, f.extra = o.Int("window_size", 0, 0, math.MaxInt32), o.Int("extra_window_size", 5, 0, math.MaxInt32)
	f.shortest = int64(o.Int("min_frag_duration", shortest, 0, math.MaxInt32))
	f.removeAtExit = o.Bool("remove_at_exit", false)
	if err := o.Err(); err != nil {
		return err
	}
	f.out = out
	f.first = make([]int64, len(out.Streams))
	for i := range f.first {
		f.first[i] = avutil.NoTimestamp
	}
	f.Site.Start(out)
	return MakeOneDirectory(out.Address)
}

// HasShortest tells if the fragments have a shortest duration. If not, each key frame starts a fragment.
func (f *Fragmenter) HasShortest() bool { return f.shortest > 0 }

// Begins tells if a new fragment must begin with a packet. Call it for each packet.
//
// Parameters:
//   - p: the packet.
//   - hasVideo: the fragments have video. Then only video packets start a fragment.
//   - complete: the number of complete fragments.
func (f *Fragmenter) Begins(p *avcodec.Packet, hasVideo bool, complete int) bool {
	s, first := f.out.Streams[p.Stream], &f.first[p.Stream]
	if *first == avutil.NoTimestamp {
		*first = p.DTS
	}
	if !p.Key || hasVideo && s.Type != avcodec.Video {
		return false
	}
	end := int64(complete+1) * f.shortest
	return avutil.CompareTimes(p.DTS-*first, s.TimeBase, end, avutil.Microseconds) >= 0
}

// Trim deletes the files of the old fragments, and returns the other fragments.
//
// Parameters:
//   - fragments: all fragments that have files.
//   - more: the number of fragments that must stay, together with the ones from the options.
//   - final: the stream is complete.
func (f *Fragmenter) Trim(fragments []Fragment, more int, final bool) []Fragment {
	count := 0
	switch {
	case final && f.removeAtExit:
		count = len(fragments)
	case f.Window > 0:
		count = max(len(fragments)-f.Window-f.extra-more, 0)
	}
	for _, old := range fragments[:count] {
		f.remove(old.Files...)
	}
	return append(fragments[:0], fragments[count:]...)
}

// Clean deletes the files and directories that stay after all fragments, if the user wants an empty disk at the end.
//
// Parameters:
//   - addresses: the files, and then the directories.
func (f *Fragmenter) Clean(addresses ...string) {
	if f.removeAtExit {
		f.remove(addresses...)
	}
}

// remove deletes files and empty directories. A problem causes only a warning.
//
// Parameters:
//   - addresses: the files and directories.
func (f *Fragmenter) remove(addresses ...string) {
	for _, address := range addresses {
		if err := os.Remove(path(address)); err != nil {
			f.warn(fmt.Sprintf("cannot delete an old file: %v", err))
		}
	}
}

// MakeOneDirectory makes a directory. The directory that contains it must exist.
//
// Parameters:
//   - address: the address of the directory.
func MakeOneDirectory(address string) error {
	if err := os.Mkdir(path(address), permissions); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("cannot create the directory: %w", err)
	}
	return nil
}

// Rename changes the name of a file or a directory of this computer.
//
// Parameters:
//   - from, to: the addresses.
func Rename(from, to string) error { return os.Rename(path(from), path(to)) }

// Patch replaces some bytes in a file of this computer.
//
// Parameters:
//   - address: the address of the file.
//   - position: the position of the first byte.
//   - data: the bytes.
func Patch(address string, position int64, data []byte) error {
	file, err := os.OpenFile(path(address), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = file.WriteAt(data, position)
	return errors.Join(err, file.Close())
}
