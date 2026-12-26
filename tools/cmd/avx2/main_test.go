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
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

// TestFind examines the output of the disassembler for functions with AVX2, with 512 bits, and with the package simd.
func TestFind(t *testing.T) {
	assembly := `TEXT example/a.rowAVX2(SB) /src/a_simd_amd64.go
  a_simd_amd64.go:74	0x956af8		c5d571d504		VPSRLW $0x4, Y5, Y5
  a_simd_amd64.go:75	0x956afd		62f27e2810ed		VPMOVUSWB Y5, X5
TEXT example/a.rowAsm(SB) /src/a_amd64.s
  a_amd64.s:9	0x956b10		62f17c281000		VMOVUPS 0(AX), Y0
TEXT example/a.rowVector@simd512(SB) /src/a.go
  a.go:12	0x7b6fe3		62f1f54858cb		VADDPD Z3, Z1, Z1
TEXT example/a.cleanVector@simd256(SB) /src/a.go
  a.go:22	0x7b7000		c5d571d504		VPSRLW $0x4, Y5, Y5
  a.go:23	0x7b7005		c5f877			VZEROUPPER
TEXT example/a.dirtyVector@simd256(SB) /src/a.go
  a.go:32	0x7b7010		c5d571d504		VPSRLW $0x4, Y5, Y5
`
	want := []string{"example/a.rowAVX2: a_simd_amd64.go:75: VPMOVUSWB Y5, X5", "example/a.rowAsm: a_amd64.s:9: VMOVUPS 0(AX), Y0",
		"example/a.dirtyVector@simd256: there is no call of kernel.FinishVectors"}
	if got := find([]byte(assembly)); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestSymbols makes sure that the expression finds the functions, the methods and the function literals of a file, but not other
// functions.
func TestSymbols(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a_simd_amd64.go")
	if err := os.WriteFile(file, []byte("package a\nfunc row() {}\nfunc (t *table) add() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	text, err := symbols([]string{file})
	if err != nil {
		t.Fatal(err)
	}
	expression := regexp.MustCompile(text)
	for name, want := range map[string]bool{
		"example/a.row": true, "example/a.row.func1": true, "example/a.row[go.shape.uint8]": true, "example/a.(*table).add": true,
		"example/a.row@simd512": true, "example/a.rowPlain": false, "example/a.arrow": false,
	} {
		if got := expression.MatchString(name); got != want {
			t.Errorf("%s: got %t, want %t", name, got, want)
		}
	}
}
