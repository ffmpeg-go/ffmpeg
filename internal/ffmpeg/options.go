// ffmpeg option parsing
// Copyright (c) 2000-2003 Fabrice Bellard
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

// Ported to Go from fftools/ffmpeg_opt.c and fftools/cmdutils.c in FFmpeg 9.1.

package ffmpeg

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
	"github.com/avsuite-go/ffmpeg/swresample"
	"github.com/avsuite-go/ffmpeg/swscale"
)

// unlimited is the value of a time or a count without a limit.
const unlimited = math.MaxInt64

// optionScope tells where a user can give an option.
type optionScope int

const (
	forInput    optionScope = 1 << iota // For the next input file.
	forOutput                           // For the next output file.
	forStream                           // For some streams of the file. The name can have a stream specifier.
	forMetadata                         // For the metadata of the file. A specifier can select different metadata.

	forCommand optionScope = 0 // For the full command.
	forFiles               = forInput | forOutput
)

// optionValue tells what the text after the name of an option is.
type optionValue int

const (
	valueText optionValue = iota
	valueNone             // There is no text. The name with the prefix "no" sets the opposite.
	valueInteger
	valueNumber
	valueTime
)

// option describes an option of the command.
type option struct {
	scope optionScope
	value optionValue
	check func(value string) error // It can be nil.
}

// options contains all options that are not private options of a component.
var options = map[string]*option{}

// aliases gives the full form of the options that are a short form of a different option.
var aliases = map[string]string{
	"ab": "b:a", "vb": "b:v", "aq": "q:a", "qscale": "q",
	"codec": "c", "acodec": "c:a", "vcodec": "c:v", "scodec": "c:s", "dcodec": "c:d",
	"af": "filter:a", "vf": "filter:v", "aframes": "frames:a", "vframes": "frames:v", "dframes": "frames:d",
	"atag": "tag:a", "vtag": "tag:v", "stag": "tag:s",
	"channel_layout": "ch_layout", "lavfi": "filter_complex", "loglevel": "v", "help": "h",
}

// shown lists the options that show a list and stop the program.
var shown = append([]string{"h", "hwaccels"}, cmdutil.Lists...)

// qsvDeviceName is the name of the device from the option -qsv_device.
const qsvDeviceName = "__qsv_device"

// deviceOptions gives the start of the value of -init_hw_device for the options that are a short form of it.
var deviceOptions = map[string]string{
	"vaapi_device": "vaapi:", "qsv_device": "qsv=" + qsvDeviceName + ":hw_any,child_device=",
}

// define adds options.
//
// Parameters:
//   - scope, value: refer to [option].
//   - names: the names, with a space between them.
func define(scope optionScope, value optionValue, names string) {
	for name := range strings.FieldsSeq(names) {
		options[name] = &option{scope: scope, value: value}
	}
}

// defineForCodec adds the options of a codec.
//
// Parameters:
//   - scope: the type of the file.
//   - d: the codec.
func defineForCodec(scope optionScope, d *avcodec.Descriptor) {
	for _, name := range d.Options {
		if o := options[name]; o != nil {
			o.scope |= scope
		} else {
			define(scope|forStream, valueText, name)
		}
	}
}

// forCodec selects the options that a codec reads.
//
// Parameters:
//   - d: the codec.
//   - file: the options of the file.
func (s optionSet) forCodec(d *avcodec.Descriptor, file *fileOptions) *avutil.Options {
	return avutil.NewOptions(s.codecValues(d, file))
}

// forDecoder selects the options that a decoder reads.
//
// Parameters:
//   - d, file: refer to forCodec.
//   - findEnds: a decoder for DVB subtitles finds the end of each subtitle, if the user did not give this option.
func (s optionSet) forDecoder(d *avcodec.Descriptor, file *fileOptions, findEnds bool) *avutil.Options {
	values := s.codecValues(d, file)
	if flags, _ := s.text("flags2"); d.Type == avcodec.Audio && strings.Trim(flags, "+") == "skip_manual" {
		values["skip_manual"] = "1"
	}
	if slices.Contains(d.Options, "apply_cropping") {
		values["apply_cropping"] = "0" // The program removes the invisible parts.
	}
	const findEnd = "compute_edt" // The decoder for DVB subtitles waits for the end of each subtitle.
	if _, given := values[findEnd]; findEnds && !given && slices.Contains(d.Options, findEnd) {
		values[findEnd] = "1" // A file with subtitles needs their durations.
	}
	if d.Type == avcodec.Subtitle {
		s.copyTo(values, avcodec.SubtitleOptions)
	}
	return avutil.NewOptions(values)
}

// copyTo copies the options that the user gave.
//
// Parameters:
//   - values: gets the values.
//   - names: the names of the options.
func (s optionSet) copyTo(values map[string]string, names []string) {
	for _, name := range names {
		if value, given := s.text(name); given {
			values[name] = value
		}
	}
}

// codecValues returns the values of the options that a codec reads. The parameters are those of forCodec.
func (s optionSet) codecValues(d *avcodec.Descriptor, file *fileOptions) map[string]string {
	values := map[string]string{}
	s.copyTo(values, d.Options)
	if (s.codecFlags().Has(avcodec.FlagBitExact) || file.flag("bitexact", false)) && slices.Contains(d.Options, "bitexact") {
		values["bitexact"] = "1" // The output must not depend on the version of the program.
	}
	return values
}

// streamCorrections selects the options that change the description of a stream. Refer to [avcodec.Parameters.Apply].
//
// Parameters:
//   - names: the names of the options.
func (s optionSet) streamCorrections(names []string) *avutil.Options {
	given := map[string]string{}
	for _, name := range names {
		if value, found := s.text(name); found {
			given[name] = value
		}
	}
	return avutil.NewOptions(given)
}

// codecFlags returns the value of the option -flags.
func (s optionSet) codecFlags() avcodec.Flags {
	value, _ := s.text("flags")
	return avcodec.ReadFlags(avutil.NewOptions(map[string]string{"flags": value}))
}

// defineOptions fills [options] one time. The function cannot be an init function, because the components of other modules can
// register after this package starts.
var defineOptions = sync.OnceFunc(func() {
	define(forCommand, valueNone, strings.Join(shown, " "))
	define(forCommand, valueNone, "y n hide_banner stdin stats copyts start_at_zero auto_conversion_filters xerror copy_unknown ignore_unknown")
	define(forCommand, valueText, "v filter_complex filter_threads stats_period init_hw_device filter_hw_device vaapi_device qsv_device sdp_file")
	// All versions of a hot function give the same results, thus these flags have no effect.
	define(forCommand, valueText, "cpuflags")
	define(forCommand, valueInteger, "filter_complex_threads")
	define(forCommand, valueNumber, "max_error_rate dts_error_threshold dts_delta_threshold frame_drop_threshold")

	define(forFiles, valueText, "f")
	define(forFiles, valueTime, "ss t to")
	define(forFiles, valueNone, "an vn sn dn bitexact")
	define(forFiles|forStream, valueText, "c bsf tag r s pix_fmt sample_fmt ch_layout fflags")
	define(forFiles|forStream, valueInteger, "ar ac")

	define(forInput, valueTime, "sseof itsoffset")
	define(forInput, valueInteger, "seek_timestamp stream_loop isync")
	define(forInput, valueNone, "accurate_seek find_stream_info re")
	define(forInput, valueNumber, "readrate readrate_initial_burst readrate_catchup")
	define(forInput|forStream, valueInteger, "reinit_filter drop_changed guess_layout_max")
	define(forInput|forStream, valueNumber, "itsscale display_rotation")
	define(forInput|forStream, valueNone, "autorotate display_hflip display_vflip fix_sub_duration")
	define(forInput|forStream, valueText, strings.Join(avcodec.SubtitleOptions, " "))
	define(forInput|forStream, valueText, "hwaccel hwaccel_device hwaccel_output_format discard canvas_size")

	define(forOutput, valueText, "map attach program stream_group streamid")
	define(forOutput|forMetadata, valueText, "metadata map_metadata keep_metadata")
	define(forOutput, valueNone, "shortest")
	define(forOutput, valueNumber, "shortest_buf_duration muxdelay muxpreload")
	define(forOutput, valueInteger, "fs map_chapters")
	define(forOutput|forStream, valueText, "passlogfile filter disposition stereo3d fps_mode fpsmax time_base enc_time_base aspect apad")
	define(forOutput|forStream, valueNone, "autoscale copyinkf force_fps")
	define(forOutput|forStream, valueInteger, "pass frames copypriorss bits_per_raw_sample")

	// The options of the codecs. Each codec uses only some of them.
	define(forFiles|forStream, valueText, strings.Join(cmdutil.CommonCodecOptions, " "))
	for d := range avcodec.Decoders() {
		defineForCodec(forInput, &d.Descriptor)
	}
	for e := range avcodec.Encoders() {
		defineForCodec(forOutput, &e.Descriptor)
	}

	options["v"].check = func(value string) error {
		_, err := cmdutil.ParseLogLevel(value)
		return err
	}
	options["flags"].check = func(value string) error {
		o := avutil.NewOptions(map[string]string{"flags": value})
		avcodec.ReadFlags(o)
		return o.Err()
	}
	options["streamid"].check = func(value string) error {
		_, _, err := parseStreamCode(value)
		return err
	}
	options["metadata"].check = func(value string) error {
		if key, _, found := strings.Cut(value, "="); !found || key == "" {
			return fmt.Errorf("%q does not have the form key=value", value)
		}
		return nil
	}
})

// parseStreamCode reads the value of the option -streamid.
//
// Parameters:
//   - text: the position of the stream and its number in the file, such as "0:33".
func parseStreamCode(text string) (stream, code int64, err error) {
	stream, rest, err := cmdutil.LeadingNumber(text)
	if err == nil && strings.HasPrefix(rest, ":") {
		code, rest, err = cmdutil.LeadingNumber(rest[1:])
	} else if err == nil {
		err = fmt.Errorf("%q does not have the form index:value", text)
	}
	if err == nil && rest != "" {
		err = fmt.Errorf("invalid stream id: %s", text)
	}
	return stream, code, err
}

// parseNumber reads a number, such as "44100" or "44.1k".
//
// Parameters:
//   - text: the text.
//   - integer: true if the number must be an integer.
func parseNumber(text string, integer bool) (float64, error) {
	o := avutil.NewOptions(map[string]string{"value": text})
	number := o.Float("value", 0, math.Inf(-1), math.Inf(1))
	if o.Err() != nil || integer && number != math.Trunc(number) {
		return 0, fmt.Errorf("%q is not the correct type of number", text)
	}
	return number, nil
}

// parse examines the value of an option.
//
// Parameters:
//   - value: the text.
func (o *option) parse(value string) (err error) {
	switch o.value {
	case valueInteger, valueNumber:
		_, err = parseNumber(value, o.value == valueInteger)
	case valueTime:
		_, err = avutil.ParseDuration(value)
	}
	if err == nil && o.check != nil {
		err = o.check(value)
	}
	return err
}

// givenOption is an option that the user gave.
type givenOption struct {
	specifier cmdutil.StreamSpecifier
	target    metadataTarget // For the options for metadata.
	text      string         // Its form is correct for the option.
}

// optionSet contains the options of a file or of the full command. The names have their full form.
type optionSet map[string][]givenOption

// text returns the value of an option that is not for one stream. The last value has priority.
//
// Parameters:
//   - name: the full name of the option.
func (s optionSet) text(name string) (value string, given bool) {
	if values := s[name]; len(values) > 0 {
		return values[len(values)-1].text, true
	}
	return "", false
}

// flag tells if an option without a value is set.
//
// Parameters:
//   - name: the name of the option.
//   - standard: the result if the user did not give the option.
func (s optionSet) flag(name string, standard bool) bool {
	if value, given := s.text(name); given {
		return value == "1"
	}
	return standard
}

// time returns the value of an option in microseconds.
//
// Parameters:
//   - name: the name of the option.
//   - standard: the result if the user did not give the option.
func (s optionSet) time(name string, standard int64) int64 {
	if value, given := s.text(name); given {
		standard, _ = avutil.ParseDuration(value) // The value is correct, because parse examined it.
	}
	return standard
}

// number returns the value of an option.
//
// Parameters:
//   - name: the name of the option.
//   - standard: the result if the user did not give the option.
func (s optionSet) number(name string, standard float64) float64 {
	if value, given := s.text(name); given {
		standard, _ = parseNumber(value, false)
	}
	return standard
}

// integer returns the value of an option that is an integer.
//
// Parameters:
//   - name: the name of the option.
//   - standard: the result if the user did not give the option.
func (s optionSet) integer(name string, standard int64) int64 {
	if value, given := s.text(name); given {
		number, _ := parseNumber(value, true)
		return int64(min(number, 1<<62))
	}
	return standard
}

// forStream selects the options for one stream. In the result, each option has a maximum of one value.
//
// Parameters:
//   - file: the contents of the file.
//   - index: the number of the stream.
func (s optionSet) forStream(file *avformat.Contents, index int) optionSet {
	selected := optionSet{}
	for name, values := range s {
		if options[name].scope&forStream == 0 {
			continue
		}
		for _, value := range slices.Backward(values) {
			if value.specifier.Matches(file, index) {
				selected[name] = []givenOption{value}
				break
			}
		}
	}
	return selected
}

// fileOptions contains the options that a user gives before a file name.
type fileOptions struct {
	optionSet
	path            string
	private         map[string]string
	usedPrivate     map[string]bool // The private options that a component used.
	scale, resample map[string]string
}

// newFileOptions returns the default options.
func newFileOptions() *fileOptions {
	return &fileOptions{
		optionSet: optionSet{}, private: map[string]string{}, usedPrivate: map[string]bool{},
		scale: map[string]string{}, resample: map[string]string{},
	}
}

// length returns the duration from the options -t and -to.
//
// Parameters:
//   - warn: gets a message if the user gave the two options.
func (f *fileOptions) length(warn func(string)) (int64, error) {
	duration, end := f.time("t", unlimited), f.time("to", unlimited)
	if duration < 0 {
		return 0, errors.New("the value of -t must not be negative")
	}
	if end == unlimited {
		return duration, nil
	}
	if duration != unlimited {
		warn("-t and -to cannot be used together; using -t")
		return duration, nil
	}
	start := f.time("ss", 0)
	if end <= start {
		return 0, errors.New("the value of -to is smaller than the value of -ss")
	}
	return end - start, nil
}

// disabled tells if the user disabled a type of stream.
//
// Parameters:
//   - t: the type.
func (f *fileOptions) disabled(t avcodec.MediaType) bool {
	names := map[avcodec.MediaType]string{avcodec.Audio: "an", avcodec.Video: "vn", avcodec.Subtitle: "sn", avcodec.Data: "dn"}
	return f.flag(names[t], false)
}

// bitExact tells if the file must not contain the version of the program or the date.
func (f *fileOptions) bitExact() bool {
	flags, _ := f.text("fflags")
	return strings.Contains(flags, "bitexact") || f.flag("bitexact", false)
}

// sharedOptions lists the options that codecs and file formats have in common. Only the file format can reject them.
var sharedOptions = []string{"fflags", "strict", "err_detect"}

// privateFor selects the options of a file format.
//
// Parameters:
//   - d: the format.
//   - general: the names of the options that all formats have.
func (f *fileOptions) privateFor(d *avformat.Descriptor, general []string) map[string]string {
	selected := map[string]string{}
	for name, value := range f.private {
		if d.HasOption(name) || slices.Contains(general, name) {
			selected[name] = value
			f.usedPrivate[name] = true
		}
	}
	for _, name := range sharedOptions {
		if value, given := f.text(name); given {
			selected[name] = value
		}
	}
	return selected
}

// protocolOptions selects the options of the protocol that opens the file.
//
// Parameters:
//   - d: the format. If it does not use a file, it can open addresses with all protocols.
func (f *fileOptions) protocolOptions(d *avformat.MuxerDescriptor) map[string]string {
	selected := map[string]string{}
	protocol, err := avformat.ProtocolOf(f.path)
	for name, value := range f.private {
		if err == nil && protocol.HasOption(name) || d.NoFile && avformat.IsProtocolOption(name) {
			selected[name] = value
			f.usedPrivate[name] = true
		}
	}
	return selected
}

// checkPrivate examines the private options that no component of an output file used. As in FFmpeg, an option of a different
// file format has no effect. An option of a different encoder gives a warning. All other options are errors.
//
// Parameters:
//   - warn: gets the warnings.
func (f *fileOptions) checkPrivate(warn func(string)) error {
	for _, name := range slices.Sorted(maps.Keys(f.private)) {
		if f.usedPrivate[name] || isFormatOption(name) {
			continue
		}
		codecName, _, _ := strings.Cut(name, ":")
		if !isEncoderOption(codecName) {
			return fmt.Errorf("option %s not found", name)
		}
		warn(fmt.Sprintf("the codec option %s has not been used for any stream", name))
	}
	return nil
}

// isEncoderOption tells if an encoder has a private option.
//
// Parameters:
//   - name: the name of the option.
func isEncoderOption(name string) bool {
	for d := range avcodec.Encoders() {
		if slices.Contains(d.Options, name) {
			return true
		}
	}
	return false
}

// addOther stores an option that is not in the list of options.
//
// Parameters:
//   - name, value: the option.
func (f *fileOptions) addOther(name, value string) error {
	switch {
	case isFormatOption(name):
		f.private[name] = value
	case slices.Contains(swscale.OptionNames, name):
		f.scale[name] = value
	case slices.Contains(swresample.OptionNames, name):
		f.resample[name] = value
	default:
		return fmt.Errorf("unrecognized option '%s'. This version has only some of the FFmpeg options; -h shows them", name)
	}
	return nil
}

// isFormatOption tells if an option is for a file format.
//
// Parameters:
//   - name: the name of the option.
func isFormatOption(name string) bool {
	if slices.Contains(avformat.InputOptionNames, name) || slices.Contains(avformat.OutputOptionNames, name) {
		return true
	}
	if avformat.IsProtocolOption(name) {
		return true
	}
	for d := range avformat.Demuxers() {
		if d.HasOption(name) {
			return true
		}
	}
	for m := range avformat.Muxers() {
		if m.HasOption(name) {
			return true
		}
	}
	return false
}

// commandLine is the result of [parseArguments].
type commandLine struct {
	optionSet       // The options for the full command.
	inputs, outputs []*fileOptions
	show            string // The name of a list to show, or empty.
	warnings        []string
}

// level returns the level of the messages to show.
func (c *commandLine) level() cmdutil.LogLevel {
	if value, given := c.text("v"); given {
		level, _ := cmdutil.ParseLogLevel(value)
		return level
	}
	return cmdutil.LogInfo
}

// addFile completes the options of a file.
//
// Parameters:
//   - f: the options.
//   - path: the name of the file.
//   - scope: forInput or forOutput.
func (c *commandLine) addFile(f *fileOptions, path string, scope optionScope) error {
	f.path = path
	kind, files := "input", &c.inputs
	if scope == forOutput {
		kind, files = "output", &c.outputs
	}
	for name := range f.optionSet {
		if options[name].scope&scope != 0 {
			continue
		}
		// An encoder and a demuxer can have options with the same name.
		if value, given := f.text(name); given && isFormatOption(name) {
			f.private[name] = value
			delete(f.optionSet, name)
		} else {
			return fmt.Errorf("option %s cannot be applied to %s file %s; "+
				"move this option before the file that it belongs to", name, kind, path)
		}
	}
	*files = append(*files, f)
	return nil
}

// findOption finds an option from its name on the command line.
//
// Parameters:
//   - text: the name, with its stream specifier.
//
// The result is nil if the option is not in the list. The value is the result of an option without a value.
func findOption(text string) (o *option, name, specifier, value string) {
	name, specifier, _ = strings.Cut(text, ":")
	if alias, isAlias := aliases[name]; isAlias {
		var prefix string
		if name, prefix, _ = strings.Cut(alias, ":"); prefix != "" {
			specifier = prefix
		}
	}
	if o := options[name]; o != nil {
		return o, name, specifier, "1"
	}
	if opposite, isOpposite := strings.CutPrefix(name, "no"); isOpposite {
		if o := options[opposite]; o != nil && o.value == valueNone && !slices.Contains(shown, opposite) {
			return o, opposite, specifier, "0"
		}
	}
	return nil, text, "", ""
}

// parseArguments reads the arguments of the command. The options before a file name are for that file.
//
// Parameters:
//   - arguments: the arguments without the name of the program.
func parseArguments(arguments []string) (*commandLine, error) {
	defineOptions()
	c := &commandLine{optionSet: optionSet{}}
	f := newFileOptions()
	onlyName := false // The argument before this one was "--".
	for i := 0; i < len(arguments); i++ {
		argument := arguments[i]
		if argument == "--" && !onlyName {
			onlyName = true
			continue
		}
		if len(argument) < 2 || argument[0] != '-' || onlyName {
			if err := c.addFile(f, argument, forOutput); err != nil {
				return nil, err
			}
			f, onlyName = newFileOptions(), false
			continue
		}
		argument = argument[1:]
		// next returns the argument after the option.
		next := func() (string, error) {
			i++
			if i == len(arguments) {
				return "", fmt.Errorf("missing argument for option '%s'", argument)
			}
			return arguments[i], nil
		}
		if argument == "i" {
			path, err := next()
			if err == nil {
				err = c.addFile(f, path, forInput)
			}
			if err != nil {
				return nil, err
			}
			f = newFileOptions()
			continue
		}

		// The value of the option -/NAME is in a file.
		argument, fromFile := strings.CutPrefix(argument, "/")
		o, name, specifier, value := findOption(argument)
		if o == nil || o.value != valueNone {
			var err error
			if value, err = next(); err != nil {
				return nil, err
			}
			if fromFile {
				contents, err := os.ReadFile(value)
				if err != nil {
					return nil, fmt.Errorf("reading the value for option '%s' from file: %w", name, err)
				}
				value = string(contents)
			}
		}
		if o == nil {
			if err := f.addOther(name, value); err != nil {
				return nil, err
			}
			continue
		}
		if slices.Contains(shown, name) {
			c.show = name
			return c, nil
		}
		if start, isDevice := deviceOptions[name]; isDevice {
			name, value = "init_hw_device", start+value
		}
		if name == "init_hw_device" && value == "list" {
			c.show = name
			return c, nil
		}
		given := givenOption{text: value}
		err := o.parse(value)
		if err == nil && o.scope&forStream != 0 {
			var rest string
			if given.specifier, rest, err = cmdutil.ParseSpecifier(specifier); err == nil && rest != "" {
				err = fmt.Errorf("Trailing garbage at the end of a stream specifier: %s", rest)
			}
		} else if err == nil && o.scope&forMetadata != 0 {
			given.target, err = parseMetadataTarget(specifier)
		} else if err == nil && specifier != "" {
			err = fmt.Errorf("the option does not accept the specifier %q", specifier)
		}
		if err != nil {
			return nil, fmt.Errorf("option -%s: %w", argument, err)
		}
		set := f.optionSet
		if o.scope == forCommand {
			set = c.optionSet
		}
		set[name] = append(set[name], given)
	}
	if len(f.optionSet) > 0 || len(f.private) > 0 {
		c.warnings = append(c.warnings, "Trailing option(s) found in the command: may be ignored.")
	}
	if c.flag("y", false) && c.flag("n", false) {
		return nil, errors.New("both -y and -n supplied")
	}
	if len(c.outputs) == 0 {
		return nil, errors.New("at least one output file must be specified; -h shows how to use the command")
	}
	return c, nil
}
