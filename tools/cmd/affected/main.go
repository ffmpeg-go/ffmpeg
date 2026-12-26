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

// Command affected finds the Go packages that a change can break, so that CI tests only those packages.
//
// Usage, from the repository root:
//
//	affected BASE
//
// BASE is the Git revision to compare with. The output has the format of a GitHub Actions output file:
//
//	packages=<import paths, with a space between them>
//	reference=<true if a test compares the port with the C version of FFmpeg>
//	sox_reference=<true if a test compares the port with the C version of SoX>
//	x264_reference=<true if a test compares the port with the C version of x264>
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// references has the packages that tests import to run a C program, and the names of their outputs.
var references = []struct{ output, path string }{
	{"reference", "github.com/avsuite-go/ffmpeg/internal/reftest"},
	{"sox_reference", "github.com/avsuite-go/ffmpeg/sox/internal/soxtest"},
	{"x264_reference", "github.com/avsuite-go/ffmpeg/x264/internal/x264test"},
}

// goPackage is the part of the "go list" output that this program uses.
type goPackage struct {
	Dir          string
	ImportPath   string
	Imports      []string
	TestImports  []string
	XTestImports []string
	Module       struct{ Dir string }
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "affected:", err)
		os.Exit(1)
	}
}

// run writes the packages that the change affects.
//
// Parameters:
//   - args: the command line without the program name.
//   - w: the destination.
func run(args []string, w io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: affected BASE")
	}
	root, err := output("git", "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	// --no-renames makes Git show both the old and the new path of a file.
	diff, err := output("git", "diff", "--name-only", "--no-renames", args[0]+"...HEAD")
	if err != nil {
		return err
	}
	packages, err := listPackages()
	if err != nil {
		return err
	}

	tests := affected(packages, strings.TrimSpace(root), strings.Fields(diff))
	var paths []string
	for _, p := range tests {
		paths = append(paths, p.ImportPath)
	}
	if _, err := fmt.Fprintf(w, "packages=%s\n", strings.Join(paths, " ")); err != nil {
		return err
	}
	for _, r := range references {
		necessary := slices.ContainsFunc(tests, func(p goPackage) bool {
			return slices.Contains(slices.Concat(p.TestImports, p.XTestImports), r.path)
		})
		if _, err := fmt.Fprintf(w, "%s=%t\n", r.output, necessary); err != nil {
			return err
		}
	}
	return nil
}

// affected returns the packages whose tests can give a different result after a change.
//
// Parameters:
//   - packages: all packages in the workspace.
//   - root: the absolute path of the repository.
//   - files: the changed files, relative to root.
func affected(packages []goPackage, root string, files []string) []goPackage {
	changed := map[string]bool{} // Packages whose importers can also change.
	retest := map[string]bool{}  // Packages with a change only in their tests.
	byDir := map[string]goPackage{}
	for _, p := range packages {
		byDir[p.Dir] = p
	}

	for _, file := range files {
		path := filepath.Join(root, file)
		switch name := filepath.Base(file); {
		case strings.HasSuffix(name, ".md"):
			// Documents do not change the result of a test.
		case name == "go.work" || name == "go.work.sum":
			return packages
		case name == "go.mod" || name == "go.sum":
			for _, p := range packages {
				if p.Module.Dir == filepath.Dir(path) {
					changed[p.ImportPath] = true
				}
			}
		default:
			p, found := owner(byDir, root, path)
			if !found {
				continue
			}
			if strings.HasSuffix(name, "_test.go") || strings.Contains(file, "testdata/") {
				retest[p.ImportPath] = true
			} else {
				changed[p.ImportPath] = true
			}
		}
	}

	isChanged := func(path string) bool { return changed[path] }
	// Add the packages that import a changed package, until there are no more.
	for grew := true; grew; {
		grew = false
		for _, p := range packages {
			if !changed[p.ImportPath] && slices.ContainsFunc(p.Imports, isChanged) {
				changed[p.ImportPath] = true
				grew = true
			}
		}
	}

	var result []goPackage
	for _, p := range packages {
		if changed[p.ImportPath] || retest[p.ImportPath] ||
			slices.ContainsFunc(slices.Concat(p.TestImports, p.XTestImports), isChanged) {
			result = append(result, p)
		}
	}
	return result
}

// owner finds the package that contains a file. The file can be in a subdirectory, such as testdata.
//
// Parameters:
//   - byDir: the packages by absolute directory.
//   - root: the absolute path of the repository.
//   - path: the absolute path of the file.
func owner(byDir map[string]goPackage, root, path string) (goPackage, bool) {
	for dir := filepath.Dir(path); len(dir) >= len(root); dir = filepath.Dir(dir) {
		if p, found := byDir[dir]; found {
			return p, true
		}
	}
	return goPackage{}, false
}

// listPackages returns all packages in all modules of the workspace.
func listPackages() ([]goPackage, error) {
	dirs, err := output("go", "list", "-m", "-f", "{{.Dir}}/...")
	if err != nil {
		return nil, err
	}
	out, err := output("go", append([]string{"list", "-json=Dir,ImportPath,Imports,TestImports,XTestImports,Module"}, strings.Fields(dirs)...)...)
	if err != nil {
		return nil, err
	}
	var packages []goPackage
	for decoder := json.NewDecoder(strings.NewReader(out)); ; {
		var p goPackage
		if err := decoder.Decode(&p); errors.Is(err, io.EOF) {
			return packages, nil
		} else if err != nil {
			return nil, err
		}
		packages = append(packages, p)
	}
}

// output runs a program and returns its standard output.
//
// Parameters:
//   - name: the program.
//   - args: the arguments.
func output(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s: %w", cmd, err)
	}
	return string(out), nil
}
