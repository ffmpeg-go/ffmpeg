// the filters that change the size and the format of pictures
// Copyright (c) 2007 Bobby Bingham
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

// Ported to Go from libavfilter/vf_scale.c and libavfilter/scale_eval.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/swscale"
)

// scaleOptions lists the options that only the scale filters have, in the order for options without names.
var scaleOptions = strings.Fields(`w h flags interl size in_color_matrix out_color_matrix in_range out_range in_chroma_loc
	out_chroma_loc in_primaries out_primaries in_transfer out_transfer in_v_chr_pos in_h_chr_pos out_v_chr_pos
	out_h_chr_pos force_original_aspect_ratio force_divisible_by reset_sar param0 param1 eval`)

// scaleAliases gives the short names of the options.
var scaleAliases = map[string]string{"width": "w", "height": "h", "s": "size"}

func init() {
	common := avfilter.Descriptor{Unnamed: len(scaleOptions), Aliases: scaleAliases}
	common.Options = append(append(common.Options, scaleOptions...), swscale.OptionNames...)

	scale := common
	scale.Name, scale.Description = "scale", "Scale the input video size and/or convert the image format."
	scale.Options = append(scale.Options, avfilter.SyncOptionNames...)
	scale.Inputs, scale.Outputs, scale.New = avfilter.VideoPads, avfilter.VideoPads, newScale
	avfilter.Register(&scale)

	old := common
	old.Name = "scale2ref"
	old.Description = "Scale the input video size and/or convert the image format to the given reference."
	pads := []avfilter.Pad{avfilter.VideoPads[0], referencePad}
	old.Inputs, old.Outputs, old.New = pads, pads, newScaleToReference
	avfilter.Register(&old)
}

// referencePad is the input for the picture whose size the filter uses.
var referencePad = avfilter.Pad{Name: "ref", Type: avutil.MediaVideo}

// aspectMode selects how the filter keeps the shape of the picture.
type aspectMode int

const (
	aspectFree     aspectMode = iota // Use the size from the user.
	aspectDecrease                   // Make one side smaller.
	aspectIncrease                   // Make one side larger.
)

// overrides contains the color properties from the user. A property is nil if the user did not set it.
type overrides struct {
	space     *avutil.ColorSpace
	colors    *avutil.ColorRange
	primaries *avutil.ColorPrimaries
	transfer  *avutil.ColorTransfer
	location  *avutil.ChromaLocation
}

// apply changes the color properties of a frame.
//
// Parameters:
//   - c: the properties.
func (v *overrides) apply(c *avutil.Color) {
	replace(&c.Space, v.space)
	replace(&c.Range, v.colors)
	replace(&c.Primaries, v.primaries)
	replace(&c.Transfer, v.transfer)
	replace(&c.Location, v.location)
}

// replace writes a value if it is not nil.
//
// Parameters:
//   - dst: the variable.
//   - value: the new value, or nil.
func replace[T any](dst, value *T) {
	if value != nil {
		*dst = *value
	}
}

// These tables give the names that the filters have for the color properties. FFmpeg does not use the usual names.
var (
	spaceNames = map[string]avutil.ColorSpace{
		"bt601": avutil.SpaceBT470BG, "bt470": avutil.SpaceBT470BG, "smpte170m": avutil.SpaceBT470BG,
		"bt470bg": avutil.SpaceBT470BG, "bt709": avutil.SpaceBT709, "fcc": avutil.SpaceFCC,
		"smpte240m": avutil.SpaceSMPTE240M, "bt2020": avutil.SpaceBT2020NCL, "bt2020nc": avutil.SpaceBT2020NCL,
	}
	rangeNames = map[string]avutil.ColorRange{
		"full": avutil.RangeFull, "jpeg": avutil.RangeFull, "pc": avutil.RangeFull,
		"limited": avutil.RangeLimited, "mpeg": avutil.RangeLimited, "tv": avutil.RangeLimited,
	}
	locationNames  = map[string]avutil.ChromaLocation{"unknown": avutil.ChromaUnspecified}
	primariesNames = map[string]avutil.ColorPrimaries{"jedec-p22": avutil.PrimariesEBU3213}
	transferNames  = map[string]avutil.ColorTransfer{
		"gamma22": avutil.TransferGamma22, "gamma28": avutil.TransferGamma28,
		"srgb": avutil.TransferIEC6196621, "xvycc": avutil.TransferIEC6196624,
	}
)

// colorOption reads a color property. The result is nil if the option is not set, or if the user wants the automatic
// value.
//
// Parameters:
//   - o: the set of options.
//   - name: the name of the option.
//   - names: the names that are different from the usual names of FFmpeg.
//   - parse: finds the value for a usual name or for a number.
//   - supported: tells if the filter supports a value. It can be nil.
func colorOption[T ~int](o *avutil.Options, name string, names map[string]T, parse func(string) (T, error), supported func(T) bool) *T {
	return avutil.Option(o, name, nil, func(s string) (*T, error) {
		if s == "auto" || s == "-1" {
			return nil, nil
		}
		value, ok := names[s]
		if !ok {
			var err error
			if value, err = parse(s); err != nil {
				return nil, err
			}
		}
		if supported != nil && !supported(value) {
			return nil, fmt.Errorf("the scaler does not support %q", s)
		}
		return &value, nil
	})
}

// newOverrides reads the color properties for one side of the filter.
//
// Parameters:
//   - o: the set of options.
//   - side: "in_" or "out_".
func newOverrides(o *avutil.Options, side string) overrides {
	v := overrides{
		space:     colorOption(o, side+"color_matrix", spaceNames, avutil.ParseColorSpace, swscale.SupportsSpace),
		colors:    colorOption(o, side+"range", rangeNames, avutil.ParseColorRange, nil),
		primaries: colorOption(o, side+"primaries", primariesNames, avutil.ParseColorPrimaries, swscale.SupportsPrimaries),
		transfer:  colorOption(o, side+"transfer", transferNames, avutil.ParseColorTransfer, swscale.SupportsTransfer),
		location:  colorOption(o, side+"chroma_loc", locationNames, avutil.ParseChromaLocation, nil),
	}
	if v.colors != nil && *v.colors == avutil.RangeUnknown {
		v.colors = nil
	}
	if v.location != nil && *v.location == avutil.ChromaUnspecified {
		v.location = nil
	}
	return v
}

// These are the names of the constants in the expressions for the size.
var (
	scaleNames = strings.Fields(`in_w iw in_h ih out_w ow out_h oh a sar dar hsub vsub ohsub ovsub n t
		ref_w rw ref_h rh ref_a ref_sar ref_dar rdar ref_hsub ref_vsub ref_n ref_t ref_pos
		main_w main_h main_a main_sar main_dar mdar main_hsub main_vsub main_n main_t main_pos`)
	referenceNames = scaleNames[17:31]
	mainNames      = scaleNames[31:]
	frameNames     = []string{"n", "t", "main_n", "main_t", "main_pos"} // These change with each frame.
)

// scaler is the common part of the filters scale and scale2ref.
type scaler struct {
	context       *avfilter.Context
	options       swscale.Options
	converter     *swscale.Context
	in, out       overrides
	interlaced    int // 1 for interlaced frames, 0 for progressive frames, and -1 for the property of each frame.
	aspect        aspectMode
	divisor       int
	resetAspect   bool
	eachFrame     bool // Calculate the expressions for each frame.
	width, height *eval.Expression
	usesReference bool
	constants     map[string]float64
	size          [2]int // The results of the expressions, before the changes for the shape of the picture.
	shape         int    // The index of the input that has the shape of the output.
}

// newScaler reads the options.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
//   - shape: the index of the input that has the shape of the output.
func newScaler(c *avfilter.Context, o *avutil.Options, shape int) (*scaler, error) {
	s := &scaler{
		context: c, shape: shape, options: swscale.ParseOptions(o), in: newOverrides(o, "in_"), out: newOverrides(o, "out_"),
		interlaced: avutil.Option(o, "interl", 0, func(text string) (int, error) {
			if text == "auto" || text == "-1" {
				return -1, nil
			}
			value := avutil.NewOptions(map[string]string{"interl": text})
			if value.Bool("interl", false) {
				return 1, value.Err()
			}
			return 0, value.Err()
		}),
		aspect: avutil.Choice(o, "force_original_aspect_ratio", aspectFree, map[string]aspectMode{
			"disable": aspectFree, "decrease": aspectDecrease, "increase": aspectIncrease,
		}),
		divisor: o.Int("force_divisible_by", 1, 1, 256), resetAspect: o.Bool("reset_sar", false),
		eachFrame: avutil.Choice(o, "eval", 0, map[string]int{"init": 0, "frame": 1}) == 1,
		constants: map[string]float64{},
	}
	s.options.Flags = swscale.ParseFlags(o, "flags", s.options.Flags)
	if o.String("threads", "") == "" {
		s.options.Threads = 0
	}
	position := func(name string) int {
		return o.Int(name, swscale.AutoChromaPosition, swscale.AutoChromaPosition, 512)
	}
	s.options.InputChroma = swscale.ChromaPosition{X: position("in_h_chr_pos"), Y: position("in_v_chr_pos")}
	s.options.OutputChroma = swscale.ChromaPosition{X: position("out_h_chr_pos"), Y: position("out_v_chr_pos")}
	s.converter = swscale.New(s.options)
	width, height, err := scaleSize(o)
	if err != nil {
		return nil, err
	}
	return s, s.parse(width, height)
}

// scaleSize returns the expressions for the width and the height.
//
// Parameters:
//   - o: the options.
func scaleSize(o *avutil.Options) (width, height string, err error) {
	width, height, size := o.String("w", ""), o.String("h", ""), o.String("size", "")
	if size != "" && width+height != "" {
		return "", "", errors.New("use the option size, or the options w and h, but not all of them")
	}
	if width != "" && height == "" {
		width, size = "", width // One value without a name is a size, such as 640x480 or vga.
	}
	if size != "" {
		w, h, err := avutil.ParseImageSize(size)
		if err != nil {
			return "", "", err
		}
		width, height = strconv.Itoa(w), strconv.Itoa(h)
	}
	if width == "" {
		width = "iw"
	}
	if height == "" {
		height = "ih"
	}
	return width, height, nil
}

// parse reads the expressions and finds incorrect constants.
//
// Parameters:
//   - width, height: the expressions.
func (s *scaler) parse(width, height string) (err error) {
	if s.width, err = eval.Parse(width, scaleNames); err != nil {
		return err
	}
	if s.height, err = eval.Parse(height, scaleNames); err != nil {
		return err
	}
	switch {
	case s.width.Uses("out_w", "ow"):
		return fmt.Errorf("the expression %q for the width uses the width of the output", width)
	case s.height.Uses("out_h", "oh"):
		return fmt.Errorf("the expression %q for the height uses the height of the output", height)
	case s.shape == 0 && s.uses(mainNames):
		return errors.New("only the filter scale2ref has the constants for the main input")
	case !s.eachFrame && s.uses(frameNames):
		return errors.New("constants that change with each frame need the option eval=frame")
	}
	s.usesReference = s.usesReference || s.uses(referenceNames)
	return nil
}

// uses tells if one of the expressions uses a constant.
//
// Parameters:
//   - names: the constants.
func (s *scaler) uses(names []string) bool { return s.width.Uses(names...) || s.height.Uses(names...) }

// supported returns a list with the values that the scaler supports.
//
// Parameters:
//   - values: the possible values.
//   - condition: tells if the scaler supports a value.
func supported[T comparable](values []T, condition func(T) bool) *avfilter.List[T] {
	return avfilter.NewList(slices.DeleteFunc(slices.Clone(values), func(v T) bool { return !condition(v) })...)
}

// Negotiate implements [avfilter.Negotiator].
func (s *scaler) Negotiate() error {
	in, out := avfilter.AnyVideo(), avfilter.AnyVideo()
	in.PixelFormats = supported(avutil.PixelFormats(), swscale.SupportsInput)
	in.Spaces = supported(avfilter.AnySpace().Values(), swscale.SupportsSpace)
	if s.options.AlphaBlend != swscale.AlphaIgnore {
		in.Alphas = avfilter.NewList(avutil.AlphaStraight)
	}
	out.PixelFormats = supported(avutil.PixelFormats(), func(f avutil.PixelFormat) bool {
		return swscale.SupportsOutput(f) || f == avutil.PixelFormatPAL8
	})
	out.Spaces = supported(avfilter.AnySpace().Values(), swscale.SupportsSpace)
	if s.out.space != nil {
		out.Spaces = avfilter.NewList(*s.out.space)
	}
	if s.out.colors != nil {
		out.Ranges = avfilter.NewList(*s.out.colors)
	}
	if s.out.location != nil {
		out.Locations = avfilter.NewList(*s.out.location)
	}
	s.context.Inputs[0].To, s.context.Outputs[0].From = in, out
	return nil
}

// setConstants sets the constants for the properties of a link.
//
// Parameters:
//   - link: the link.
//   - prefix: the text before the name of each constant.
func (s *scaler) setConstants(link *avfilter.Link, prefix string) {
	aspect := 1.0
	if link.SampleAspect.Num != 0 {
		aspect = link.SampleAspect.Float()
	}
	d, shape := link.PixelFormat.Descriptor(), float64(link.Width)/float64(link.Height)
	for name, value := range map[string]float64{
		"a": shape, "sar": aspect, "dar": shape * aspect,
		"hsub": float64(int(1) << d.ChromaShiftX), "vsub": float64(int(1) << d.ChromaShiftY),
	} {
		s.constants[prefix+name] = value
	}
}

// setBoth sets a constant that has two names.
//
// Parameters:
//   - first, second: the names.
//   - value: the value.
func (s *scaler) setBoth(first, second string, value float64) {
	s.constants[first], s.constants[second] = value, value
}

// evaluate calculates an expression. A result of zero selects the size of the input.
//
// Parameters:
//   - e: the expression.
//   - zero: the size of the input.
func (s *scaler) evaluate(e *eval.Expression, zero int) (int, error) {
	values := make([]float64, len(scaleNames))
	for i, name := range scaleNames {
		values[i] = s.constants[name]
	}
	v := e.Eval(values)
	switch {
	case math.IsNaN(v):
		return zero, errors.New("an expression for the size has no value")
	case v > math.MaxInt32 || v < math.MinInt32:
		return zero, fmt.Errorf("the size %g is too large", v)
	case int(v) == 0:
		return zero, nil
	}
	return int(v), nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *scaler) ConfigureOutput(out *avfilter.Link) error {
	input, first := s.context.Inputs[s.shape], s.context.Inputs[0]
	s.setBoth("in_w", "iw", float64(input.Width))
	s.setBoth("in_h", "ih", float64(input.Height))
	s.setBoth("out_w", "ow", math.NaN())
	s.setBoth("out_h", "oh", math.NaN())
	s.setConstants(input, "")
	d := out.PixelFormat.Descriptor()
	s.constants["ohsub"], s.constants["ovsub"] = float64(int(1)<<d.ChromaShiftX), float64(int(1)<<d.ChromaShiftY)
	if s.shape != 0 {
		s.constants["main_w"], s.constants["main_h"] = float64(first.Width), float64(first.Height)
		s.setConstants(first, "main_")
		s.constants["mdar"] = s.constants["main_dar"]
	}
	if s.usesReference {
		reference := s.context.Inputs[1]
		s.setBoth("ref_w", "rw", float64(reference.Width))
		s.setBoth("ref_h", "rh", float64(reference.Height))
		s.setConstants(reference, "ref_")
		s.constants["rdar"] = s.constants["ref_dar"]
	}
	// Each expression can use the result of the other one. Thus the first result for the width can be incorrect.
	width, _ := s.evaluate(s.width, input.Width)
	s.setBoth("out_w", "ow", float64(width))
	height, err := s.evaluate(s.height, input.Height)
	if err != nil {
		return err
	}
	s.setBoth("out_h", "oh", float64(height))
	if width, err = s.evaluate(s.width, input.Width); err != nil {
		return err
	}
	s.setBoth("out_w", "ow", float64(width))
	s.size = [2]int{width, height}

	pixel := 1.0
	if s.resetAspect {
		if pixel = s.constants["sar"]; s.shape != 0 {
			pixel = s.constants["main_sar"]
		}
	}
	if out.Width, out.Height, err = s.adjust(input, pixel); err != nil {
		return err
	}
	out.SampleAspect = first.SampleAspect
	if s.resetAspect {
		out.SampleAspect = avutil.Rational{Num: 1, Den: 1}
	} else if first.SampleAspect.Num != 0 {
		out.SampleAspect = s.outputAspect(first, out, first.SampleAspect)
	}
	return nil
}

// outputAspect returns the shape of a pixel of the output. The picture keeps its shape.
//
// Parameters:
//   - in, out: the links with the sizes.
//   - aspect: the shape of a pixel of the input.
func (s *scaler) outputAspect(in, out *avfilter.Link, aspect avutil.Rational) avutil.Rational {
	r, _ := avutil.Reduce(int64(aspect.Num)*int64(out.Height)*int64(in.Width),
		int64(aspect.Den)*int64(out.Width)*int64(in.Height), math.MaxInt32)
	return r
}

// adjust changes the size to keep the shape of the picture. A side of -1 comes from the other side. A side of -n also
// becomes a multiple of n.
//
// Parameters:
//   - in: the input that has the shape.
//   - pixel: the width of an input pixel divided by its height.
func (s *scaler) adjust(in *avfilter.Link, pixel float64) (width, height int, err error) {
	w, h := int64(s.size[0]), int64(s.size[1])
	inWidth, inHeight := float64(in.Width)*pixel, int64(in.Height)
	multiple := func(v int64) int64 { return max(-v, 1) }
	factorW, factorH := multiple(w), multiple(h)
	if w < 0 && h < 0 {
		w, h = int64(inWidth), inHeight
	}
	if w < 0 {
		w = avutil.Rescale(h, int64(inWidth), inHeight*factorW, avutil.RoundNearest) * factorW
	}
	if h < 0 {
		h = avutil.Rescale(w, inHeight, int64(inWidth*float64(factorH)), avutil.RoundNearest) * factorH
	}
	if n := int64(s.divisor); s.aspect != aspectFree {
		otherW := avutil.Rescale(h, int64(inWidth), inHeight*n, avutil.RoundNearest) * n
		otherH := avutil.Rescale(w, inHeight, int64(inWidth*float64(n)), avutil.RoundNearest) * n
		if s.aspect == aspectDecrease {
			w, h = min(w, otherW)/n*n, min(h, otherH)/n*n
		} else {
			w, h = (max(w, otherW)+n-1)/n*n, (max(h, otherH)+n-1)/n*n
		}
	}
	if w <= 0 || h <= 0 || w > math.MaxInt32 || h > math.MaxInt32 {
		return 0, 0, fmt.Errorf("the size %dx%d of the output is not possible", w, h)
	}
	return int(w), int(h), nil
}

// changed tells if a frame does not have the properties of its link.
//
// Parameters:
//   - link: the link.
//   - frame: the frame.
func changed(link *avfilter.Link, frame *avutil.Frame) bool {
	return frame.Width != link.Width || frame.Height != link.Height || frame.PixelFormat != link.PixelFormat ||
		frame.SampleAspect != link.SampleAspect || frame.Color.Space != link.Color.Space || frame.Color.Range != link.Color.Range
}

// update gives a link the properties of a frame.
//
// Parameters: refer to [changed].
func update(link *avfilter.Link, frame *avutil.Frame) {
	link.Width, link.Height, link.PixelFormat = frame.Width, frame.Height, frame.PixelFormat
	link.SampleAspect, link.Color.Space, link.Color.Range = frame.SampleAspect, frame.Color.Space, frame.Color.Range
}

// setFrame sets the constants for the number and the time of a frame.
//
// Parameters:
//   - link: the link that the frame came from.
//   - frame: the frame.
//   - prefix: the text before the name of each constant.
func (s *scaler) setFrame(link *avfilter.Link, frame *avutil.Frame, prefix string) {
	s.constants[prefix+"n"], s.constants[prefix+"t"] = float64(link.FramesOut), link.PTSSeconds(frame.PTS)
}

// reconfigure calculates the size again if this is necessary.
//
// Parameters:
//   - frame: the next frame of the first input.
func (s *scaler) reconfigure(frame *avutil.Frame) error {
	in, out := s.context.Inputs[0], s.context.Outputs[0]
	different := changed(in, frame)
	if !different && (!s.eachFrame || s.shape == 0 && !s.uses(frameNames)) {
		return nil
	}
	if !s.eachFrame { // The expressions keep their first results.
		if err := s.parse(strconv.Itoa(s.size[0]), strconv.Itoa(s.size[1])); err != nil {
			return err
		}
	}
	prefix := ""
	if s.shape != 0 {
		prefix = "main_"
	}
	s.setFrame(in, frame, prefix)
	update(in, frame)
	return s.ConfigureOutput(out)
}

// convert changes the size and the format of a frame. The frame then belongs to the function.
//
// Parameters:
//   - in: the frame.
func (s *scaler) convert(in *avutil.Frame) (*avutil.Frame, error) {
	if err := s.reconfigure(in); err != nil {
		in.Release()
		return nil, err
	}
	link, first := s.context.Outputs[0], s.context.Inputs[0]
	s.in.apply(&in.Color)
	interlaced := in.Interlaced
	if s.interlaced >= 0 {
		in.Interlaced = s.interlaced > 0
	}
	out := &avutil.Frame{PixelFormat: link.PixelFormat, Width: link.Width, Height: link.Height}
	out.CopyProperties(in)
	if out.Width != in.Width || out.Height != in.Height {
		out.SideData = out.SideData.WithoutSize()
	}
	out.Color.Range, out.Color.Space, out.Color.Alpha = link.Color.Range, link.Color.Space, link.Color.Alpha
	if link.Color.Location != avutil.ChromaUnspecified {
		out.Color.Location = link.Color.Location
	}
	replace(&out.Color.Location, s.out.location)
	replace(&out.Color.Primaries, s.out.primaries)
	replace(&out.Color.Transfer, s.out.transfer)
	if out.Color.Primaries != in.Color.Primaries || out.Color.Transfer != in.Color.Transfer {
		out.SideData = out.SideData.WithoutColor()
	}
	if s.resetAspect {
		out.SampleAspect = link.SampleAspect
	} else if in.SampleAspect.Num != 0 {
		out.SampleAspect = s.outputAspect(first, link, in.SampleAspect)
	}
	if swscale.Same(out, in) {
		in.Color.Location, in.Interlaced = out.Color.Location, interlaced
		return in, nil
	}
	defer in.Release()
	if err := out.AllocateImage(); err != nil {
		return nil, err
	}
	if out.PixelFormat == avutil.PixelFormatPAL8 {
		out.PixelFormat = avutil.PixelFormatBGR8
		swscale.SetPalette(out.Data[1], out.PixelFormat)
	}
	if err := s.converter.Scale(out, in); err != nil {
		out.Release()
		return nil, err
	}
	out.PixelFormat, out.Interlaced = link.PixelFormat, interlaced
	return out, nil
}

// AcceptsAllSizes tells the graph that the size and the format of the frames can change.
func (s *scaler) AcceptsAllSizes() {}

// scale changes the size of one input. The size can come from a second input.
type scale struct {
	*scaler
	avfilter.Synchronizer
	syncOptions avfilter.SyncOptions
	started     bool
}

// newScale makes the filter scale.
func newScale(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	s, err := newScaler(c, o, 0)
	if err != nil {
		return nil, err
	}
	if s.usesReference {
		c.SetInputs([]avfilter.Pad{avfilter.VideoPads[0], referencePad})
	}
	return &scale{scaler: s, syncOptions: avfilter.ParseSyncOptions(o)}, nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *scale) ConfigureOutput(out *avfilter.Link) error {
	if err := s.scaler.ConfigureOutput(out); err != nil {
		return err
	}
	inputs := []avfilter.SyncInput{{Level: 1, Before: avfilter.ExtensionStop, After: avfilter.ExtensionStop}}
	if s.usesReference {
		inputs = append(inputs, avfilter.SyncInput{Before: avfilter.ExtensionNone, After: avfilter.ExtensionInfinity})
	}
	return s.Start(s.context, s.syncOptions, s.makeFrame, inputs...)
}

// makeFrame sends one frame to the output.
func (s *scale) makeFrame() error {
	frame := s.Take(0)
	out := s.context.Outputs[0]
	if s.usesReference {
		if err := s.examine(s.Current(1)); err != nil {
			frame.Release()
			return err
		}
	}
	pts := avutil.RescaleTime(s.PTS, s.TimeBase, out.TimeBase)
	result, err := s.convert(frame)
	if err != nil {
		return err
	}
	result.PTS = pts
	return out.Push(result)
}

// examine gets the size of the reference.
//
// Parameters:
//   - frame: the frame of the second input, or nil.
func (s *scale) examine(frame *avutil.Frame) error {
	if frame == nil {
		return nil
	}
	link := s.context.Inputs[1]
	if changed(link, frame) {
		update(link, frame)
		if err := s.scaler.ConfigureOutput(s.context.Outputs[0]); err != nil {
			return err
		}
	}
	if s.eachFrame {
		s.setFrame(link, frame, "ref_")
	}
	return nil
}

// scaleToReference changes the size of its first input to agree with its second input. It also sends the second input
// to its second output.
type scaleToReference struct{ *scaler }

// newScaleToReference makes the filter scale2ref.
func newScaleToReference(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	s, err := newScaler(c, o, 1)
	return scaleToReference{s}, err
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s scaleToReference) ConfigureOutput(out *avfilter.Link) error {
	if out == s.context.Outputs[0] {
		return s.scaler.ConfigureOutput(out)
	}
	in := s.context.Inputs[1]
	out.Width, out.Height, out.SampleAspect = in.Width, in.Height, in.SampleAspect
	out.TimeBase, out.FrameRate = in.TimeBase, in.FrameRate
	out.Color.Space, out.Color.Range = in.Color.Space, in.Color.Range
	return nil
}

// RequestFrame implements [avfilter.Requester].
func (s scaleToReference) RequestFrame(out *avfilter.Link) error {
	if out == s.context.Outputs[0] {
		return s.context.Inputs[0].RequestFrame()
	}
	return s.context.Inputs[1].RequestFrame()
}

// FilterFrame implements [avfilter.FrameFilter].
func (s scaleToReference) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if in == s.context.Inputs[0] {
		result, err := s.convert(frame)
		if err != nil {
			return err
		}
		return s.context.Outputs[0].Push(result)
	}
	out := s.context.Outputs[1]
	if changed(in, frame) {
		update(in, frame)
		if err := s.ConfigureOutput(out); err != nil {
			return err
		}
	}
	if s.eachFrame {
		s.setFrame(in, frame, "")
	}
	return out.Push(frame)
}
