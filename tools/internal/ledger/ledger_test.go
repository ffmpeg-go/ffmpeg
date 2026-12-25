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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// writeFiles puts files in a new temporary directory and returns the directory.
//
// Parameters:
//   - files: the content of each file, by relative path.
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestImport reads a small copy of the FFmpeg build files and checks each rule that selects a module.
func TestImport(t *testing.T) {
	source := writeFiles(t, map[string]string{
		"config_components.h": "#define CONFIG_WAV_DEMUXER 1\n#define CONFIG_EQ_FILTER 0\n#define CONFIG_H264_QSV_DECODER 0\n" +
			"#define CONFIG_HTTPS_PROTOCOL 0\n#define CONFIG_LIBMP3LAME_ENCODER 0\n#define CONFIG_LIBX264_ENCODER 0\n" +
			"#define CONFIG_H264_NVDEC_HWACCEL 0\n#define CONFIG_AAC_DECODER 1\n",
		"configure": "EXTERNAL_LIBRARY_LIST=\"\n    gnutls\n    libmp3lame\n\"\nEXTERNAL_LIBRARY_GPL_LIST=\"\n    libx264\n\"\n" +
			"HWACCEL_LIBRARY_LIST=\"\n    libmfx\n\"\neq_filter_deps=\"gpl\"\nqsvdec_deps=\"libmfx\"\nh264_qsv_decoder_select=\"qsvdec\"\n" +
			"https_protocol_select=\"tls_protocol\"\ntls_protocol_deps_any=\"gnutls\"\nlibmp3lame_encoder_deps=\"libmp3lame\"\n" +
			"libx264_encoder_deps=\"libx264\"\n",
		"libavcodec/Makefile":     "include $(SRC_PATH)/libavcodec/aac/Makefile\n",
		"libavcodec/aac/Makefile": "OBJS-$(CONFIG_AAC_DECODER) += aac/aacdec.o \\\n    generated.o\n",
		"libavcodec/aac/aacdec.c": "",
		"libavdevice/Makefile":    "",
		"libavfilter/Makefile":    "",
		"libavformat/Makefile":    "OBJS-$(CONFIG_WAV_DEMUXER) += wavdec.o\n",
		"libavformat/wavdec.c":    "",
	})
	components, err := Import(source, filepath.Join(source, "config_components.h"))
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]Module{
		"decoder/aac": Core, "decoder/h264_qsv": GPU, "encoder/libmp3lame": Wrapper, "encoder/libx264": X264,
		"demuxer/wav": Core, "filter/eq": GPL, "protocol/https": Core, "hwaccel/h264_nvdec": GPU,
	}
	if len(components) != len(want) {
		t.Errorf("got %d components, want %d", len(components), len(want))
	}
	for _, c := range components {
		if c.Module != want[c.Key()] {
			t.Errorf("%s: module %q, want %q", c.Key(), c.Module, want[c.Key()])
		}
	}
	if got := components[0].UpstreamFiles; !slices.Equal(got, []string{"libavcodec/aac/aacdec.c"}) {
		t.Errorf("decoder/aac: files %q", got)
	}
}

// TestMerge checks that an import keeps the progress and does not lose a component that has progress.
func TestMerge(t *testing.T) {
	old := []Component{{Kind: "decoder", Name: "aac", Status: Done, GoPackage: "avcodec/aac"}}
	components := []Component{{Kind: "decoder", Name: "aac", Status: Todo}}
	if err := Merge(components, old); err != nil {
		t.Fatal(err)
	}
	if components[0].Status != Done || components[0].GoPackage != "avcodec/aac" {
		t.Errorf("Merge lost the progress: %+v", components[0])
	}
	if err := Merge(nil, old); err == nil {
		t.Error("Merge accepted the loss of a component that is done")
	}
}

// TestCheck checks that each type of error is found.
func TestCheck(t *testing.T) {
	root := writeFiles(t, map[string]string{"avcodec/aac/aac.go": "package aac\n"})
	good := []Component{
		{Kind: "decoder", Name: "aac", Module: Core, Status: Done, GoPackage: "avcodec/aac"},
		{Kind: "encoder", Name: "aac", Module: Core, Status: Todo},
	}
	if err := Check(good, root); err != nil {
		t.Errorf("a correct ledger gave an error: %v", err)
	}
	for message, change := range map[string]func([]Component){
		"not in order":       func(c []Component) { slices.Reverse(c) },
		"unknown kind":       func(c []Component) { c[0].Kind = "codec" },
		"unknown module":     func(c []Component) { c[0].Module = "other" },
		"unknown status":     func(c []Component) { c[0].Status = "finished" },
		"needs a go_package": func(c []Component) { c[0].GoPackage = "avcodec/missing" },
	} {
		bad := slices.Clone(good)
		change(bad)
		if err := Check(bad, root); err == nil || !strings.Contains(err.Error(), message) {
			t.Errorf("got error %v, want one that contains %q", err, message)
		}
	}
}
