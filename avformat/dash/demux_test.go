// Tests for the demuxer
// Copyright (c) 2026 The ffmpeg-go authors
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

package dash

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/fetch"
)

// header is the start of the manifests in the tests.
const header = `<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" profiles="urn:mpeg:dash:profile:full:2011" `

// parseText reads a manifest. The present time is 100 seconds after the first second of 1970.
//
// Parameters:
//   - tb: the test.
//   - text: the manifest.
func parseText(tb testing.TB, text string) *presentation {
	tb.Helper()
	p, err := parse([]byte(text), "http://host/dir/a.mpd", time.Unix(100, 0), tb.Logf)
	if err != nil {
		tb.Fatal(err)
	}
	return p
}

// TestAddresses examines the addresses of the header and of the first two segments.
func TestAddresses(t *testing.T) {
	const http = "http://host/dir/"
	for _, test := range []struct{ name, set, inside, want string }{
		{"template", `<BaseURL>v/</BaseURL><SegmentTemplate initialization="$RepresentationID$.mp4" media="$Number%03d$-$Bandwidth$.m4s"
			duration="2" startNumber="0"/>`, ``, http + "v/one.mp4 " + http + "v/000-700.m4s " + http + "v/001-700.m4s"},
		{"priority", `<SegmentTemplate initialization="i" media="set" duration="2" timescale="7"/>`,
			`<BaseURL>r/</BaseURL><SegmentTemplate media="$Time$"/>`, http + "r/i " + http + "r/0 " + http + "r/2"},
		{"times", `<SegmentTemplate media="/$Time$.ts"><SegmentTimeline><S t="5" d="3" r="1"/><S d="1"/></SegmentTimeline></SegmentTemplate>`, ``,
			"- http://host/5.ts http://host/8.ts"},
		{"list", ``, `<SegmentList duration="1"><Initialization range="0-9"/><SegmentURL mediaRange="10-19"/><SegmentURL media="b" mediaRange="0-4"/>
			</SegmentList>`, http + "a.mpd[0+10] " + http + "a.mpd[10+10] " + http + "b[0+5]"},
		{"list of the set", `<SegmentList duration="1"><SegmentURL media="a"/><SegmentURL media="b"/></SegmentList>`, ``,
			"- " + http + "a " + http + "b"},
		{"file", ``, `<BaseURL>https://other/$RepresentationID$.mp4</BaseURL>`, "- https://other/one.mp4 -"},
	} {
		p := parseText(t, header+`mediaPresentationDuration="PT10S"><Period><AdaptationSet contentType="video" lang="en">`+test.set+
			`<Representation id="one" bandwidth="700">`+test.inside+`</Representation></AdaptationSet></Period></MPD>`)
		if len(p.tracks) != 1 {
			t.Errorf("%s: there are %d tracks", test.name, len(p.tracks))
			continue
		}
		track := p.tracks[0]
		describe := func(s fetch.Span, known bool) string {
			switch {
			case !known:
				return "-"
			case s.Size < 0:
				return s.Address
			}
			return fmt.Sprintf("%s[%d+%d]", s.Address, s.Offset, s.Size)
		}
		got := "-"
		if track.header != nil {
			got = describe(*track.header, true)
		}
		for i := range int64(2) {
			got += " " + describe(track.place(track.first+i))
		}
		if got != test.want {
			t.Errorf("%s: got  %s\nwant %s", test.name, got, test.want)
		}
	}
}

// TestNumbers examines which segments of a stream are available.
func TestNumbers(t *testing.T) {
	const timeline = `<SegmentTimeline>%s</SegmentTimeline>`
	live := `type="dynamic" availabilityStartTime="1970-01-01T00:00:10Z" `
	for _, test := range []struct {
		name, root, period, template, timeline string
		lowest, start, highest                 int64
	}{
		{"recorded", `mediaPresentationDuration="PT10.5S"`, ``, `duration="4" timescale="2"`, ``, 1, 1, 6},
		{"later period", `mediaPresentationDuration="PT10S"`, `start="PT4S"`, `duration="2"`, ``, 1, 1, 3},
		{"period", `mediaPresentationDuration="PT10S"`, `duration="PT8S"`, `duration="2"`, ``, 1, 1, 4},
		{"live", live, ``, `duration="2"`, ``, 1, 45, 45},
		{"live window", live + `timeShiftBufferDepth="PT20S" suggestedPresentationDelay="PT10S"`, `start="PT10S"`, `duration="2" startNumber="5"`, ``, 35, 39, 44},
		{"live that ended", live + `mediaPresentationDuration="PT20S"`, ``, `duration="2"`, ``, 1, 10, 10},
		{"timeline", ``, ``, `startNumber="3"`, `<S t="0" d="2" r="3"/><S d="1"/>`, 3, 3, 7},
		{"live timeline", live, ``, `timescale="10"`, `<S t="1000" d="20" r="99"/>`, 1, 71, 100},
		{"open run", ``, `duration="PT9S"`, ``, `<S t="0" d="2" r="-1"/>`, 1, 1, 5},
		{"open run with a next run", ``, `duration="PT9S"`, ``, `<S t="0" d="2" r="-1"/><S t="6" d="3"/>`, 1, 1, 4},
		{"open live run", live, ``, `presentationTimeOffset="100"`, `<S t="110" d="7" r="-1"/>`, 1, 3, 11},
	} {
		line := ""
		if test.timeline != "" {
			line = fmt.Sprintf(timeline, test.timeline)
		}
		p := parseText(t, header+test.root+`><Period `+test.period+`><AdaptationSet mimeType="audio/mp4"><SegmentTemplate media="$Number$" `+
			test.template+`>`+line+`</SegmentTemplate><Representation id="1"/></AdaptationSet></Period></MPD>`)
		now, track := time.Unix(100, 0), p.tracks[0]
		if low, start, high := p.lowest(track, now), p.start(track, now), p.highest(track, now); low != test.lowest || start != test.start ||
			high != test.highest {
			t.Errorf("%s: got %d %d %d, want %d %d %d", test.name, low, start, high, test.lowest, test.start, test.highest)
		}
		for number := track.first; number < track.first+5 && number <= test.highest; number++ {
			if got := track.find(track.startOf(number)); got != number {
				t.Errorf("%s: segment %d has the start of segment %d", test.name, got, number)
			}
		}
	}
}

// TestFollow examines the number of the next segment after a change of the manifest.
func TestFollow(t *testing.T) {
	list := func(first int64, names ...string) *track {
		result := &track{first: first, scale: 1}
		for _, name := range names {
			result.files = append(result.files, fetch.Span{Address: name, Size: -1})
		}
		return result
	}
	line := func(first, start, count int64) *track {
		return &track{first: first, scale: 1, runs: []run{{start, 10, count}}}
	}
	for i, test := range []struct {
		old, new     *track
		number, want int64
	}{
		{list(1, "a", "b", "c"), list(1, "b", "c", "d"), 4, 3},
		{list(1, "a", "b", "c"), list(3, "c", "d"), 4, 4},
		{list(1, "a"), list(9, "x"), 2, 9},
		{line(1, 0, 5), line(4, 30, 5), 6, 6},
		{line(1, 0, 5), line(1, 30, 5), 6, 3},
		{line(1, 0, 5), line(1, 0, 5), 6, 6},
		{line(1, 0, 5), line(7, 100, 5), 6, 7},
	} {
		if got := test.new.follow(test.old, test.number); got != test.want {
			t.Errorf("%d: got %d, want %d", i, got, test.want)
		}
	}
}

// TestDurations reads durations.
func TestDurations(t *testing.T) {
	for text, want := range map[string]int64{
		"PT1.5S": 1_500_000, "P1DT1H1M1S": 90061_000_000, "P1Y2M": 425 * day, "PT0S": 0, "P": 0, "PT5": -1, "5S": -1, "PT1D": -1, "PT1..2S": -1,
		"PT999999999999999999999S": -1,
	} {
		if got, err := parseDuration(text); (err != nil) != (want < 0) || err == nil && got != want {
			t.Errorf("%s: got %d, %v, want %d", text, got, err, want)
		}
	}
}

// openManifest opens a stream.
//
// Parameters:
//   - address: the address of the manifest.
//   - options: the options of the demuxer.
func openManifest(address string, options map[string]string) (*avformat.Input, error) {
	return avformat.OpenInput(address, avformat.InputOptions{Private: options, Context: context.Background()})
}

// countFrames reads all packets. The times of each stream must increase.
//
// Parameters:
//   - tb: the test.
//   - in: the input.
//
// The result has the number of packets for each stream.
func countFrames(tb testing.TB, in *avformat.Input) []int {
	tb.Helper()
	counts, last := make([]int, len(in.Streams)), make([]int64, len(in.Streams))
	for {
		var p avcodec.Packet
		if err := in.ReadPacket(&p); err != nil {
			if err != io.EOF {
				tb.Error(err)
			}
			return counts
		}
		if counts[p.Stream] > 0 && p.DTS <= last[p.Stream] {
			tb.Errorf("stream %d: the time %d comes after %d", p.Stream, p.DTS, last[p.Stream])
		}
		counts[p.Stream]++
		last[p.Stream] = p.DTS
		p.Release()
	}
}

// TestRead reads the streams that the muxer writes, from the start and from a different time.
func TestRead(t *testing.T) {
	for name, options := range map[string]map[string]string{
		"timeline":    {},
		"numbers":     {"use_timeline": "0"},
		"list":        {"use_timeline": "0", "use_template": "0"},
		"single file": {"single_file": "1"},
	} {
		address := filepath.Join(t.TempDir(), "o.mpd")
		options["seg_duration"] = "1"
		out, err := newOutput(t, address, avcodec.MPEG4, avcodec.ALAC, options)
		if err == nil {
			err = writeFrames(out, 5*frameRate, []byte("frame"))
		}
		if err != nil {
			t.Fatal(err)
		}
		in, err := openManifest(address, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if in.Duration() != 5*second || len(in.Streams) != 2 || in.Streams[0].ID != avcodec.MPEG4 || in.Streams[1].ID != avcodec.ALAC {
			t.Errorf("%s: the streams are not correct, the duration is %d", name, in.Duration())
		}
		if id, _ := in.Streams[1].Metadata.Get("id"); id != "1" {
			t.Errorf("%s: the identifier is %q", name, id)
		}
		if got := countFrames(t, in); got[0] != 5*frameRate || got[1] != 5*frameRate {
			t.Errorf("%s: got %d frames", name, got)
		}
		if err := in.SeekTo(3_500_000); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := countFrames(t, in); got[0] != 2*frameRate {
			t.Errorf("%s: got %d frames after the seek operation", name, got)
		}
		in.Close()
	}
}

// server is a web server for a live stream. Each request for the manifest makes one more segment available.
type server struct {
	http.Handler
	segments int // The number of segments that are available.
	missing  string
}

// ServeHTTP implements [http.Handler].
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == s.missing:
		http.NotFound(w, r)
	case strings.HasSuffix(r.URL.Path, ".mpd"):
		s.segments++
		kind := "dynamic"
		if s.segments == 6 {
			kind = "static"
		}
		// The server keeps the last three segments.
		first := max(s.segments-3, 0)
		fmt.Fprintf(w, `%s type="%s"><Period><AdaptationSet mimeType="video/mp4"><SegmentTemplate timescale="10" startNumber="%d"
			initialization="init-stream0.m4s" media="chunk-stream0-$Number%%05d$.m4s"><SegmentTimeline><S t="%d" d="1" r="%d"/></SegmentTimeline>
			</SegmentTemplate><Representation id="v"/></AdaptationSet></Period></MPD>`, header, kind, first+1, first, s.segments-first-1)
	default:
		s.Handler.ServeHTTP(w, r)
	}
}

// TestLive reads a stream during its recording. One segment is missing.
func TestLive(t *testing.T) {
	directory := t.TempDir()
	out, err := newOutput(t, filepath.Join(directory, "o.mpd"), avcodec.MPEG4, avcodec.ALAC, map[string]string{"seg_duration": "1"})
	if err == nil {
		err = writeFrames(out, 6*frameRate, []byte("frame"))
	}
	if err != nil {
		t.Fatal(err)
	}
	for missing, want := range map[string]int{"": 6, "/chunk-stream0-00003.m4s": 5} {
		s := httptest.NewServer(&server{Handler: http.FileServer(http.Dir(directory)), missing: missing})
		in, err := openManifest(s.URL+"/live.mpd", nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := countFrames(t, in); got[0] != want*frameRate {
			t.Errorf("missing %q: got %d frames, want %d", missing, got[0], want*frameRate)
		}
		in.Close()
		s.Close()
	}
}

// TestSelection stops one track after the search for the stream information. The packets from the search stay available.
func TestSelection(t *testing.T) {
	address := filepath.Join(t.TempDir(), "o.mpd")
	out, err := newOutput(t, address, avcodec.MPEG4, avcodec.ALAC, map[string]string{"seg_duration": "1"})
	if err == nil {
		err = writeFrames(out, 3*frameRate, []byte("frame"))
	}
	if err != nil {
		t.Fatal(err)
	}
	in, err := openManifest(address, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	in.Streams[0].Discard = avcodec.DiscardAll
	if got := countFrames(t, in); got[0] >= 2*frameRate || got[1] != 3*frameRate {
		t.Errorf("got %d frames", got)
	}
}

// TestLimits examines manifests that try to open other files, and manifests without media.
func TestLimits(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	track := `><Period><AdaptationSet mimeType="video/mp4"><Representation id="1">%s</Representation></AdaptationSet></Period></MPD>`
	for _, test := range []struct{ inside, want string }{
		{`<BaseURL>secret.txt</BaseURL>`, "blocked for security reasons"},
		{`<BaseURL>tcp://127.0.0.1:1/a.mp4</BaseURL>`, "cannot use the protocol"},
		{`<BaseURL>missing.mp4</BaseURL>`, "no such file"},
		{`<SegmentTemplate media="missing$Number$.mp4" duration="1"/>`, "cannot open the segment"},
		{``, "no media"},
	} {
		address := filepath.Join(directory, "a.mpd")
		if err := os.WriteFile(address, fmt.Appendf(nil, header+track, test.inside), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openManifest(address, nil); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: the error is %v", test.inside, err)
		}
	}
	for _, text := range []string{"", "<a/>", header + "/>"} {
		if _, err := parse([]byte(text), "a.mpd", time.Now(), t.Logf); !errors.Is(err, avutil.ErrInvalidData) {
			t.Errorf("%q: the error is %v", text, err)
		}
	}
}

// FuzzParse reads incorrect manifests.
func FuzzParse(f *testing.F) {
	f.Add(header + `type="dynamic" availabilityStartTime="1970-01-01T00:00:10Z" timeShiftBufferDepth="PT1M"><Period><AdaptationSet mimeType="audio/mp4">
		<SegmentTemplate media="$Time$" timescale="3" startNumber="4"><SegmentTimeline><S t="5" d="2" r="-1"/><S t="50" d="1" r="7"/></SegmentTimeline>
		</SegmentTemplate><Representation id="1" bandwidth="1"/></AdaptationSet></Period></MPD>`)
	f.Add(header + `mediaPresentationDuration="PT1M"><Period duration="PT9S"><AdaptationSet mimeType="audio/mp4"><Representation id="1">
		<SegmentList duration="9"><Initialization range="0-9"/><SegmentURL mediaRange="10-19"/></SegmentList></Representation></AdaptationSet></Period></MPD>`)
	f.Fuzz(func(t *testing.T, text string) {
		now := time.Unix(100, 0)
		p, err := parse([]byte(text), "http://host/a.mpd", now, func(string, ...any) {})
		if err != nil {
			return
		}
		for _, track := range p.tracks {
			low, start, high := p.lowest(track, now), p.start(track, now), p.highest(track, now)
			for _, number := range []int64{low, start, high, high + 1} {
				track.place(number)
				track.find(track.startOf(number))
				track.follow(track, number)
			}
		}
	})
}

// BenchmarkRead reads one minute of a stream with segments of 1 MB.
func BenchmarkRead(b *testing.B) {
	const size, count = 1 << 14, 60 * frameRate
	address := filepath.Join(b.TempDir(), "o.mpd")
	out, err := newOutput(b, address, avcodec.MPEG4, avcodec.ALAC, map[string]string{"seg_duration": "2"})
	if err == nil {
		err = writeFrames(out, count, make([]byte, size))
	}
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(2 * size * count)
	for b.Loop() {
		in, err := openManifest(address, nil)
		if err != nil {
			b.Fatal(err)
		}
		if got := countFrames(b, in); got[0] != count {
			b.Fatalf("got %d frames", got[0])
		}
		in.Close()
	}
}

// BenchmarkParse reads a manifest with 10 000 runs in its timeline.
func BenchmarkParse(b *testing.B) {
	const count = 10_000
	text := header + `><Period><AdaptationSet mimeType="audio/mp4"><SegmentTemplate media="$Time$"><SegmentTimeline>` +
		strings.Repeat(`<S d="96000"/>`, count) + `</SegmentTimeline></SegmentTemplate><Representation id="1"/></AdaptationSet></Period></MPD>`
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		if p := parseText(b, text); p.tracks[0].segments() != count {
			b.Fatal("the number of segments is not correct")
		}
	}
}
