package mpegvideo

import (
	"fmt"
	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/internal/codectest"
	"testing"
)

func TestRandom(t *testing.T) {
	for seed := range uint64(100) {
		for i, id := range []avcodec.ID{avcodec.MPEG1Video, avcodec.MPEG2Video} {
			t.Run(fmt.Sprint(id, seed), func(t *testing.T) { codectest.CompareVideo(t, id, randomStream(seed, i == 1, 8)) })
		}
	}
}
