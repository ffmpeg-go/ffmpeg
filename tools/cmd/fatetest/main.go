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

// Command fatetest replaces the C programs that some tests of FATE start, such as libavformat/tests/seek.
//
// The name of the program selects the function. Thus make a link to this command for each function, with the name of the
// C program. The script scripts/fate.sh does this.
package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// programs lists the functions by the names of the C programs. The parameter is the arguments of the command.
var programs = map[string]func(args []string) error{
	"id3v2":              dumpID3,
	"id3v2chap":          testChapters,
	"id3v2enc":           testEmptyTags,
	"mpegaudiodecheader": dumpHeaders,
	"seek":               testSeeks,
}

func main() {
	name := filepath.Base(os.Args[0])
	program := programs[name]
	if program == nil {
		fmt.Fprintf(os.Stderr, "fatetest: there is no test program %q\n", name)
		os.Exit(1)
	}
	if err := program(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
		os.Exit(1)
	}
}
