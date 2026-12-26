// Files of a stream for web players
// Copyright (c) Copyright (c) 2012, Luca Barbato
// Copyright (c) Copyright (c) 2017 Akamai Technologies, Inc.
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

// Ported to Go from libavformat/hlsenc.c in FFmpeg 9.1.

// Package publish writes the files of a stream for web players: the segments and the playlists. The files go to the disk or to
// a web server.
package publish

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/crypto"
	protocol "github.com/avsuite-go/ffmpeg/avformat/http"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// permissions are the rights of a new directory. The system removes the rights that the user does not want.
const permissions = 0o777

// temporary is the end of the name of a file that is not complete.
const temporary = ".tmp"

// Site is the place for the files.
type Site struct {
	access *avformat.Access
	warn   func(message string)

	web        bool              // The files go to a web server.
	options    map[string]string // The options for each connection.
	persistent bool
	shared     *protocol.Shared

	// IgnoreErrors tells that a problem with the network must not stop the program.
	IgnoreErrors bool
}

// Read reads the options.
//
// Parameters:
//   - o: the options of the muxer.
//   - agent: the name of the option for the name of the program in a request.
func (s *Site) Read(o *avutil.Options, agent string) {
	s.options = map[string]string{}
	s.Set("method", o.String("method", ""))
	s.Set("user_agent", o.String(agent, ""))
	s.persistent, s.IgnoreErrors = o.Bool("http_persistent", false), o.Bool("ignore_io_errors", false)
	if s.persistent {
		s.Set("multiple_requests", "1")
	}
	if timeout := o.Duration("timeout", -1); timeout >= 0 {
		s.Set("timeout", strconv.FormatInt(min(timeout, math.MaxInt32), 10))
	}
}

// Set adds an option for the connections. The options of the method Read have priority. Call it after Read.
//
// Parameters:
//   - name: the name of the option.
//   - value: the value. If it is empty, the function does nothing.
func (s *Site) Set(name, value string) {
	if value != "" && s.options[name] == "" {
		s.options[name] = value
	}
}

// Start prepares the place. Call it after Read.
//
// Parameters:
//   - out: the output. Its address selects the usual method.
func (s *Site) Start(out *avformat.Output) {
	s.warn, s.web = out.Warn, IsWeb(out.Address)
	s.access = out.Access.With(avformat.ForWriting, s.options)
	if s.access.Shared == nil && s.persistent {
		s.shared = protocol.NewShared(nil)
		s.access.Shared = s.shared
	}
}

// UseMethod selects the HTTP method if the user did not select one. The result is false if the function did nothing. Call it
// after Start.
//
// Parameters:
//   - method: the method.
func (s *Site) UseMethod(method string) bool {
	if !s.web || s.access.Options["method"] != "" {
		return false
	}
	s.access.Options["method"] = method
	return true
}

// Tolerate makes a warning from an error and returns nil, if the user wants to ignore the problems of the network.
//
// Parameters:
//   - err: the error, or nil.
func (s *Site) Tolerate(err error) error {
	if err == nil || !s.IgnoreErrors {
		return err
	}
	s.warn(err.Error())
	return nil
}

// Close closes the connections that stay open between the files.
func (s *Site) Close() error {
	if s.shared == nil {
		return nil
	}
	return s.shared.Close()
}

// IsFile tells if an address is a file of this computer.
//
// Parameters:
//   - address: the address.
func IsFile(address string) bool {
	p, err := avformat.ProtocolOf(address)
	return err == nil && p.Name == "file"
}

// IsWeb tells if an address is on a web server.
//
// Parameters:
//   - address: the address.
func IsWeb(address string) bool {
	p, err := avformat.ProtocolOf(address)
	return err == nil && (p.Name == "http" || p.Name == "https")
}

// path returns the path of a file of this computer.
//
// Parameters:
//   - address: the address.
func path(address string) string { return strings.TrimPrefix(address, "file:") }

// Split divides an address into its directory, with the last separator, and the name of the file.
//
// Parameters:
//   - address: the address.
func Split(address string) (directory, name string) {
	end := strings.LastIndexByte(address, '/') + 1
	if IsFile(address) {
		directory, _ := filepath.Split(address)
		end = max(end, len(directory))
	}
	return address[:end], address[end:]
}

// Create opens a file for output.
//
// Parameters:
//   - address: the address.
func (s *Site) Create(address string) (avformat.Resource, error) { return s.access.Open(address) }

// Load reads a full file, for example a playlist from the last run of the program.
//
// Parameters:
//   - address: the address.
func (s *Site) Load(address string) ([]byte, error) {
	const largest = 1 << 26 // A playlist or a key is much smaller.
	options := map[string]string{"method": http.MethodGet}
	file, err := s.access.With(avformat.ForReading, options).Open(address)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(file, largest))
	return data, errors.Join(err, file.Close())
}

// Write writes a full file.
//
// Parameters:
//   - address: the address.
//   - safe: write to a temporary file first, and then change its name. Thus a player never gets a part of a file. This has an
//     effect only for files of this computer.
//   - parts: the contents.
func (s *Site) Write(address string, safe bool, parts ...[]byte) error {
	if !IsFile(address) {
		err := s.write(address, parts)
		if err != nil {
			s.warn(fmt.Sprintf("the upload of %s failed, the program tries it again: %v", address, err))
			err = s.write(address, parts)
		}
		return err
	}
	if !safe {
		return s.write(address, parts)
	}
	if err := s.write(address+temporary, parts); err != nil {
		return err
	}
	return os.Rename(path(address+temporary), path(address))
}

// write opens a file, writes to it and closes it.
//
// Parameters:
//   - address: the address.
//   - parts: the contents.
func (s *Site) write(address string, parts [][]byte) error {
	file, err := s.Create(address)
	if err != nil {
		return err
	}
	for _, part := range parts {
		if _, err := file.Write(part); err != nil {
			return errors.Join(err, file.Close())
		}
	}
	return file.Close()
}

// Growing is a file that players can get before it is complete.
type Growing struct {
	avformat.Resource
	address string
}

// Grow starts a file for output. On this computer, the file has a temporary name until Finish.
//
// Parameters:
//   - address: the address.
func (s *Site) Grow(address string) (*Growing, error) {
	name := address
	if IsFile(address) {
		name += temporary
	}
	file, err := s.Create(name)
	if err != nil {
		return nil, err
	}
	return &Growing{file, address}, nil
}

// Finish completes the file and gives it the correct name.
func (g *Growing) Finish() error {
	if err := g.Close(); err != nil || !IsFile(g.address) {
		return err
	}
	return os.Rename(path(g.address+temporary), path(g.address))
}

// Peek reads some bytes from a file that the program writes at this time.
//
// Parameters:
//   - address: the address.
//   - position: the position of the first byte.
//   - data: gets the bytes.
func (s *Site) Peek(address string, position int64, data []byte) error {
	file, err := s.access.With(avformat.ForReading, map[string]string{"method": http.MethodGet}).Open(address)
	if err != nil {
		return err
	}
	if _, err = file.Seek(position, io.SeekStart); err == nil {
		_, err = io.ReadFull(file, data)
	}
	return errors.Join(err, file.Close())
}

// Delete removes a file. If the file does not exist, there is only a message.
//
// Parameters:
//   - address: the address.
func (s *Site) Delete(address string) error {
	if IsFile(address) {
		if err := os.Remove(path(address)); err != nil {
			s.warn(fmt.Sprintf("failed to delete old segment: %v", err))
		}
		return nil
	}
	if !IsWeb(address) {
		return nil // The other protocols cannot remove files.
	}
	file, err := s.access.With(avformat.ForWriting, map[string]string{"method": http.MethodDelete}).Open(address)
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		s.warn(fmt.Sprintf("failed to delete old segment %s: %v", address, err))
	}
	return nil
}

// MakeDirectory makes the directory of a file. It does nothing if the file is not on this computer.
//
// Parameters:
//   - address: the address of the file.
func (s *Site) MakeDirectory(address string) error {
	directory, _ := Split(address)
	if !IsFile(address) || path(directory) == "" {
		return nil
	}
	if err := os.MkdirAll(path(directory), permissions); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

// memory is a resource that keeps its data in memory.
type memory struct {
	avformat.NotSeekable
	bytes.Buffer
}

// Read implements [avformat.Resource].
func (m *memory) Read(p []byte) (int, error) { return m.Buffer.Read(p) }

// Close implements [avformat.Resource].
func (m *memory) Close() error { return nil }

// Encrypt encrypts a full segment with AES-128 in the mode CBC.
//
// Parameters:
//   - data: the segment.
//   - key, iv: the key and the value for the first block.
func Encrypt(data, key, iv []byte) ([]byte, error) {
	m := &memory{}
	w, err := crypto.NewWriter(m, key, iv)
	if err != nil {
		return nil, err
	}
	_, err = w.Write(data)
	err = errors.Join(err, w.Close()) // Close writes the last block.
	return m.Bytes(), err
}
