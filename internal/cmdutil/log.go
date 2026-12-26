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

package cmdutil

import (
	"fmt"
	"io"
	"sync"
)

// LogLevel selects the messages to show. A larger value shows more messages. The values are the same as in
// FFmpeg.
type LogLevel int

const (
	LogError   LogLevel = 16
	LogWarning LogLevel = 24
	LogInfo    LogLevel = 32
)

// logLevels gives the names of the levels.
var logLevels = map[string]LogLevel{
	"quiet": -8, "panic": 0, "fatal": 8, "error": LogError, "warning": LogWarning, "info": LogInfo,
	"verbose": 40, "debug": 48, "trace": 56,
}

// ParseLogLevel reads a level, which can be a name or a number.
//
// Parameters:
//   - s: the text.
func ParseLogLevel(s string) (LogLevel, error) {
	if level, ok := logLevels[s]; ok {
		return level, nil
	}
	var n int
	if _, err := fmt.Sscan(s, &n); err != nil {
		return 0, fmt.Errorf("%q is not a log level", s)
	}
	return LogLevel(n), nil
}

// Logger shows messages. Several goroutines can use it at the same time.
type Logger struct {
	Level LogLevel
	Out   io.Writer

	lock sync.Mutex // Protects Out.
}

// Print shows a message on its own line.
//
// Parameters:
//   - level: the level of the message.
//   - format, values: refer to [fmt.Printf].
func (l *Logger) Print(level LogLevel, format string, values ...any) {
	if level <= l.Level {
		l.lock.Lock()
		defer l.lock.Unlock()
		fmt.Fprintf(l.Out, format+"\n", values...)
	}
}
