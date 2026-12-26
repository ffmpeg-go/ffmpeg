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

package picture

import (
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// Threads is the number of goroutines that decode a picture.
type Threads int

// ReadThreads reads the option threads. The descriptor of the decoder must have the name of this option.
//
// Parameters:
//   - options: the options.
func ReadThreads(options *avutil.Options) Threads {
	if n := options.NamedInt("threads", 0, 0, 1<<16, map[string]int{"auto": 0}); n != 0 {
		return Threads(n)
	}
	return Threads(runtime.GOMAXPROCS(0))
}

// Each decodes the independent parts of a picture. It returns after the last part.
//
// Parameters:
//   - count: the number of parts.
//   - decode: decodes the part with the number i. Different goroutines call it at the same time.
func (t Threads) Each(count int, decode func(i int)) {
	workers := min(int(t), count)
	if workers <= 1 {
		for i := range count {
			decode(i)
		}
		return
	}
	var next atomic.Int64
	var group sync.WaitGroup
	for range workers {
		group.Go(func() {
			for i := int(next.Add(1)) - 1; i < count; i = int(next.Add(1)) - 1 {
				decode(i)
			}
		})
	}
	group.Wait()
}
