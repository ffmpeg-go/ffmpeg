// The devices of the ffmpeg command, and the selection of a device for a decoder.
// Copyright (c) the FFmpeg developers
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

// Ported to Go from fftools/ffmpeg_hw.c and ffmpeg_dec.c in FFmpeg 9.1.

package ffmpeg

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
)

// namedDevice is a device with the name that the options use.
type namedDevice struct {
	*avutil.Device
	name string
}

// deviceSet contains the devices of the command.
type deviceSet struct {
	log       *cmdutil.Logger
	all       []*namedDevice
	forGraphs *namedDevice // The device for the filters. It is nil if there are no devices.
}

// open connects to the devices that the user gave.
//
// Parameters:
//   - o: the options of the command.
func (d *deviceSet) open(o optionSet) error {
	for _, given := range o["init_hw_device"] {
		if err := d.parse(given.text); err != nil {
			return fmt.Errorf("invalid device specification %q: %w", given.text, err)
		}
	}
	switch selected := o["filter_hw_device"]; {
	case len(selected) > 1:
		return errors.New("only one filter device can be used")
	case len(selected) == 1:
		if d.forGraphs = d.byName(selected[0].text); d.forGraphs == nil {
			return fmt.Errorf("invalid filter device %s", selected[0].text)
		}
	}
	return nil
}

// close releases the devices.
func (d *deviceSet) close() {
	for _, device := range d.all {
		device.Release()
	}
	d.all, d.forGraphs = nil, nil
}

// byName returns the device with a name, or nil.
//
// Parameters:
//   - name: the name.
func (d *deviceSet) byName(name string) *namedDevice {
	if i := slices.IndexFunc(d.all, func(n *namedDevice) bool { return n.name == name }); i >= 0 {
		return d.all[i]
	}
	return nil
}

// byType returns the only device of a type. The result is nil if there is no device or more than one device.
//
// Parameters:
//   - name: the name of the type.
func (d *deviceSet) byType(name string) *namedDevice {
	var found *namedDevice
	for _, device := range d.all {
		if device.Type.Name == name {
			if found != nil {
				return nil
			}
			found = device
		}
	}
	return found
}

// parse makes a device from one of the texts "TYPE[=NAME][:DEVICE][,KEY=VALUE...]" and "TYPE[=NAME]@SOURCE".
//
// Parameters:
//   - text: the text.
func (d *deviceSet) parse(text string) error {
	// until splits the text before one of some characters.
	until := func(characters string) (part string) {
		end := strings.IndexAny(text, characters)
		if end < 0 {
			end = len(text)
		}
		part, text = text[:end], text[end:]
		return part
	}
	kind, err := avutil.DeviceTypeByName(until(":=@"))
	if err != nil {
		return err
	}
	name := ""
	if strings.HasPrefix(text, "=") {
		text = text[1:]
		if name = until(":@,"); d.byName(name) != nil {
			return errors.New("named device already exists")
		}
	}
	if source, derived := strings.CutPrefix(text, "@"); derived {
		origin := d.byName(source)
		if origin == nil {
			return errors.New("invalid source device name")
		}
		device, err := origin.Derive(kind)
		if err == nil {
			d.add(name, device)
		}
		return err
	}
	path := strings.TrimPrefix(until(","), ":")
	options := map[string]string{}
	for item := range strings.SplitSeq(strings.TrimPrefix(text, ","), ",") {
		key, value, found := strings.Cut(item, "=")
		if item != "" && (!found || key == "") {
			return fmt.Errorf("failed to parse options: %q does not have the form key=value", item)
		}
		if found {
			options[key] = value
		}
	}
	_, err = d.connect(kind, name, path, options)
	return err
}

// connect opens a device and adds it to the set.
//
// Parameters:
//   - kind: the type.
//   - name: the name for the options, or empty for an automatic name.
//   - path: the name of the device for the type, or empty.
//   - options: the options for the type.
func (d *deviceSet) connect(kind *avutil.DeviceType, name, path string, options map[string]string) (*namedDevice, error) {
	device, err := kind.OpenDevice(path, options)
	if err != nil {
		return nil, err
	}
	return d.add(name, device), nil
}

// add puts a device in the set.
//
// Parameters:
//   - name: the name for the options, or empty for an automatic name.
//   - device: the device. It then belongs to the set.
func (d *deviceSet) add(name string, device *avutil.Device) *namedDevice {
	for i := 0; name == ""; i++ {
		if automatic := fmt.Sprintf("%s%d", device.Type.Name, i); d.byName(automatic) == nil {
			name = automatic
		}
	}
	d.all = append(d.all, &namedDevice{device, name})
	return d.all[len(d.all)-1]
}

// graphDevice returns the device for the filters, or nil. If the user did not select one, it is the last device.
func (d *deviceSet) graphDevice() *avutil.Device {
	if d.forGraphs == nil {
		if len(d.all) == 0 {
			return nil
		}
		d.forGraphs = d.all[len(d.all)-1]
		if len(d.all) > 1 {
			d.log.Print(cmdutil.LogWarning, "There are %d hardware devices. The filters use the device %s of type %s. "+
				"Use the option -filter_hw_device to select a different device.", len(d.all), d.forGraphs.name, d.forGraphs.Type.Name)
		}
	}
	return d.forGraphs.Device
}

// forCodec returns a device of the set that a codec can use, or nil.
//
// Parameters:
//   - codec: the codec.
func (d *deviceSet) forCodec(codec *avcodec.Descriptor) *avutil.Device {
	for _, support := range codec.Devices {
		if device := d.byType(support.Type); device != nil {
			return device.Device
		}
	}
	return nil
}

// showDeviceTypes writes the types of devices to the output.
//
// Parameters:
//   - w: the output.
//   - title: the first line.
func showDeviceTypes(w io.Writer, title string) {
	fmt.Fprintf(w, "%s:\n", title)
	for t := range avutil.DeviceTypes() {
		fmt.Fprintln(w, t.Name)
	}
	fmt.Fprintln(w)
}

// noAcceleration is the value of the option -hwaccel for a decoder in the program.
const noAcceleration = "none"

// acceleration contains the options for the device of a decoder.
type acceleration struct {
	method string             // The type of device, "auto" or noAcceleration.
	device string             // The name of the device, or empty.
	output avutil.PixelFormat // The format of the decoded frames. PixelNone means a format that is not in a device.
}

// parseAcceleration reads the options for the device of a decoder.
//
// Parameters:
//   - o: the options of the stream.
func parseAcceleration(o optionSet) (a acceleration, err error) {
	method, given := o.text("hwaccel")
	a.device, _ = o.text("hwaccel_device")
	if text, formatGiven := o.text("hwaccel_output_format"); formatGiven {
		if a.output, err = avutil.ParsePixelFormat(text); err != nil {
			return a, fmt.Errorf("unrecognised hwaccel output format: %s", text)
		}
	} else {
		// FFmpeg has these special cases for old programs.
		a.output = map[string]avutil.PixelFormat{
			"cuvid": avutil.PixelFormatCUDA, "qsv": avutil.PixelFormatQSV, "mediacodec": avutil.PixelFormatMEDIACODEC,
		}[method]
	}
	switch method {
	case "nvdec", "cuvid":
		method = "cuda"
	case "", noAcceleration:
		method = noAcceleration
	}
	if a.method = method; !given || method == noAcceleration || method == "auto" {
		return a, nil
	}
	if _, err = avutil.DeviceTypeByName(method); err != nil {
		var names []string
		for t := range avutil.DeviceTypes() {
			names = append(names, t.Name)
		}
		if names == nil {
			names = []string{noAcceleration}
		}
		return a, fmt.Errorf("hwaccel %s: %w; this program supports: %s", method, err, strings.Join(names, ", "))
	}
	return a, nil
}

// selectDevice finds the device for the decoder and the accelerator that uses it.
func (d *decoder) selectDevice() (err error) {
	if d.stream.Type != avcodec.Video {
		return nil
	}
	c := d.stream.file.conversion
	if d.acceleration, err = parseAcceleration(d.stream.options); err != nil {
		return err
	}
	a := &d.acceleration
	// The decoder can have a device itself. If it does not, a different decoder replaces it.
	choices := []*avcodec.DecoderDescriptor{d.descriptor}
	if len(d.descriptor.Devices) == 0 {
		choices = avcodec.AcceleratorsFor(d.descriptor.ID)
	} else if a.method == noAcceleration {
		d.device = c.devices.forCodec(&d.descriptor.Descriptor)
		return nil
	}
	switch a.method {
	case noAcceleration:
		return nil
	case "auto":
		d.device = c.automaticDevice(choices, a.device)
		if d.device == nil {
			if len(choices) > 0 {
				c.log.Print(cmdutil.LogInfo, "Auto hwaccel disabled: no device found.")
			}
			return nil
		}
	default:
		if d.device, err = c.requestedDevice(a.method, a.device); err != nil {
			return err
		}
	}
	if d.accelerator = a.choose(choices, d.device.Type.Name); d.accelerator == nil {
		c.log.Print(cmdutil.LogWarning, "Devices of type %s cannot decode %s. The decoder %s in this program does it.",
			d.device.Type.Name, d.descriptor.ID, d.descriptor.Name)
	} else if d.accelerator == d.descriptor {
		d.accelerator = nil
	}
	return nil
}

// requestedDevice returns the device that the user asked for. It opens the device if necessary.
//
// Parameters:
//   - method: the type of the device.
//   - name: the name of a device in the set, or the name of a new device for the type. It can be empty.
func (c *conversion) requestedDevice(method, name string) (*avutil.Device, error) {
	device := c.devices.byType(method)
	if name != "" {
		device = c.devices.byName(name)
	} else if device == nil && method == "qsv" {
		device = c.devices.byName(qsvDeviceName)
	}
	if device == nil {
		kind, err := avutil.DeviceTypeByName(method)
		if err == nil {
			device, err = c.devices.connect(kind, "", name, nil)
		}
		if err != nil {
			return nil, err
		}
	}
	if device.Type.Name != method {
		return nil, fmt.Errorf("device %s of type %s is not usable with hwaccel %s", device.name, device.Type.Name, method)
	}
	return device.Device, nil
}

// automaticDevice finds a device for one of some decoders. The result is nil if there is no device.
//
// Parameters:
//   - choices: the decoders, with the best one first.
//   - name: the name of a device in the set, or the name of a new device for the type. It can be empty.
func (c *conversion) automaticDevice(choices []*avcodec.DecoderDescriptor, name string) *avutil.Device {
	if name != "" {
		if device := c.devices.byName(name); device != nil {
			return device.Device
		}
	}
	for _, choice := range choices {
		if device := c.devices.forCodec(&choice.Descriptor); device != nil {
			return device
		}
	}
	for _, choice := range choices {
		for _, support := range choice.Devices {
			kind, err := avutil.DeviceTypeByName(support.Type)
			if err != nil {
				continue
			}
			if device, err := c.devices.connect(kind, "", name, nil); err == nil {
				c.log.Print(cmdutil.LogInfo, "Using auto hwaccel type %s with new device %s.", support.Type, device.name)
				return device.Device
			}
		}
	}
	return nil
}

// choose returns the first decoder for a type of device. A decoder for the output format has priority.
//
// Parameters:
//   - choices: the decoders.
//   - deviceType: the type of the device.
func (a *acceleration) choose(choices []*avcodec.DecoderDescriptor, deviceType string) *avcodec.DecoderDescriptor {
	for _, wanted := range []avutil.PixelFormat{a.output, avutil.PixelNone} {
		for _, choice := range choices {
			for _, support := range choice.Devices {
				if support.Type == deviceType && (wanted == avutil.PixelNone || support.Format == wanted) {
					return choice
				}
			}
		}
	}
	return nil
}

// retrieve copies a frame from the device, if the user did not ask for frames in the device.
//
// Parameters:
//   - frame: the frame. It belongs to the function.
func (d *decoder) retrieve(frame *avutil.Frame) (*avutil.Frame, error) {
	a := &d.acceleration
	if frame.Surface() == nil || a.method == noAcceleration || a.method == "" || frame.PixelFormat == a.output {
		return frame, nil
	}
	if a.output.Descriptor().Flags&avutil.PixelHardware != 0 {
		d.stream.file.conversion.log.Print(cmdutil.LogWarning, "Requested hwaccel output format '%s' not available, using '%s'",
			a.output, frame.PixelFormat)
		a.output = frame.PixelFormat
		return frame, nil
	}
	defer frame.Release()
	return frame.Download(a.output)
}

// stopAcceleration continues with the decoder in the program.
//
// Parameters:
//   - reason: the error from the accelerator.
func (d *decoder) stopAcceleration(reason error) {
	d.stream.file.conversion.log.Print(cmdutil.LogWarning, "The device cannot decode the stream: %v. The decoder %s in this program does it.",
		reason, d.descriptor.Name)
	d.accelerator = nil
}
