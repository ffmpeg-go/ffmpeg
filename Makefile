# GOEXPERIMENT=simd enables Go's vector package. Without it, the port uses plain Go code.
export GOEXPERIMENT ?= simd
export CGO_ENABLED ?= 0
# "make ASM=1" adds the assembly code.
ifeq ($(ASM),1)
export GOFLAGS += -tags=ffasm
endif

MODULES   := $(shell go list -m -f '{{.Dir}}/...')
REFERENCE := $(CURDIR)/.reference
SOX       := $(CURDIR)/.reference-sox
X264      := $(CURDIR)/.reference-x264

.PHONY: build test test-reference test-sox test-x264 bench reference sox-reference x264-reference parity

build:
	go build $(MODULES)

test:
	go vet $(MODULES)
	go test $(MODULES)

# Compare the port with the C version of FFmpeg.
test-reference: reference
	FFMPEG_REFERENCE=$(REFERENCE)/bin/ffmpeg go test $(MODULES)

# Compare the effects with the C version of SoX.
test-sox: sox-reference
	SOX_REFERENCE=$(SOX)/bin/sox_ng go test ./sox/... ./sox/dolby/...

# Compare the encoder with the C version of x264.
test-x264: x264-reference
	X264_REFERENCE=$(X264)/bin/ffmpeg go test ./x264/...

bench:
	go test -run '^$$' -bench . $(MODULES)

# Build the C version of FFmpeg. This occurs only one time.
reference:
	scripts/build-reference.sh $(REFERENCE)

# Build the C version of SoX. This occurs only one time.
sox-reference:
	scripts/build-sox-reference.sh $(SOX)

# Build the C version of FFmpeg with x264. This occurs only one time.
x264-reference:
	scripts/build-x264-reference.sh $(X264)

# Check parity/components.csv and show the parity report.
parity:
	go run ./tools/cmd/parity check
	go run ./tools/cmd/parity summary
