module github.com/avsuite-go/ffmpeg/sox/dolby

go 1.27.0

require (
	github.com/avsuite-go/ffmpeg v0.0.0
	github.com/avsuite-go/ffmpeg/sox v0.0.0
)

replace (
	github.com/avsuite-go/ffmpeg => ../../
	github.com/avsuite-go/ffmpeg/sox => ../
)
