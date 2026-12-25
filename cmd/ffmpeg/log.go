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
	"fmt"
	"io"
)

// logLevel selects the messages to show. A larger value shows more messages. The values are the same as in
// FFmpeg.
type logLevel int

const (
	logError   logLevel = 16
	logWarning logLevel = 24
	logInfo    logLevel = 32
)

// logLevels gives the names of the levels.
var logLevels = map[string]logLevel{
	"quiet": -8, "panic": 0, "fatal": 8, "error": logError, "warning": logWarning, "info": logInfo,
	"verbose": 40, "debug": 48, "trace": 56,
}

// parseLogLevel reads a level, which can be a name or a number.
//
// Parameters:
//   - s: the text.
func parseLogLevel(s string) (logLevel, error) {
	if level, ok := logLevels[s]; ok {
		return level, nil
	}
	var n int
	if _, err := fmt.Sscan(s, &n); err != nil {
		return 0, fmt.Errorf("%q is not a log level", s)
	}
	return logLevel(n), nil
}

// logger shows messages.
type logger struct {
	level logLevel
	out   io.Writer
}

// print shows a message on its own line.
//
// Parameters:
//   - level: the level of the message.
//   - format, values: refer to [fmt.Printf].
func (l *logger) print(level logLevel, format string, values ...any) {
	if level <= l.level {
		fmt.Fprintf(l.out, format+"\n", values...)
	}
}
