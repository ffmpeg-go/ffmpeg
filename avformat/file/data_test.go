// Tests of the data protocol
// Copyright (c) 2026 The ffmpeg-go authors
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

package file

import (
	"context"
	"testing"

	"github.com/avsuite-go/ffmpeg/avformat"
)

// TestData reads data from addresses, and finds incorrect addresses.
func TestData(t *testing.T) {
	for _, test := range []struct{ address, want, contentType string }{
		{"data:text/plain;base64,QUJDRA==", "ABCD", "text/plain"},
		{"data:text/plain;charset=utf-8;base64,QUJDRA", "ABCD", "text/plain"},
		{"data:audio/x-raw,A,B", "A,B", "audio/x-raw"},
		{"data:,text", "text", ""},
	} {
		access := avformat.Access{Direction: avformat.ForReading, Context: context.Background()}
		file, err := access.Open(test.address)
		if err != nil {
			t.Errorf("%s: %v", test.address, err)
			continue
		}
		got := make([]byte, 10)
		n, _ := file.Read(got)
		if string(got[:n]) != test.want || file.(avformat.TypedResource).ContentType() != test.contentType {
			t.Errorf("%s: got %q", test.address, got[:n])
		}
	}
	for _, address := range []string{"data:text/plain", "data:text;base64,QUJD", "data:text/plain;base64,*"} {
		access := avformat.Access{Direction: avformat.ForReading}
		if _, err := access.Open(address); err == nil {
			t.Errorf("%s: there is no error", address)
		}
	}
}
