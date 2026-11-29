package compute

import (
	"strings"
	"testing"
)

func TestUntrustedInputsAreLimited(t *testing.T) {
	for f, refuse := range map[string]bool{
		"hls": true, "concat": true, "mov,mp4,m4a,3gp,3g2,mj2": false, "image2": false, "matroska,webm": false, "dash": true,
	} {
		if refuseInputFormat(f) != refuse {
			t.Errorf("%s: refuse=%v", f, !refuse)
		}
	}
	args, _ := BuildFFmpegArgs("/tmp/in.mkv", "/tmp/out.mp4", "mp4", "", nil, 0)
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "-protocol_whitelist file -i file:/tmp/in.mkv") {
		t.Fatalf("ffmpeg input isn't restricted to local files: %s", joined)
	}
}
