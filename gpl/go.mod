module github.com/ffmpeg-go/ffmpeg/gpl

go 1.27.0

require (
	github.com/ffmpeg-go/ffmpeg v0.0.0
	github.com/ffmpeg-go/ffmpeg/x264 v0.0.0
)

replace (
	github.com/ffmpeg-go/ffmpeg => ../
	github.com/ffmpeg-go/ffmpeg/x264 => ../x264
)
