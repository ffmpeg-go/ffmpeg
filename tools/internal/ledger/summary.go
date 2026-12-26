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
	"fmt"
	"strings"
)

// Summary makes the Markdown progress report of a ledger.
//
// Parameters:
//   - components: the rows of the ledger.
func Summary(components []Component) string {
	var b strings.Builder
	b.WriteString("# Parity with FFmpeg 9.1\n\n" +
		"This report is generated from [components.csv](https://github.com/avsuite-go/ffmpeg/blob/main/parity/components.csv). Do not edit it.\n" +
		"CI writes it again when the ledger changes on `main`.\n\n")

	writeTable(&b, "Component", Kinds, components, func(c Component) string { return c.Kind })
	b.WriteString("\n")
	writeTable(&b, "Module", Modules, components, func(c Component) Module { return c.Module })
	return b.String()
}

// writeTable adds a table that counts the components in each group.
//
// Parameters:
//   - b: the destination.
//   - title: the heading of the first column.
//   - groups: the rows of the table.
//   - components: the rows of the ledger.
//   - group: a function that gives the group of a component.
func writeTable[G ~string](b *strings.Builder, title string, groups []G, components []Component, group func(Component) G) {
	type count struct{ total, builtin, inProgress, done int }
	counts := map[G]*count{}
	all := &count{}
	for _, g := range groups {
		counts[g] = &count{}
	}
	for _, c := range components {
		for _, n := range []*count{counts[group(c)], all} {
			n.total++
			if c.Builtin {
				n.builtin++
			}
			switch c.Status {
			case InProgress:
				n.inProgress++
			case Done:
				n.done++
			}
		}
	}

	row := func(name string, n *count) {
		fmt.Fprintf(b, "| %s | %d | %d | %d | %d |\n", name, n.done, n.inProgress, n.total, n.builtin)
	}
	fmt.Fprintf(b, "| %s | Done | In progress | Total | Built in |\n| --- | ---: | ---: | ---: | ---: |\n", title)
	for _, g := range groups {
		row(string(g), counts[g])
	}
	row("**All**", all)
}
