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

// Command parity maintains the parity ledger, which records the progress of each FFmpeg component.
//
// Usage, from the repository root:
//
//	parity check                    check the ledger and its report
//	parity summary                  write the report again
//	parity import SOURCE CONFIG     read the components from FFmpeg and keep the recorded progress
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/ffmpeg-go/ffmpeg/tools/internal/ledger"
)

const (
	ledgerPath  = "parity/components.csv"
	summaryPath = "parity/README.md"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "parity:", err)
		os.Exit(1)
	}
}

// run does one command.
//
// Parameters:
//   - args: the command line without the program name.
func run(args []string) error {
	switch {
	case len(args) == 1 && args[0] == "check":
		return check()
	case len(args) == 1 && args[0] == "summary":
		components, err := ledger.ReadFile(ledgerPath)
		if err != nil {
			return err
		}
		return writeSummary(components)
	case len(args) == 3 && args[0] == "import":
		return importComponents(args[1], args[2])
	}
	return errors.New("usage: parity check | summary | import SOURCE CONFIG")
}

// check makes sure that the ledger is correct and that the report agrees with it.
func check() error {
	components, err := ledger.ReadFile(ledgerPath)
	if err != nil {
		return err
	}
	if err := ledger.Check(components, "."); err != nil {
		return err
	}
	summary, err := os.ReadFile(summaryPath)
	if err != nil {
		return err
	}
	if string(summary) != ledger.Summary(components) {
		return fmt.Errorf("%s is out of date. Run \"make parity\"", summaryPath)
	}
	return nil
}

// importComponents writes a new ledger from the FFmpeg source and keeps the progress of the old one.
//
// Parameters:
//   - source: the directory of the FFmpeg source.
//   - config: the config_components.h file of the reference build.
func importComponents(source, config string) error {
	components, err := ledger.Import(source, config)
	if err != nil {
		return err
	}
	old, err := ledger.ReadFile(ledgerPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := ledger.Merge(components, old); err != nil {
		return err
	}
	var out bytes.Buffer
	if err := ledger.Write(&out, components); err != nil {
		return err
	}
	if err := os.WriteFile(ledgerPath, out.Bytes(), 0o644); err != nil {
		return err
	}
	return writeSummary(components)
}

// writeSummary writes the report.
//
// Parameters:
//   - components: the rows of the ledger.
func writeSummary(components []ledger.Component) error {
	return os.WriteFile(summaryPath, []byte(ledger.Summary(components)), 0o644)
}
