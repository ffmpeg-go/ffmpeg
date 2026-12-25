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

// Package ledger reads, checks and writes the parity ledger.
// The ledger is a CSV file with one row for each FFmpeg component.
package ledger

import (
	"cmp"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Status is the progress of one component.
type Status string

const (
	Todo       Status = "todo"
	InProgress Status = "in_progress"
	Done       Status = "done"
)

// Module is the part of the repository that a component belongs to.
type Module string

const (
	Core    Module = "core"
	GPL     Module = "gpl"
	X264    Module = "x264"
	GPU     Module = "gpu"
	Wrapper Module = "wrappers"
)

// Kinds lists the component types in the order that reports use.
var Kinds = []string{
	"decoder", "encoder", "demuxer", "muxer", "parser", "bsf", "filter", "protocol", "indev", "outdev", "hwaccel",
}

// Modules lists the modules in the order that reports use.
var Modules = []Module{Core, GPL, X264, GPU, Wrapper}

// header is the first row of the CSV file.
var header = []string{"kind", "name", "module", "builtin", "status", "go_package", "upstream_files", "upstream_deps"}

// Component is one row of the ledger.
type Component struct {
	Kind    string // One of Kinds.
	Name    string // The name in FFmpeg's configure script, such as "h264".
	Module  Module
	Builtin bool // True if FFmpeg on Linux needs no external library except zlib and bzip2.
	Status  Status

	GoPackage     string   // The package directory relative to the repository root. Empty until work starts.
	UpstreamFiles []string // The C files, relative to the FFmpeg source.
	UpstreamDeps  []string // The names after _deps, _deps_any and _select in FFmpeg's configure script.
}

// Key returns the text that identifies a component, such as "decoder/h264".
func (c Component) Key() string { return c.Kind + "/" + c.Name }

// Compare gives the row order of the ledger: first by kind, then by name.
func Compare(a, b Component) int {
	return cmp.Or(
		cmp.Compare(slices.Index(Kinds, a.Kind), slices.Index(Kinds, b.Kind)),
		cmp.Compare(a.Name, b.Name),
	)
}

// Read parses a ledger.
//
// Parameters:
//   - r: the CSV data.
func Read(r io.Reader) ([]Component, error) {
	rows, err := csv.NewReader(r).ReadAll()
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 || !slices.Equal(rows[0], header) {
		return nil, fmt.Errorf("the header must be %q", strings.Join(header, ","))
	}
	components := make([]Component, 0, len(rows)-1)
	for i, row := range rows[1:] {
		if row[3] != "yes" && row[3] != "no" {
			return nil, fmt.Errorf("line %d: builtin is %q, want yes or no", i+2, row[3])
		}
		components = append(components, Component{
			Kind: row[0], Name: row[1], Module: Module(row[2]), Builtin: row[3] == "yes", Status: Status(row[4]),
			GoPackage: row[5], UpstreamFiles: strings.Fields(row[6]), UpstreamDeps: strings.Fields(row[7]),
		})
	}
	return components, nil
}

// Write writes a ledger.
//
// Parameters:
//   - w: the destination.
//   - components: the rows, in the correct order.
func Write(w io.Writer, components []Component) error {
	out := csv.NewWriter(w)
	rows := [][]string{header}
	for _, c := range components {
		builtin := "no"
		if c.Builtin {
			builtin = "yes"
		}
		rows = append(rows, []string{
			c.Kind, c.Name, string(c.Module), builtin, string(c.Status),
			c.GoPackage, strings.Join(c.UpstreamFiles, " "), strings.Join(c.UpstreamDeps, " "),
		})
	}
	return out.WriteAll(rows)
}

// Check finds all errors in a ledger and returns them as one error.
//
// Parameters:
//   - components: the rows to check.
//   - root: the repository root, which Check uses to find the Go packages.
func Check(components []Component, root string) error {
	var errs []error
	for i, c := range components {
		report := func(format string, args ...any) {
			errs = append(errs, fmt.Errorf("%s: %s", c.Key(), fmt.Sprintf(format, args...)))
		}
		if i > 0 && Compare(components[i-1], c) >= 0 {
			report("the row is a duplicate or is not in order")
		}
		if !slices.Contains(Kinds, c.Kind) {
			report("unknown kind")
		}
		if !slices.Contains(Modules, c.Module) {
			report("unknown module %q", c.Module)
		}
		switch c.Status {
		case Todo:
		case InProgress, Done:
			if files, _ := filepath.Glob(filepath.Join(root, c.GoPackage, "*.go")); c.GoPackage == "" || len(files) == 0 {
				report("status %s needs a go_package that contains Go files", c.Status)
			}
		default:
			report("unknown status %q", c.Status)
		}
	}
	return errors.Join(errs...)
}

// ReadFile reads the ledger file at path.
func ReadFile(path string) ([]Component, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	components, err := Read(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return components, nil
}
