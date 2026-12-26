module github.com/ffmpeg-go/ffmpeg/sox/dolby

go 1.27.0

require (
	github.com/ffmpeg-go/ffmpeg v0.0.0
	github.com/ffmpeg-go/ffmpeg/sox v0.0.0
)

replace (
	github.com/ffmpeg-go/ffmpeg => ../../
	github.com/ffmpeg-go/ffmpeg/sox => ../
)
