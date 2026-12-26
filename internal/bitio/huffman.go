// Copyright (c) 2006 Konstantin Shishkov
// Copyright (c) 2007 Loren Merritt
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

// Ported to Go from libavcodec/huffman.c in FFmpeg 9.1.

package bitio

import (
	"cmp"
	"slices"
)

// huffmanNode is a node of a tree that [HuffmanCodes] makes.
type huffmanNode struct {
	count uint32
	value int32 // The symbol, or the index of the first of the two branches.
	isSum bool  // The node has branches.
}

// HuffmanCodes makes the list for [NewVLC] from the number of times that each symbol occurs. The codecs must agree on the
// sequence of nodes with the same number.
//
// Parameters:
//   - counts: the numbers. The symbol is the index, and there must be two symbols or more.
//   - isSumFirst: a node that is the sum of two others is before the nodes with the same number, and not after them.
//   - isLastFirst: the last one of the symbols with the same number is before the others.
func HuffmanCodes(counts []uint32, isSumFirst, isLastFirst bool) []Code {
	nodes := make([]huffmanNode, len(counts), 2*len(counts))
	for i, count := range counts {
		nodes[i] = huffmanNode{count: count, value: int32(i)}
	}
	slices.SortFunc(nodes, func(a, b huffmanNode) int {
		order := cmp.Compare(a.value, b.value)
		if isLastFirst {
			order = -order
		}
		return cmp.Or(cmp.Compare(a.count, b.count), order)
	})
	// The two nodes with the smallest numbers become the branches of a new node, until there is only one node.
	for i := 0; i+1 < len(nodes); i += 2 {
		sum := huffmanNode{nodes[i].count + nodes[i+1].count, int32(i), true}
		at := len(nodes)
		for at > i+2 && (sum.count < nodes[at-1].count || sum.count == nodes[at-1].count && isSumFirst) {
			at--
		}
		nodes = slices.Insert(nodes, at, sum)
	}

	codes := make([]Code, 0, len(counts))
	var visit func(node huffmanNode, bits uint32, length int)
	visit = func(node huffmanNode, bits uint32, length int) {
		if !node.isSum {
			codes = append(codes, Code{bits, length, node.value})
			return
		}
		visit(nodes[node.value], bits<<1, length+1)
		visit(nodes[node.value+1], bits<<1|1, length+1)
	}
	visit(nodes[len(nodes)-1], 0, 0)
	return codes
}
