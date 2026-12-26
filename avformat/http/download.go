// Files on a web server
// Copyright (c) 2000, 2001 Fabrice Bellard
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

// Ported to Go from libavformat/http.c in FFmpeg 9.1.

package http

import (
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// usualShortSeek is the usual distance for which it is faster to read the data than to send a new request.
const usualShortSeek = 128 << 10

// download reads a file from a web server.
type download struct {
	*session
	current  *exchange // It is nil after a seek operation to the end of the file.
	position int64
	size     int64 // It is -1 if it is not known.
	canSeek  bool
	initial  bool // Use the option initial_request_size.
	ended    bool // The server told that the position is the end of the file.

	contentType string
	metadata    avutil.Dict // The metadata that the program did not get yet.
	interval    int64       // The number of bytes between two blocks of metadata, or zero.
	untilBlock  int64       // The number of bytes before the next block of metadata.
}

// newDownload sends the first request.
//
// Parameters:
//   - s: the session.
func newDownload(s *session) (*download, error) {
	d := &download{session: s, position: s.offset, size: -1, canSeek: s.seekable == 1}
	d.initial = s.seekable != 0 && s.initialRequestSize > 0
	if err := d.request(nil); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return d, nil
}

// request asks for the data at the current position. After an error, the current exchange does not change.
//
// Parameters:
//   - reuse: a complete exchange whose connection the request can use, or nil.
func (d *download) request(reuse *exchange) error {
	r := request{position: d.position, reuse: reuse}
	if d.seekable != 0 {
		if r.size = d.requestSize; d.initial {
			r.size = d.initialRequestSize
		}
	}
	x, err := d.do(r)
	if err != nil {
		return err
	}
	if d.current = x; x.total >= 0 {
		d.size = x.total
	}
	if d.seekable < 0 && (x.Header.Get("Content-Range") != "" || strings.HasPrefix(x.Header.Get("Accept-Ranges"), "bytes")) {
		d.canSeek = true
	}
	if x.compressed {
		d.canSeek, d.size = false, -1 // The positions are for the compressed data.
	}
	d.initial = d.initial && d.canSeek
	contentType, _, _ := strings.Cut(x.Header.Get("Content-Type"), ";")
	d.contentType = strings.TrimSpace(contentType)
	for _, line := range x.icyHeaders {
		d.metadata.Set(line[0], line[1])
	}
	d.interval, _ = strconv.ParseInt(x.Header.Get("Icy-Metaint"), 10, 64)
	d.interval = max(d.interval, 0)
	d.untilBlock = d.interval
	return nil
}

// limit returns the end of the data that the user wants.
func (d *download) limit() int64 {
	limit := int64(math.MaxInt64)
	if d.size >= 0 {
		limit = d.size
	}
	if d.end > 0 {
		limit = min(limit, d.end)
	}
	return limit
}

// Read implements [avformat.Resource]. It removes the metadata of an internet radio station from the data.
func (d *download) Read(p []byte) (int, error) {
	if d.interval == 0 {
		return d.readData(p)
	}
	if d.untilBlock == 0 {
		if err := d.readBlock(); err != nil {
			return 0, err
		}
	}
	n, err := d.readData(p[:min(int64(len(p)), d.untilBlock)])
	d.untilBlock = max(d.untilBlock-int64(n), 0)
	return n, err
}

// readBlock reads a block of metadata, such as "StreamTitle='The song';".
func (d *download) readBlock() error {
	var size [1]byte
	if _, err := io.ReadFull(dataReader{d}, size[:]); err != nil {
		return err
	}
	block := make([]byte, int(size[0])*16)
	if _, err := io.ReadFull(dataReader{d}, block); err != nil {
		return err
	}
	text, _, _ := strings.Cut(string(block), "\x00")
	for {
		name, rest, found := strings.Cut(text, "='")
		value, next, complete := strings.Cut(rest, "';")
		if !found || !complete {
			break
		}
		d.metadata.Set(name, value)
		text = next
	}
	d.untilBlock = d.interval
	return nil
}

// dataReader reads the data together with the metadata.
type dataReader struct{ *download }

// Read implements [io.Reader].
func (r dataReader) Read(p []byte) (int, error) { return r.readData(p) }

// readData reads the data. It asks for the next part of the file, and connects again if the user wants this.
//
// Parameters:
//   - p: the memory for the data.
func (d *download) readData(p []byte) (int, error) {
	b := backoff{retry: &d.retry}
	for {
		n, err := d.readExchange(p)
		if n > 0 {
			d.position += int64(n)
			return n, nil
		}
		if err == nil {
			continue
		}
		if d.access.Context.Err() != nil {
			return 0, d.access.Context.Err()
		}
		if x := d.current; err == io.EOF && x != nil && x.end > 0 && d.position == x.end && d.position < d.limit() {
			// The answer is only a part of the file. After the first part, use parts with the usual size.
			d.initial = false
			if err = d.request(x); err == nil {
				continue
			}
			if d.current = nil; err == io.EOF {
				d.ended = true
				return 0, io.EOF
			}
		}
		if err = d.classify(err); !d.reconnects(err) {
			return 0, err
		}
		if !b.wait(d.session, 0, fmt.Sprintf("connect again at the position %d: %v", d.position, err)) {
			return 0, err
		}
		d.reconnect()
	}
}

// errUnknownEnd is the end of a file whose size is not known. The program cannot tell if the file is complete.
var errUnknownEnd = errors.New("the server closed the connection")

// readExchange reads from the current exchange.
//
// Parameters:
//   - p: the memory for the data.
func (d *download) readExchange(p []byte) (int, error) {
	limit := d.limit()
	if d.ended || d.position >= limit {
		return 0, io.EOF
	}
	if d.current == nil {
		return 0, io.ErrUnexpectedEOF
	}
	if !d.current.compressed {
		p = p[:min(int64(len(p)), limit-d.position)]
	}
	n, err := d.current.body.Read(p)
	d.current.complete = err == io.EOF
	return n, err
}

// classify tells if the end of the data is too early.
//
// Parameters:
//   - err: the error of the connection.
func (d *download) classify(err error) error {
	x := d.current
	switch {
	case err != io.EOF || x == nil || x.compressed:
		return err
	case d.size >= 0 && d.position < d.limit():
		return io.ErrUnexpectedEOF
	case d.size < 0 && x.ContentLength < 0 && len(x.TransferEncoding) == 0 && d.onEarlyEnd && (d.canSeek || d.streamed):
		return errUnknownEnd
	}
	return err
}

// reconnects tells if the program connects again.
//
// Parameters:
//   - err: the result of classify.
func (d *download) reconnects(err error) bool {
	if !d.canSeek && !d.streamed || d.current != nil && d.current.compressed {
		return false
	}
	return d.atEnd && err == io.EOF || d.onEarlyEnd && err != io.EOF
}

// reconnect sends a new request after an error. If this fails, the next read operation finds the error.
func (d *download) reconnect() {
	d.current.close()
	d.current = nil
	if !d.canSeek {
		d.position = 0 // It is a live stream. The server continues at the present time.
	}
	d.location = d.address
	if err := d.request(nil); err == io.EOF {
		d.ended = true
	}
}

// Seek implements [avformat.Resource].
func (d *download) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += d.position
	case io.SeekEnd:
		if d.size < 0 {
			return 0, errors.ErrUnsupported
		}
		offset += d.size
	}
	if offset < 0 {
		return 0, errors.New("negative position")
	}
	if offset == d.position && d.current != nil {
		return offset, nil
	}
	if offset > 0 && !d.canSeek {
		return 0, errors.ErrUnsupported
	}
	before, ended := d.position, d.ended
	d.position, d.ended = offset, false
	old := d.current
	if offset >= d.limit() {
		old.close()
		d.current = nil
		return offset, nil
	}
	d.location = d.address
	reuse := d.finish(old, before)
	err := d.request(reuse)
	switch {
	case err == io.EOF:
		d.ended = true
		if reuse == nil {
			old.close()
		}
		d.current = nil
		return offset, nil
	case err != nil:
		if reuse != nil {
			d.current = nil // The attempt used the old connection.
		}
		d.position, d.ended = before, ended
		return 0, err
	case reuse == nil:
		old.close()
	}
	return offset, nil
}

// finish reads the rest of an answer if it is short. Then the next request can use the same connection.
//
// Parameters:
//   - x: the exchange. It can be nil.
//   - position: the position of the program in the file.
//
// The result is nil if the connection is not usable.
func (d *download) finish(x *exchange, position int64) *exchange {
	if x == nil || !x.keepAlive || !x.complete && (x.compressed || x.end == 0 || x.end-position > d.ShortSeek()) {
		return nil
	}
	if _, err := io.Copy(io.Discard, x.Response.Body); err != nil {
		return nil
	}
	return x
}

// Seekable implements [avformat.Resource].
func (d *download) Seekable() bool { return d.canSeek }

// Size implements [avformat.Resource].
func (d *download) Size() int64 { return d.size }

// ShortSeek implements [avformat.ShortSeeker].
func (d *download) ShortSeek() int64 {
	if d.shortSeek > 0 {
		return int64(d.shortSeek)
	}
	return usualShortSeek
}

// ContentType implements [avformat.TypedResource].
func (d *download) ContentType() string { return d.contentType }

// Location implements [avformat.LocatedResource].
func (d *download) Location() string { return d.location }

// TakeMetadata implements [avformat.TaggedResource].
func (d *download) TakeMetadata() avutil.Dict {
	taken := d.metadata
	d.metadata = avutil.Dict{}
	return taken
}

// Write implements [avformat.Resource].
func (d *download) Write([]byte) (int, error) { return 0, errors.ErrUnsupported }

// Close implements [avformat.Resource].
func (d *download) Close() error {
	if x := d.finish(d.current, d.position); d.shared != nil && x != nil {
		d.shared.give(x)
	} else {
		d.current.closeAfterServer()
	}
	d.current = nil
	return nil
}
