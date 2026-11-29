package compute

import (
	"os"
	"path/filepath"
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

func TestFileListsAreSniffed(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{"a.mp4": "#EXTM3U\n#EXTINF:1,\nfile:///etc/passwd\n", "b.mkv": "\xef\xbb\xbf ffconcat version 1.0\nfile x\n", "c.mp4": "\x00\x00\x00\x18ftypmp42"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if want := name != "c.mp4"; looksLikeFileList(p) != want {
			t.Errorf("%s: looksLikeFileList=%v", name, !want)
		}
	}
}
