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

package ledger

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	componentLine = regexp.MustCompile(`(?m)^#define CONFIG_(\w+)_([A-Z0-9]+) ([01])$`)
	depsLine      = regexp.MustCompile(`(?m)^(\w+?)_(?:deps|deps_any|select)="([^"]*)"`)
	listBlock     = regexp.MustCompile(`(?m)^(EXTERNAL|HWACCEL)_(?:\w+_)?LIBRARY_(?:\w+_)?LIST="([^"]*)"`)
	includeLine   = regexp.MustCompile(`^include \$\(SRC_PATH\)/(lib\w+/\w+/Makefile)$`)
	objectsLine   = regexp.MustCompile(`^(?:SHLIB)?OBJS-\$\(CONFIG_(\w+)\)\s*\+?=(.*)$`)
)

// sourceExtensions lists the file types that can produce an object file.
var sourceExtensions = []string{".c", ".m", ".cpp", ".S", ".asm"}

// goLibraries lists external libraries for TLS and cryptography. The Go standard library does the same work,
// so a component that needs only these libraries stays in the core module.
var goLibraries = []string{"gcrypt", "gmp", "gnutls", "libtls", "mbedtls", "openssl", "schannel", "securetransport"}

// gpuLibraries lists hardware interfaces that configure's lists of hardware libraries do not contain.
var gpuLibraries = []string{"coreimage", "mediacodec", "mediafoundation", "metal", "ohcodec", "rkmpp", "vaapi_1"}

// Import makes a ledger from the FFmpeg source. All components get the status Todo.
//
// Parameters:
//   - source: the directory of the FFmpeg source.
//   - config: the config_components.h file from a build of that source.
func Import(source, config string) ([]Component, error) {
	configData, err := os.ReadFile(config)
	if err != nil {
		return nil, err
	}
	script, err := os.ReadFile(filepath.Join(source, "configure"))
	if err != nil {
		return nil, err
	}

	deps := map[string][]string{}
	for _, m := range depsLine.FindAllStringSubmatch(string(script), -1) {
		deps[m[1]] = append(deps[m[1]], strings.Fields(m[2])...)
	}
	libraries := map[string]Module{}
	for _, m := range listBlock.FindAllStringSubmatch(string(script), -1) {
		module := Wrapper
		if m[1] == "HWACCEL" {
			module = GPU
		}
		for _, name := range strings.Fields(m[2]) {
			if !slices.Contains(goLibraries, name) {
				libraries[name] = module
			}
		}
	}
	for _, name := range gpuLibraries {
		libraries[name] = GPU
	}
	files := map[string][]string{}
	for _, dir := range []string{"libavcodec", "libavdevice", "libavfilter", "libavformat"} {
		if err := readObjects(source, dir, "Makefile", files); err != nil {
			return nil, err
		}
	}

	var components []Component
	for _, m := range componentLine.FindAllStringSubmatch(string(configData), -1) {
		key := m[1] + "_" + m[2]
		c := Component{
			Kind: strings.ToLower(m[2]), Name: strings.ToLower(m[1]), Builtin: m[3] == "1", Status: Todo,
			UpstreamFiles: files[key], UpstreamDeps: deps[strings.ToLower(key)],
		}
		c.Module = moduleOf(c, deps, libraries)
		components = append(components, c)
	}
	if len(components) == 0 {
		return nil, fmt.Errorf("%s contains no components", config)
	}
	slices.SortFunc(components, Compare)
	return components, nil
}

// Merge copies the progress of an old ledger into a new one.
// It returns an error if a component with progress is not in the new ledger.
//
// Parameters:
//   - components: the new ledger, which Merge changes.
//   - old: the ledger that contains the progress.
func Merge(components, old []Component) error {
	index := map[string]*Component{}
	for i := range components {
		index[components[i].Key()] = &components[i]
	}
	for _, o := range old {
		c, found := index[o.Key()]
		switch {
		case found:
			c.Status, c.GoPackage = o.Status, o.GoPackage
		case o.Status != Todo:
			return fmt.Errorf("%s has status %s but is not in the new FFmpeg source", o.Key(), o.Status)
		}
	}
	return nil
}

// moduleOf selects the module for a component. The licence has priority over the other conditions.
//
// Parameters:
//   - c: the component, with its dependencies.
//   - deps: the dependencies of each name in FFmpeg's configure script.
//   - libraries: the module for each external library in that script.
func moduleOf(c Component, deps map[string][]string, libraries map[string]Module) Module {
	switch {
	case slices.Contains(c.UpstreamDeps, "libx264"):
		return X264
	// FFmpeg uses lgpl_gpl for LGPL files that it builds only with --enable-gpl.
	case slices.Contains(c.UpstreamDeps, "gpl"), slices.Contains(c.UpstreamDeps, "lgpl_gpl"):
		return GPL
	case c.Kind == "hwaccel":
		return GPU
	case c.Builtin:
		return Core
	}

	// Examine the direct dependencies, then their dependencies, until there are no more.
	module := Core
	queue := slices.Clone(c.UpstreamDeps)
	for i := 0; i < len(queue); i++ {
		name := queue[i]
		switch {
		case libraries[name] == GPU:
			return GPU
		case libraries[name] == Wrapper, isSystemLibrary(name):
			module = Wrapper
		}
		for _, dep := range deps[name] {
			if !slices.Contains(queue, dep) {
				queue = append(queue, dep)
			}
		}
	}
	return module
}

// isSystemLibrary reports whether a dependency is a library that configure finds by a test, not from its library lists.
//
// Parameters:
//   - name: the name of the dependency in FFmpeg's configure script.
func isSystemLibrary(name string) bool {
	return name == "libx262" || name == "android" || strings.HasPrefix(name, "xlib_")
}

// readObjects finds the source files of each component in one FFmpeg Makefile and the files that it includes.
//
// Parameters:
//   - source: the directory of the FFmpeg source.
//   - dir: the library directory. Object paths are relative to it.
//   - makefile: the path of the Makefile, relative to dir.
//   - files: the map that receives the files. The key is the name after CONFIG_.
func readObjects(source, dir, makefile string, files map[string][]string) error {
	f, err := os.Open(filepath.Join(source, dir, makefile))
	if err != nil {
		return err
	}
	defer f.Close()

	line := ""
	for scanner := bufio.NewScanner(f); ; {
		if !scanner.Scan() {
			return scanner.Err()
		}
		// A backslash at the end of a line continues the line.
		part, continues := strings.CutSuffix(strings.TrimRight(scanner.Text(), " \t"), `\`)
		line += part
		if continues {
			continue
		}
		if m := includeLine.FindStringSubmatch(line); m != nil {
			nested, err := filepath.Rel(dir, m[1])
			if err != nil {
				return err
			}
			if err := readObjects(source, dir, nested, files); err != nil {
				return err
			}
		}
		if m := objectsLine.FindStringSubmatch(line); m != nil {
			for _, object := range strings.Fields(m[2]) {
				if path := sourceOf(source, dir, object); path != "" && !slices.Contains(files[m[1]], path) {
					files[m[1]] = append(files[m[1]], path)
				}
			}
		}
		line = ""
	}
}

// sourceOf returns the path of the file that produces an object file. The result is empty if the build generates the file.
//
// Parameters:
//   - source: the directory of the FFmpeg source.
//   - dir: the library directory.
//   - object: the object file, relative to dir.
func sourceOf(source, dir, object string) string {
	stem := filepath.ToSlash(filepath.Join(dir, strings.TrimSuffix(object, ".o")))
	for _, extension := range sourceExtensions {
		if _, err := os.Stat(filepath.Join(source, stem+extension)); err == nil {
			return stem + extension
		}
	}
	return ""
}
