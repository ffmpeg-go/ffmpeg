// Copyright (c) 2026 Jun Zhao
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

// Ported to Go from libavformat/tests/id3v2.c, libavformat/tests/id3v2enc.c and libavformat/tests/id3v2chap.c in FFmpeg 9.1.

package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/file"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// newInput returns an input for the functions that read tags.
//
// Parameters:
//   - resource: the file.
//   - show: the function that gets the messages.
func newInput(resource avformat.Resource, show func(string)) *avformat.Input {
	return &avformat.Input{Reader: avformat.NewReader(resource), Warn: show, TraceID3: show, Start: avutil.NoTimestamp}
}

// dumpID3 shows the frames and the metadata of the ID3v2 tag in a file.
//
// Parameters:
//   - args: the name of the file.
func dumpID3(args []string) error {
	if len(args) != 1 {
		return errors.New("give one file")
	}
	file, err := avformat.OpenResource(args[0], false)
	if err != nil {
		return err
	}
	defer file.Close()
	tag := id3.Read(newInput(file, func(message string) { fmt.Println(message) }), "ID3")
	for key, value := range tag.Metadata.All() {
		fmt.Printf("%s=%s\n", key, value)
	}
	return nil
}

// testEmptyTags writes tags without metadata. FATE also expects the length that a used C structure has at the start, but
// each tag of the port starts with a new writer.
func testEmptyTags([]string) error {
	for version := 3; version <= 4; version++ {
		for number := range 3 {
			tag := id3.NewWriter(version, "ID3").Finish(10)
			fmt.Printf("version=%d tag=%d initial_len=0 declared=%d actual=%d\n", version, number, id3.Size(tag), len(tag))
		}
	}
	return nil
}

// showChapters reads a tag and shows its chapters.
//
// Parameters:
//   - data: the tag.
func showChapters(data []byte) {
	in := newInput(&testmedia.Memory{Data: data}, func(string) {})
	in.TraceID3 = nil
	tag := id3.Read(in, "ID3")
	tag.Apply(in)
	fmt.Printf("chapters=%d", len(in.Chapters))
	if album, ok := tag.Metadata.Get("album"); ok {
		fmt.Printf(" album=%s", album)
	}
	fmt.Println()
	for i, c := range in.Chapters {
		title, ok := c.Metadata.Get("title")
		if !ok {
			title = "(missing)"
		}
		fmt.Printf("chapter=%d time_base=%d/%d start=%d end=%d title=%s", i, c.TimeBase.Num, c.TimeBase.Den, c.Start, c.End, title)
		if artist, ok := c.Metadata.Get("artist"); ok {
			fmt.Printf(" artist=%s", artist)
		}
		fmt.Println()
	}
}

// chapterTag writes a tag with two chapters. It returns the tag and the position of the first chapter.
//
// Parameters:
//   - version: the version of the tag.
//   - title: the number of letters in the title of the first chapter.
//   - padding: the number of empty bytes.
func chapterTag(version, title, padding int) (tag []byte, chapter int, err error) {
	out := &avformat.Output{Warn: func(string) {}}
	milliseconds := avutil.Rational{Num: 1, Den: 1000}
	out.AddChapter(0, milliseconds, 0, 1000, strings.Repeat("L", title))
	out.AddChapter(1, milliseconds, 1000, 2000, "End")
	w := id3.NewWriter(version, "ID3")
	if err := w.AddMetadata(out); err != nil {
		return nil, 0, err
	}
	tag = w.Finish(padding)
	fmt.Printf("version=%d declared=%d actual=%d\n", version, id3.Size(tag), len(tag))
	if chapter = bytes.Index(tag, []byte("CHAP")); chapter < 0 {
		return nil, 0, errors.New("the tag has no chapter")
	}
	fmt.Printf("CHAP size bytes=% x\n", tag[chapter+4:chapter+8])
	showChapters(tag)
	return tag, chapter, nil
}

// testChapters writes chapters, and reads them again with incorrect sizes.
func testChapters([]string) error {
	for version := 3; version <= 4; version++ {
		if err := testDamagedChapters(version); err != nil {
			return err
		}
	}
	return testAmbiguousChapters()
}

// testDamagedChapters reads chapters that contain incorrect frames.
//
// Parameters:
//   - version: the version of the tag.
func testDamagedChapters(version int) error {
	tag, chapter, err := chapterTag(version, 150, 10)
	if err != nil {
		return err
	}
	if version == 4 {
		// The size has 8 bits in each byte. The title has capital letters at the position that a size with 7 bits gives.
		copy(tag[chapter+6:], "\x00\xb6")
		fmt.Println("non-synchsafe CHAP version=4")
		showChapters(tag)

		// This position now has an empty frame.
		size := tag[chapter+10+0x36+4:][:4]
		saved := bytes.Clone(size)
		clear(size)
		fmt.Println("high-bit plain CHAP with fitting fake header version=4")
		showChapters(tag)
		copy(size, saved)
		copy(tag[chapter+6:], "\x01\x36")
	}

	// Divide the frame of the title: the first part is an artist with bytes after its end, and the second is the title.
	i := bytes.Index(tag[chapter:], []byte("TIT2"))
	if i < 0 {
		return errors.New("the chapter has no title")
	}
	title := tag[chapter+i:]
	encoding := title[10]
	copy(title, "TPE1")
	copy(title[6:], "\x00\x0c")
	title[13] = 0
	copy(title[22:], "TIT2\x00\x00")
	size := "\x00\x82"
	if version == 4 {
		size = "\x01\x02"
	}
	copy(title[28:], size+"\x00\x00"+string(encoding))
	fmt.Printf("trailing text subframe version=%d\n", version)
	showChapters(tag)

	copy(title, "TIT2\x7f\x7f\x7f\x7f")
	fmt.Printf("invalid subframe version=%d\n", version)
	showChapters(tag)
	return nil
}

// testAmbiguousChapters reads chapters whose size is possible with 7 bits and with 8 bits in each byte.
func testAmbiguousChapters() error {
	tag, chapter, err := chapterTag(4, 224, 300)
	if err != nil {
		return err
	}
	const size, second = 256, 45 // The sizes of the first chapter and of the full frame of the second one.
	next := tag[chapter+10+size:]
	if len(next) < second+27 {
		return errors.New("the tag is too short")
	}
	saved := bytes.Clone(next[:second])
	copy(next, "TPE1\x00\x00\x00\x00\x00\x00TALB\x00\x00\x00\x07\x00\x00\x03World\x00"+string(saved))
	fmt.Println("empty next frame version=4")
	showChapters(tag)
	copy(next, saved)
	clear(next[second:][:27])

	copy(tag[chapter+6:], "\x01\x00")
	fmt.Println("ambiguous plain CHAP version=4")
	showChapters(tag)
	return nil
}
