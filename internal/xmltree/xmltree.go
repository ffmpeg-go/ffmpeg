// XML documents in memory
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

// Package xmltree reads an XML document as a tree, and writes parts of the tree. Subtitle files with XML use it.
package xmltree

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/avsuite-go/ffmpeg/internal/charset"
)

// mostLevels is the largest number of elements that can be inside each other.
const mostLevels = 100

// Node is an element or a text.
type Node struct {
	Name       string // The name of the element without the prefix. It is empty for a text.
	Space      string // The namespace.
	Attributes []xml.Attr
	Children   []*Node
	Text       string
}

// Attribute returns the value of an attribute, or an empty text.
//
// Parameters:
//   - space: the namespace, or empty.
//   - name: the name.
func (n *Node) Attribute(space, name string) string {
	for i := range n.Attributes {
		if a := &n.Attributes[i]; a.Name.Local == name && a.Name.Space == space {
			return a.Value
		}
	}
	return ""
}

// Find returns the first element with a name in the children of the node, or nil.
//
// Parameters:
//   - name: the name. The function ignores the difference between capital letters and small letters.
func (n *Node) Find(name string) *Node {
	for _, child := range n.Children {
		if strings.EqualFold(child.Name, name) {
			return child
		}
	}
	return nil
}

// Document is an XML document.
type Document struct {
	Root     *Node
	prefixes map[string]string // The prefix for each namespace.
	used     map[string]bool   // The prefixes that have a namespace.
}

// Parse reads a document in UTF-8, in UTF-16 or in the character set that it specifies. If the document has an error, the
// result contains the part before it. The document is nil if there is no such part.
//
// Parameters:
//   - data: the document.
func Parse(data []byte) (*Document, error) {
	r := xml.NewDecoder(bytes.NewReader(toUTF8(data)))
	r.Strict, r.AutoClose, r.Entity = false, nil, xml.HTMLEntity
	r.CharsetReader = func(name string, in io.Reader) (io.Reader, error) {
		if strings.HasPrefix(strings.ToUpper(name), "UTF-16") {
			return in, nil // The function converted the text before.
		}
		text, err := io.ReadAll(in)
		if err != nil {
			return nil, err
		}
		decoded, err := charset.Decode(name, text)
		return strings.NewReader(decoded), err
	}

	d := &Document{prefixes: map[string]string{}, used: map[string]bool{"xml": true}}
	var open []*Node
	// result returns the document if it has an element.
	result := func(err error) (*Document, error) {
		if d.Root == nil {
			return nil, err
		}
		return d, err
	}
	for {
		token, err := r.Token()
		if err == io.EOF {
			if d.Root == nil {
				return nil, errors.New("the XML document is empty")
			}
			return d, nil
		}
		if err != nil {
			return result(err)
		}
		switch token := token.(type) {
		case xml.StartElement:
			if len(open) == mostLevels {
				return result(errors.New("the XML document has too many levels"))
			}
			n := &Node{Name: token.Name.Local, Space: token.Name.Space}
			for _, a := range token.Attr {
				switch {
				case a.Name.Space == "xmlns":
					d.register(a.Name.Local, a.Value)
				case a.Name.Space == "" && a.Name.Local == "xmlns":
					d.register("", a.Value)
				default:
					n.Attributes = append(n.Attributes, a)
				}
			}
			switch {
			case len(open) > 0:
				parent := open[len(open)-1]
				parent.Children = append(parent.Children, n)
			case d.Root != nil:
				return result(errors.New("the XML document has more than one root"))
			default:
				d.Root = n
			}
			open = append(open, n)
		case xml.EndElement:
			if len(open) > 0 {
				open = open[:len(open)-1]
			}
		case xml.CharData:
			if len(open) > 0 {
				parent := open[len(open)-1]
				parent.Children = append(parent.Children, &Node{Text: string(token)})
			}
		}
	}
}

// toUTF8 removes the mark at the start of a text, and converts UTF-16 to UTF-8.
//
// Parameters:
//   - data: the text.
func toUTF8(data []byte) []byte {
	if len(data) < 2 {
		return data
	}
	var first int // The position of the high byte in each unit.
	switch {
	case data[0] == 0xFE && data[1] == 0xFF, data[0] == 0 && data[1] == '<':
		first = 0
	case data[0] == 0xFF && data[1] == 0xFE, data[0] == '<' && data[1] == 0:
		first = 1
	default:
		return bytes.TrimPrefix(data, []byte("\uFEFF"))
	}
	units := make([]uint16, len(data)/2)
	for i := range units {
		units[i] = uint16(data[2*i+first])<<8 | uint16(data[2*i+1-first])
	}
	return []byte(strings.TrimPrefix(string(utf16.Decode(units)), "\uFEFF"))
}

// IsUTF16 tells if a text starts as an XML document in UTF-16.
//
// Parameters:
//   - start: the first bytes of the text.
func IsUTF16(start []byte) bool {
	if len(start) < 4 {
		return false
	}
	switch string(start[:4]) {
	case "\xFE\xFF\x00<", "\xFF\xFE<\x00":
		return true
	}
	return start[0] == 0 && start[1] == '<' && start[2] == 0 || start[0] == '<' && start[1] == 0 && start[3] == 0
}

// Start returns the first bytes of a text in UTF-8. Refer to [Parse].
//
// Parameters:
//   - start: the first bytes of the text.
func Start(start []byte) string { return string(toUTF8(start)) }

// register selects the prefix of a namespace.
//
// Parameters:
//   - prefix: the prefix in the document. It is empty for the namespace of elements without a prefix.
//   - space: the namespace.
func (d *Document) register(prefix, space string) {
	if current, known := d.prefixes[space]; known && (current != "" || prefix == "") {
		return // An attribute needs a prefix, thus a namespace gets one if there is one.
	}
	if d.used[prefix] {
		if prefix == "" {
			prefix = "ns"
		}
		for i, wanted := 1, prefix; d.used[prefix]; i++ {
			prefix = fmt.Sprint(wanted, i)
		}
	}
	d.prefixes[space], d.used[prefix] = prefix, true
}

// xmlSpace is the namespace of the attributes with the prefix "xml". A document does not declare it.
const xmlSpace = "http://www.w3.org/XML/1998/namespace"

// textEscapes and attributeEscapes replace the characters that have a special meaning.
var (
	textEscapes      = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\r", "&#xD;")
	attributeEscapes = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "\r", "&#xD;", "\n", "&#xA;", "\t", "&#x9;")
)

// Write returns an element as a complete document, without the line that specifies the version of XML.
//
// Parameters:
//   - n: the element.
func (d *Document) Write(n *Node) []byte {
	w := writer{Document: d}
	name := w.name(n.Space, n.Name)
	w.attributes(n)
	w.children(n)
	inside := w.b.Bytes()

	declarations := ""
	for _, space := range w.spaces {
		if prefix := d.prefixes[space]; prefix == "" {
			declarations += fmt.Sprintf(` xmlns="%s"`, attributeEscapes.Replace(space))
		} else {
			declarations += fmt.Sprintf(` xmlns:%s="%s"`, prefix, attributeEscapes.Replace(space))
		}
	}
	return fmt.Appendf(nil, "<%s%s%s</%s>", name, declarations, inside, name)
}

// WriteChildren returns the contents of an element. The namespaces are not in the result.
//
// Parameters:
//   - n: the element.
func (d *Document) WriteChildren(n *Node) []byte {
	w := writer{Document: d}
	for _, child := range n.Children {
		w.node(child)
	}
	return w.b.Bytes()
}

// writer writes nodes as text.
type writer struct {
	*Document
	b      bytes.Buffer
	spaces []string // The namespaces that the text uses.
}

// name returns a name with its prefix.
//
// Parameters:
//   - space: the namespace.
//   - name: the name without the prefix.
func (w *writer) name(space, name string) string {
	switch space {
	case "":
		return name
	case xmlSpace:
		return "xml:" + name
	}
	if _, known := w.prefixes[space]; !known {
		w.register("ns", space)
	}
	if !slices.Contains(w.spaces, space) {
		w.spaces = append(w.spaces, space)
	}
	if prefix := w.prefixes[space]; prefix != "" {
		return prefix + ":" + name
	}
	return name
}

// node writes a node.
//
// Parameters:
//   - n: the node.
func (w *writer) node(n *Node) {
	if n.Name == "" {
		textEscapes.WriteString(&w.b, n.Text)
		return
	}
	name := w.name(n.Space, n.Name)
	w.b.WriteString("<" + name)
	w.attributes(n)
	if len(n.Children) == 0 {
		w.b.Truncate(w.b.Len() - 1)
		w.b.WriteString("/>")
		return
	}
	w.children(n)
	w.b.WriteString("</" + name + ">")
}

// attributes writes the attributes of an element and the end of its first tag.
//
// Parameters:
//   - n: the element.
func (w *writer) attributes(n *Node) {
	for _, a := range n.Attributes {
		w.b.WriteString(" " + w.name(a.Name.Space, a.Name.Local) + `="`)
		attributeEscapes.WriteString(&w.b, a.Value)
		w.b.WriteByte('"')
	}
	w.b.WriteByte('>')
}

// children writes the children of an element.
//
// Parameters:
//   - n: the element.
func (w *writer) children(n *Node) {
	for _, child := range n.Children {
		w.node(child)
	}
}
