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

package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ffmpeg-go/ffmpeg/internal/reftest"
	"github.com/ffmpeg-go/ffmpeg/internal/testmedia"
)

// TestStreamOptionsAgainstFFmpeg compares the options for the metadata, the dispositions and the selection of streams. The
// input is an Ogg file with three streams and three chapters.
func TestStreamOptionsAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	write(t, input, "in.wav", testmedia.WAVE(8000, 2, testmedia.Audio(8000, 2)))
	write(t, input, "tags.txt", []byte(";FFMETADATA1\ntitle=T\nBPS=5\nCHAPTER000=00:00:00.000\nCHAPTER000NAME=One\n"+
		"CHAPTER001=00:00:00.200\nCHAPTER001NAME=Two\nCHAPTER002=00:00:00.600\n"))
	reftest.FFmpeg(t, "-i", filepath.Join(input, "in.wav"), "-i", filepath.Join(input, "tags.txt"),
		"-map", "0", "-map", "0", "-map", "0", "-map_metadata", "1", "-c", "flac", "-bitexact",
		"-metadata:s:0", "title=First", "-metadata:s:1", "language=ger", "-metadata:s:1", "NUMBER_OF_BYTES=7",
		"-disposition:2", "default+forced", filepath.Join(input, "in.ogg"))
	var all []comparison
	for _, options := range []string{
		"-c copy", "-c copy -map 0", "-map 0 -c copy -metadata title=New -metadata:s title=All -metadata:s:a:1 title=",
		"-map 0 -c copy -metadata:c:1 title=Changed", "-map 0 -c copy -map_chapters -1", "-c copy -map 0 -map_metadata -1",
		"-c copy -map 0 -map_metadata 0:s:0", "-c copy -map 0 -map_metadata:s:2 0:s:1", "-c copy -map 0 -map_metadata:s 0:g",
		"-c copy -map 0:m:language:ger", "-c copy -map 0:m:title", "-c copy -map 0:1 -map 0:a:2",
		"-c copy -map 0:u -map -0:0?", "-c copy -map 0:i:5?", "-c copy -map 0:i:99?", "-map 0 -c copy -t 0.5", "-map 0 -c copy -ss 0.3 -to 0.7",
		"-map 0 -c flac", "-map 0 -c flac -keep_metadata BPS", "-map 0 -c flac -keep_metadata:s NUMBER_OF_BYTES",
		"-map 0 -c:0 flac -c:1 copy -c:2 flac -metadata:s:1 BPS=3", "-map 0 -c copy -serial_offset 5", "-map 0 -c copy -page_duration 0",
		"-map 0 -c copy -page_duration 100000", "-c copy -map 0 -bsf:0 noise=drop=not(mod(n\\,3))", "-c copy -map 0 -bsf null,noise=amount=3",
	} {
		all = append(all, comparison{args: "-i in.ogg " + options + " -bitexact OUT/out.ogg", out: "out.ogg"})
	}
	for _, options := range []string{
		"-map 0:v", "-map 0 -map -0", "-c copy -map 0:u:0", "-c copy -map 0 -map_metadata 1", "-c copy -map 0 -map_chapters 3", "-c copy -metadata:x a=b", "-c copy -metadata:c:9 a=b",
		"-c copy -map 0 -map_metadata:c:0 0:c:1", "-c copy -map 0 -bsf nosuch", "-c copy -map 0 -disposition nosuch", "-c copy -map 0 -map_metadata 0:s:9", "-c copy -metadata:p:0 a=b",
	} {
		all = append(all, comparison{args: "-i in.ogg " + options + " OUT/out.ogg", out: "out.ogg", failure: true})
	}
	for _, options := range []string{"-bsf null", "-bsf:0 noise=drop=eq(n\\,2)", "-bsf noise=drop=-3", "-bsf noise=dropamount=2", "-bsf noise=drop=-n:amount=if(mod(n\\,2)\\,-1\\,10)",
		"-bsf chomp", "-bsf dump_extra", "-bsf dump_extra=all", "-bsf setts=PTS*2", "-bsf setts=time_base=1/1000", "-bsf setts=time_base=1/1000:prescale=1",
		"-bsf setts=ts=TS+N*10+TB*8000:pts=NEXT_PTS-PREV_INDURATION:dts=PREV_INDTS+STARTDTS:duration=if(eq(N\\,2)\\,SR\\,NEXT_DURATION)", "-discard:0 all", "-ss 0.4", "-itsoffset 0.5"} {
		all = append(all, comparison{args: options + " -i in.ogg -map 0 -c copy -bitexact -f framecrc -"})
	}
	compareAll(t, input, all)
}

// TestStreamProperties examines the dispositions, the programs and the attachments, which an Ogg file cannot store.
func TestStreamProperties(t *testing.T) {
	c, err := parseArguments(strings.Fields("-i a -streamid 1:33 -program title=x:program_num=7:st=0:st=1 -disposition:a:1 dub+forced b"))
	if err != nil {
		t.Fatal(err)
	}
	o := c.outputs[0]
	if stream, code, err := parseStreamCode(o.optionSet["streamid"][0].text); stream != 1 || code != 33 || err != nil {
		t.Errorf("the option -streamid gives %d, %d and %v", stream, code, err)
	}
	for _, value := range []string{"1", "1:", "a:1", "1:2:3"} {
		if _, _, err := parseStreamCode(value); err == nil {
			t.Errorf("the option -streamid accepts %q", value)
		}
	}
}
