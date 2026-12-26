// synchronization of the frames of several inputs
// Copyright (c) 2013 Nicolas George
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

// Ported to Go from libavfilter/framesync.c in FFmpeg 9.1.

package avfilter

import (
	"errors"
	"io"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// Extension selects what an input of a [Synchronizer] gives when it has no frame.
type Extension int

const (
	ExtensionStop     Extension = iota // Stop all inputs.
	ExtensionNone                      // Continue without this input.
	ExtensionInfinity                  // Use the nearest frame of this input.
)

// EndAction selects what a filter does when one of its second inputs is at the end.
type EndAction int

const (
	EndRepeat EndAction = iota // Use the last frame again.
	EndAll                     // Stop the filter.
	EndPass                    // Continue without this input.
)

// syncState tells which part of an input is complete.
type syncState int

const (
	syncBefore syncState = iota // The first frame did not come yet.
	syncRunning
	syncEnded
)

// SyncInput is one input of a [Synchronizer].
type SyncInput struct {
	// Before and After select what to do before the first frame and after the last frame.
	Before, After Extension
	// Level is the importance of the input. A frame of the inputs with the highest level makes an event. An input with
	// the level zero never makes an event.
	Level int

	frame, next  *avutil.Frame // The current frame and the next frame. Each one can be nil.
	pts, nextPTS int64
	hasNext      bool // The next frame, or the end of the input, is known.
	state        syncState
	nearest      bool // Use the frame with the nearest time, not the last one.
}

// SyncOptions are the options that the user has for a filter with several inputs.
type SyncOptions struct {
	End        EndAction
	Shortest   bool // Stop when the first input is at its end.
	RepeatLast bool // Use the last frame of a second input until the end.
	Nearest    bool // Use the frame of a second input with the nearest time.
}

// SyncOptionNames lists the names of the options that [ParseSyncOptions] reads.
var SyncOptionNames = []string{"eof_action", "shortest", "repeatlast", "ts_sync_mode"}

// ParseSyncOptions reads the options.
//
// Parameters:
//   - o: the set of options.
func ParseSyncOptions(o *avutil.Options) SyncOptions {
	return SyncOptions{
		End: avutil.Choice(o, "eof_action", EndRepeat, map[string]EndAction{
			"repeat": EndRepeat, "endall": EndAll, "pass": EndPass,
		}),
		Shortest: o.Bool("shortest", false), RepeatLast: o.Bool("repeatlast", true),
		Nearest: avutil.Choice(o, "ts_sync_mode", 0, map[string]int{"default": 0, "nearest": 1}) == 1,
	}
}

// Synchronizer finds the frames of several inputs that belong together. A filter embeds it and gets the method Activate
// from it.
type Synchronizer struct {
	Inputs   []SyncInput
	TimeBase avutil.Rational // The time base of the events.
	PTS      int64           // The time of the current event.

	context *Context
	options SyncOptions
	level   int // Only the inputs with this level make events.
	event   func() error
	ready   bool // An event can start.
	ended   bool
}

// Start prepares the synchronization. The filter calls it when its inputs are ready.
//
// Parameters:
//   - c: the filter.
//   - options: the options of the user.
//   - event: makes one output frame. It gets the input frames from [Synchronizer.Take] and [Synchronizer.Current].
//   - inputs: the properties of the inputs.
func (s *Synchronizer) Start(c *Context, options SyncOptions, event func() error, inputs ...SyncInput) error {
	s.Close()
	*s = Synchronizer{context: c, options: options, event: event, Inputs: inputs}
	pass := !options.RepeatLast || options.End == EndPass
	stop := options.Shortest || !pass && options.End == EndAll
	for i := range inputs {
		in := &inputs[i]
		in.pts, in.nextPTS = avutil.NoTimestamp, avutil.NoTimestamp
		if pass && i > 0 {
			in.After, in.Level = ExtensionNone, 0
		}
		if stop {
			in.After = ExtensionStop
		}
		if in.Level > 0 {
			s.TimeBase = commonTimeBase(s.TimeBase, c.Inputs[i].TimeBase)
		}
	}
	if s.TimeBase.Num == 0 {
		return errors.New("the inputs have no common time base")
	}
	s.level = math.MaxInt
	s.updateLevel(avutil.NoTimestamp)
	return nil
}

// synchronizer returns the synchronizer of a filter that embeds it.
func (s *Synchronizer) synchronizer() *Synchronizer { return s }

// Succeed implements [Successor]. The filter continues with the frames that the previous one has.
func (s *Synchronizer) Succeed(previous Filter) {
	old, event := previous.(interface{ synchronizer() *Synchronizer }).synchronizer(), s.event
	*s = *old
	s.event = event
	*old = Synchronizer{}
}

// StartPair prepares the synchronization of two inputs. The first one decides the times of the output. The second one
// has the picture that changes the picture of the first one.
//
// Parameters: refer to [Synchronizer.Start]. The function event gets the frames from [Synchronizer.TakePair].
func (s *Synchronizer) StartPair(c *Context, options SyncOptions, event func() error) error {
	return s.Start(c, options, event,
		SyncInput{Level: 2, Before: ExtensionStop, After: ExtensionInfinity},
		SyncInput{Level: 1, Before: ExtensionNone, After: ExtensionInfinity},
	)
}

// TakePair returns the frames of the two inputs for the current event. The first frame belongs to the caller, and it has
// the time for the output. The second frame is nil if there is no frame, or if the timeline disables the filter.
func (s *Synchronizer) TakePair() (main, second *avutil.Frame) {
	main = s.Take(0)
	main.PTS = avutil.RescaleTime(s.PTS, s.TimeBase, s.context.Outputs[0].TimeBase)
	if !s.context.Disabled {
		second = s.Current(1)
	}
	return main, second
}

// commonTimeBase returns a time base that can show the times of two inputs.
//
// Parameters:
//   - a, b: the time bases. If a is zero, the result is b.
func commonTimeBase(a, b avutil.Rational) avutil.Rational {
	if a.Num == 0 {
		return b
	}
	den := a.Den / divisor(a.Den, b.Den) * b.Den
	if den >= avutil.Microseconds.Den/2 {
		return avutil.Microseconds
	}
	return avutil.Rational{Num: divisor(a.Num, b.Num), Den: den}
}

// divisor returns the greatest common divisor of two positive numbers.
func divisor(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// Close releases the frames.
func (s *Synchronizer) Close() {
	for i := range s.Inputs {
		in := &s.Inputs[i]
		for _, frame := range []*avutil.Frame{in.frame, in.next} {
			if frame != nil {
				frame.Release()
			}
		}
		in.frame, in.next = nil, nil
	}
}

// Current returns the current frame of an input. The synchronizer keeps the frame. The result can be nil.
//
// Parameters:
//   - index: the index of the input.
func (s *Synchronizer) Current(index int) *avutil.Frame { return s.Inputs[index].frame }

// Take returns the current frame of an input. The frame then belongs to the caller. The result can be nil.
//
// Parameters:
//   - index: the index of the input.
func (s *Synchronizer) Take(index int) *avutil.Frame {
	in := &s.Inputs[index]
	if in.frame == nil {
		return nil
	}
	s.ready = false
	end := int64(math.MaxInt64)
	if in.hasNext {
		end = in.nextPTS
	}
	for i := range s.Inputs {
		// A different input can make an event before this input has its next frame.
		if other := &s.Inputs[i]; i != index && other.Level > 0 && (!other.hasNext || other.nextPTS < end) {
			return in.frame.Share()
		}
	}
	frame := in.frame
	in.frame = nil
	return frame
}

// Activate implements [Activator].
func (s *Synchronizer) Activate() error {
	if s.context.StopIfClosed() {
		return nil
	}
	if err := s.advance(); err != nil || s.ended || !s.ready {
		return err
	}
	err := s.event()
	s.ready = false
	return err
}

// end stops the outputs.
//
// Parameters:
//   - pts: the time of the end, or avutil.NoTimestamp.
func (s *Synchronizer) end(pts int64) {
	s.ended, s.ready = true, false
	for _, out := range s.context.Outputs {
		out.Finish(io.EOF, pts)
	}
}

// updateLevel finds the highest level of the inputs that are not at their end.
//
// Parameters:
//   - pts: the time of the end, for use if no input can make an event.
func (s *Synchronizer) updateLevel(pts int64) {
	level := 0
	for i := range s.Inputs {
		if in := &s.Inputs[i]; in.state != syncEnded {
			level = max(level, in.Level)
		}
	}
	for i := range s.Inputs {
		s.Inputs[i].nearest = s.options.Nearest && s.Inputs[i].Level < level
	}
	if level == 0 {
		s.end(pts)
		return
	}
	s.level = level
}

// advance moves to the next event. If more input is necessary, it requests frames and s.ready stays false.
func (s *Synchronizer) advance() error {
	for !s.ready && !s.ended {
		if complete, err := s.fill(); err != nil || !complete {
			return err
		}
		pts := int64(math.MaxInt64)
		for i := range s.Inputs {
			if in := &s.Inputs[i]; in.hasNext {
				pts = min(pts, in.nextPTS)
			}
		}
		if pts == math.MaxInt64 {
			s.end(avutil.NoTimestamp)
			return nil
		}
		for i := range s.Inputs {
			if in := &s.Inputs[i]; in.changesAt(pts) {
				s.change(in)
			}
		}
		for i := range s.Inputs {
			if in := &s.Inputs[i]; in.state == syncBefore && in.Before == ExtensionStop {
				s.ready = false
			}
		}
		s.PTS = pts
	}
	return nil
}

// changesAt tells if the next frame of the input becomes the current frame.
//
// Parameters:
//   - pts: the time of the event.
func (in *SyncInput) changesAt(pts int64) bool {
	nearer := in.nearest && in.hasNext && in.nextPTS != math.MaxInt64 && in.pts != avutil.NoTimestamp &&
		in.nextPTS-pts < pts-in.pts
	return in.nextPTS == pts || nearer || in.Before == ExtensionInfinity && in.state == syncBefore
}

// change makes the next frame of an input the current frame.
//
// Parameters:
//   - in: the input.
func (s *Synchronizer) change(in *SyncInput) {
	if in.frame != nil {
		in.frame.Release()
	}
	in.frame, in.pts = in.next, in.nextPTS
	in.next, in.nextPTS, in.hasNext = nil, avutil.NoTimestamp, false
	if in.frame != nil {
		in.state = syncRunning
		s.ready = s.ready || in.Level == s.level
		return
	}
	in.state = syncEnded
	if in.After == ExtensionStop {
		s.end(avutil.NoTimestamp)
	}
}

// fill gets the next frame of each input. The result tells if all inputs have one.
func (s *Synchronizer) fill() (complete bool, err error) {
	c := s.context
	active := 0
	var missing []*Link
	for i := range s.Inputs {
		in, link := &s.Inputs[i], c.Inputs[i]
		if in.hasNext || in.state == syncEnded {
			continue
		}
		active++
		if frame := link.Next(); frame != nil {
			frame.PTS = avutil.RescaleTime(frame.PTS, link.TimeBase, s.TimeBase)
			in.next, in.nextPTS, in.hasNext = frame, frame.PTS, true
		} else if status, pts := link.Status(); status != nil {
			s.finishInput(in, status, pts)
		} else {
			missing = append(missing, link)
		}
	}
	if len(missing) == 0 {
		return true, nil
	}
	if len(missing) == active && !slices.ContainsFunc(c.Outputs, (*Link).Wanted) {
		return false, ErrNotReady
	}
	for _, link := range missing {
		link.Request()
	}
	return false, nil
}

// finishInput notes that an input is at its end.
//
// Parameters:
//   - in: the input.
//   - status: the status of the link.
//   - pts: the time of the end.
func (s *Synchronizer) finishInput(in *SyncInput, status error, pts int64) {
	in.Level = 0
	if status != io.EOF {
		pts = avutil.NoTimestamp
	}
	s.updateLevel(pts)
	in.next, in.hasNext = nil, true
	in.nextPTS = in.pts + 1
	if in.state != syncRunning || in.After == ExtensionInfinity {
		in.nextPTS = math.MaxInt64
	}
}
