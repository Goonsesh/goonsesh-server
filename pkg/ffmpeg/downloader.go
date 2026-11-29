package ffmpeg

import (
	"runtime"
)

func GetFFmpegURL() []string {
	var urls []string
	switch runtime.GOOS {
	case "darwin":
		// goonsesh: evermeet.cx, Stash's source, answers 410 Gone since 2026-11. The same fixed
		// release scripts/goonsesh/fetch-ffmpeg.sh puts inside the app.
		base := "https://ffmpeg.martin-riedl.de/download/macos/arm64/1795207104_9.1"
		if runtime.GOARCH == "amd64" {
			base = "https://ffmpeg.martin-riedl.de/download/macos/amd64/1795212433_9.1"
		}
		urls = []string{base + "/ffmpeg.zip", base + "/ffprobe.zip"}
	case "linux":
		switch runtime.GOARCH {
		case "amd64":
			urls = []string{"https://github.com/ffbinaries/ffbinaries-prebuilt/releases/download/v6.1/ffmpeg-6.1-linux-64.zip", "https://github.com/ffbinaries/ffbinaries-prebuilt/releases/download/v6.1/ffprobe-6.1-linux-64.zip"}
		case "arm":
			urls = []string{"https://github.com/ffbinaries/ffbinaries-prebuilt/releases/download/v6.1/ffmpeg-6.1-linux-armhf-32.zip", "https://github.com/ffbinaries/ffbinaries-prebuilt/releases/download/v6.1/ffprobe-6.1-linux-armhf-32.zip"}
		case "arm64":
			urls = []string{"https://github.com/ffbinaries/ffbinaries-prebuilt/releases/download/v6.1/ffmpeg-6.1-linux-arm-64.zip", "https://github.com/ffbinaries/ffbinaries-prebuilt/releases/download/v6.1/ffprobe-6.1-linux-arm-64.zip"}
		}
	case "windows":
		urls = []string{"https://www.gyan.dev/ffmpeg/builds/ffmpeg-release-essentials.zip"}
	default:
		urls = []string{""}
	}
	return urls
}

func getFFMpegFilename() string {
	if runtime.GOOS == "windows" {
		return "ffmpeg.exe"
	}
	return "ffmpeg"
}

func getFFProbeFilename() string {
	if runtime.GOOS == "windows" {
		return "ffprobe.exe"
	}
	return "ffprobe"
}
