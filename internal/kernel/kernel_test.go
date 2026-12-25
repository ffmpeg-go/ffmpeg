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

package kernel

import (
	"slices"
	"testing"
)

// TestTable checks the selection order and that the table ignores unsupported versions.
func TestTable(t *testing.T) {
	table := New(func() int { return 0 })
	if got := table.Best(); got != 0 {
		t.Errorf("new table: Best() = %d, want the plain version", got)
	}

	table.Add("fast", func() int { return 1 }, true)
	table.Add("unsupported", func() int { return 2 }, false)
	if got := table.Best(); got != 1 {
		t.Errorf("after Add: Best() = %d, want 1", got)
	}

	var names []string
	for name := range table.All() {
		names = append(names, name)
	}
	if want := []string{"plain", "fast"}; !slices.Equal(names, want) {
		t.Errorf("All() names = %v, want %v", names, want)
	}
}
