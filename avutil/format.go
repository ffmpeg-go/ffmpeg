// Text with numbers in the format of C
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

package avutil

import (
	"fmt"
	"strings"
)

// Format is [fmt.Sprintf] with the C names for infinity and for results that are not numbers.
//
// Parameters:
//   - format, values: refer to fmt.Sprintf.
func Format(format string, values ...any) string {
	return cNames.Replace(fmt.Sprintf(format, values...))
}

// cNames changes the Go names of special numbers to those of C.
var cNames = strings.NewReplacer("+Inf", "inf", "-Inf", "-inf", "NaN", "nan")
