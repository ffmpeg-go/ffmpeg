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

// Command avx2 finds AVX-512 instructions in functions that use AVX2.
//
// A method of the package simd/archsimd can need AVX-512 although its vectors have only 256 bits. A processor that has only AVX2
// stops the program at such an instruction. A test does not find the error if the processor of the test has AVX-512.
//
// The command also finds functions that use the package simd and do not call kernel.FinishVectors. The scalar operations after such
// a function are very slow.
//
// Usage:
//
//	avx2 PACKAGES
//
// The output is the function, the source line and the instruction. The exit code is 1 if there is one. The command ignores the
// functions that the compiler makes for vectors with 512 bits.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
)

var (
	// function finds the start of a function.
	function = regexp.MustCompile(`^TEXT (\S+)\(SB\)`)
	// instruction finds an instruction with the prefix 0x62. In a 64-bit program, only AVX-512 uses this prefix.
	instruction = regexp.MustCompile(`^\s+(\S+\.(?:go|s):\d+)\s+0x[0-9a-f]+\s+62[0-9a-f]{10,}\s+(.*\S)`)
	// wide finds a register with 256 bits.
	wide = regexp.MustCompile(`\bY\d+\b`)
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "avx2:", err)
		os.Exit(1)
	}
}

// run compiles the packages that have vector code or assembly code for amd64, and writes the lines with AVX-512 instructions.
//
// Parameters:
//   - packages: the packages.
//   - out: the destination of the lines.
func run(packages []string, out io.Writer) error {
	if len(packages) == 0 {
		return errors.New("give one package or more")
	}
	list, err := command(append([]string{"list", "-tags", "ffasm", "-export", "-f",
		`{{.ImportPath}} {{.Dir}} {{.Export}} {{join .GoFiles ","}} {{join .SFiles " "}}`}, packages...)...)
	if err != nil {
		return err
	}
	objects, err := os.MkdirTemp("", "avx2")
	if err != nil {
		return err
	}
	defer os.RemoveAll(objects)
	var archives, filters []string
	for line := range strings.Lines(string(list)) {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		var vectorFiles []string
		for _, file := range strings.Split(fields[3], ",") {
			if strings.HasSuffix(file, "_vector.go") || strings.Contains(file, "_simd") {
				vectorFiles = append(vectorFiles, filepath.Join(fields[1], file))
			}
		}
		if len(vectorFiles) > 0 {
			filter, err := symbols(vectorFiles)
			if err != nil {
				return err
			}
			archives, filters = append(archives, fields[2]), append(filters, filter)
		}
		// The disassembler ignores the assembly files in the archive of a package. Thus the program assembles them again.
		for _, file := range fields[4:] {
			object := filepath.Join(objects, fmt.Sprint(len(archives), ".o"))
			_, err := command("tool", "asm", "-I", filepath.Join(runtime.GOROOT(), "pkg", "include"), "-p", fields[0], "-o", object,
				filepath.Join(fields[1], file))
			if err != nil {
				return err
			}
			archives, filters = append(archives, object), append(filters, "")
		}
	}
	lines, failures := make([][]string, len(archives)), make([]error, len(archives))
	var group sync.WaitGroup
	for i, archive := range archives {
		group.Go(func() {
			var assembly []byte
			assembly, failures[i] = command("tool", "objdump", "-s", filters[i], archive)
			lines[i] = find(assembly)
		})
	}
	group.Wait()
	if err := errors.Join(failures...); err != nil {
		return err
	}
	if found := slices.Concat(lines...); len(found) > 0 {
		fmt.Fprintln(out, strings.Join(found, "\n"))
		return errors.New("change these lines")
	}
	return nil
}

// symbols returns a regular expression that finds the functions of some files in an archive. The disassembler is very slow for
// large functions, thus the program does not examine the functions of the other files, which have no vector code.
//
// Parameters:
//   - files: the paths of the files.
func symbols(files []string) (string, error) {
	names := []string{"glob", "init"} // The compiler puts function literals of variables in functions with these names.
	for _, file := range files {
		tree, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			return "", err
		}
		for _, declaration := range tree.Decls {
			if f, isFunction := declaration.(*ast.FuncDecl); isFunction {
				names = append(names, regexp.QuoteMeta(f.Name.Name))
			}
		}
	}
	return `\.(` + strings.Join(names, "|") + `)([^\pL\pN_]|$)`, nil
}

// command runs the go command and returns its output.
//
// Parameters:
//   - arguments: the arguments.
func command(arguments ...string) ([]byte, error) {
	var messages bytes.Buffer
	cmd := exec.Command("go", arguments...)
	cmd.Env = append(os.Environ(), "GOARCH=amd64", "GOEXPERIMENT=simd")
	cmd.Stderr = &messages
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w\n%s", arguments[0], err, messages.Bytes())
	}
	return output, nil
}

// find returns the AVX-512 instructions with their functions and positions. It also returns the functions that use the package simd
// and leave data in the upper halves of the registers. The names of these functions must end with "Vector". The compiler adds "@simd256".
//
// Parameters:
//   - assembly: the output of the disassembler.
func find(assembly []byte) (lines []string) {
	name, clean := "", true
	finish := func() {
		if !clean {
			lines = append(lines, name+": there is no call of kernel.FinishVectors")
		}
	}
	for line := range strings.Lines(string(assembly)) {
		if match := function.FindStringSubmatch(line); match != nil {
			finish()
			name, clean = match[1], true
		} else if strings.Contains(line, "VZEROUPPER") {
			clean = true
		} else if strings.HasSuffix(name, "Vector@simd256") && wide.MatchString(line) {
			clean = false
		} else if match := instruction.FindStringSubmatch(line); match != nil && !strings.Contains(name, "512") {
			lines = append(lines, fmt.Sprintf("%s: %s: %s", name, match[1], match[2]))
		}
	}
	finish()
	return lines
}
