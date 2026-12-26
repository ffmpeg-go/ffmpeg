# GOEXPERIMENT=simd enables Go's vector package. Without it, the port uses plain Go code.
export GOEXPERIMENT ?= simd
export CGO_ENABLED ?= 0

MODULES   := $(shell go list -m -f '{{.Dir}}/...')
REFERENCE := $(CURDIR)/.reference
SOX       := $(CURDIR)/.reference-sox

.PHONY: build test test-reference test-sox bench reference sox-reference parity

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

bench:
	go test -run '^$$' -bench . $(MODULES)

# Build the C version of FFmpeg. This occurs only one time.
reference:
	scripts/build-reference.sh $(REFERENCE)

# Build the C version of SoX. This occurs only one time.
sox-reference:
	scripts/build-sox-reference.sh $(SOX)

# Update the parity report after a change to parity/components.csv.
parity:
	go run ./tools/cmd/parity summary
	go run ./tools/cmd/parity check
