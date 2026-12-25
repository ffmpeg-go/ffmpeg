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

// Command fused finds the fused operations that the compiler makes for arm64.
//
// On arm64, Go can join a multiplication and an addition to one operation that rounds only one time. The result then
// has a different last bit than on amd64 and than in the C code. An explicit conversion of the product prevents this:
//
//	sum += float64(a * b)
//
// Usage:
//
//	fused PACKAGES
//
// The output is the source line of each fused operation. The exit code is 1 if there is one. The command does not show
// the lines that call math.FMA.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// operation finds the instructions that multiply and add, with their position in the source.
var operation = regexp.MustCompile(`\((/[^()]*\.go):(\d+)\)\tFN?M(?:ADD|SUB)[SD]\t`)

// line is the position of a line in the source.
type line struct {
	file   string
	number int
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "fused:", err)
		os.Exit(1)
	}
}

// run compiles the packages with and without the vector package, and writes the lines with fused operations.
//
// Parameters:
//   - packages: the packages.
//   - out: the destination of the lines.
func run(packages []string, out io.Writer) error {
	if len(packages) == 0 {
		return errors.New("give one package or more")
	}
	var lines []line
	for _, level := range []string{"simd", "nosimd"} {
		build := exec.Command("go", append([]string{"build", "-gcflags=-S"}, packages...)...)
		build.Env = append(os.Environ(), "GOARCH=arm64", "GOEXPERIMENT="+level)
		assembly, err := build.CombinedOutput()
		if err != nil {
			return fmt.Errorf("the compiler failed: %w\n%s", err, assembly[max(0, len(assembly)-2000):])
		}
		lines = append(lines, find(assembly)...)
	}
	slices.SortFunc(lines, func(a, b line) int {
		return cmp.Or(strings.Compare(a.file, b.file), cmp.Compare(a.number, b.number))
	})
	found := false
	for _, l := range slices.Compact(lines) {
		text, err := l.read()
		if err != nil {
			return err
		}
		if !strings.Contains(text, "math.FMA(") {
			found = true
			fmt.Fprintf(out, "%s:%d: %s\n", l.file, l.number, strings.TrimSpace(text))
		}
	}
	if found {
		return errors.New("use an explicit conversion for each product in these lines, or for the values that they use")
	}
	return nil
}

// find returns the lines that have fused operations.
//
// Parameters:
//   - assembly: the output of the compiler.
func find(assembly []byte) []line {
	var lines []line
	for _, match := range operation.FindAllSubmatch(assembly, -1) {
		number, _ := strconv.Atoi(string(match[2]))
		lines = append(lines, line{string(match[1]), number})
	}
	return lines
}

// read returns the text of the line.
func (l line) read() (string, error) {
	data, err := os.ReadFile(l.file)
	if err != nil {
		return "", err
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for range l.number {
		scanner.Scan()
	}
	return scanner.Text(), scanner.Err()
}
