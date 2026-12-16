package piko

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/permissions"
)

func TestPlanVideoFrames(t *testing.T) {
	seconds := func(v float64) *float64 { return &v }
	cases := []struct {
		name     string
		args     readVideoArgs
		duration float64
		times    []float64
		note     string
	}{
		{name: "about one a second by default", duration: 5, times: []float64{0.5, 1.5, 2.5, 3.5, 4.5}},
		{name: "a long video spreads the default frames", duration: 120, times: []float64{5, 15, 25, 35, 45, 55, 65, 75, 85, 95, 105, 115}},
		{name: "a short video takes one", duration: 0.4, times: []float64{0.2}},
		{name: "a stretch at a rate", args: readVideoArgs{Start: seconds(4), End: seconds(5), FPS: seconds(4)}, duration: 10, times: []float64{4.125, 4.375, 4.625, 4.875}},
		{name: "an end past the video stops at it", args: readVideoArgs{Start: seconds(2), End: seconds(30)}, duration: 4, times: []float64{2.5, 3.5}, note: "The video ends at 0:04.0."},
		{name: "a negative start is the beginning", args: readVideoArgs{Start: seconds(-3), End: seconds(1)}, duration: 4, times: []float64{0.5}},
		{name: "a rate past the limit takes the limit", args: readVideoArgs{FPS: seconds(30)}, duration: 2, note: "That rate needs more than 20 frames"},
		{name: "a stretch past the end holds nothing", args: readVideoArgs{Start: seconds(9)}, duration: 4, note: "the stretch from 0:09.0 to 0:04.0 holds no frames"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, note := planVideoFrames(c.args, c.duration)
			if !strings.Contains(note, c.note) || (c.note == "") != (note == "") {
				t.Fatalf("note = %q, want it to say %q", note, c.note)
			}
			if c.times == nil {
				if strings.Contains(c.note, "holds no") && s.count != 0 {
					t.Fatalf("an empty stretch planned %d frames", s.count)
				}
				if strings.Contains(c.note, "more than") && len(s.times) != videoFramesMax {
					t.Fatalf("planned %d frames, want the limit %d", len(s.times), videoFramesMax)
				}
				return
			}
			if len(s.times) != len(c.times) {
				t.Fatalf("times = %v, want %v", s.times, c.times)
			}
			for i := range s.times {
				if math.Abs(s.times[i]-c.times[i]) > 1e-9 {
					t.Fatalf("times = %v, want %v", s.times, c.times)
				}
			}
		})
	}
}

func TestVideoClock(t *testing.T) {
	for seconds, want := range map[float64]string{0: "0:00.0", 4.25: "0:04.3", 61.5: "1:01.5", 3600: "1:00:00.0", 3725.4: "1:02:05.4"} {
		if got := videoClock(seconds); got != want {
			t.Errorf("videoClock(%v) = %q, want %q", seconds, got, want)
		}
	}
}

func TestParseVideoProbe(t *testing.T) {
	cases := []struct {
		name, out string
		want      videoProbe
		err       string
	}{
		{name: "a video with sound", out: `{"streams":[{"codec_type":"video","width":640,"height":360},{"codec_type":"audio"}],"format":{"duration":"5.000000"}}`,
			want: videoProbe{duration: 5, width: 640, height: 360, audio: true}},
		{name: "an upright phone video is stored sideways", out: `{"streams":[{"codec_type":"video","width":1920,"height":1080,"side_data_list":[{"rotation":-90}]}],"format":{"duration":"3"}}`,
			want: videoProbe{duration: 3, width: 1080, height: 1920}},
		{name: "upside down keeps its shape", out: `{"streams":[{"codec_type":"video","width":1920,"height":1080,"side_data_list":[{"rotation":180}]}],"format":{"duration":"3"}}`,
			want: videoProbe{duration: 3, width: 1920, height: 1080}},
		{name: "the stream's length when the file's is missing", out: `{"streams":[{"codec_type":"video","width":64,"height":48,"duration":"2.5"}],"format":{"duration":"N/A"}}`,
			want: videoProbe{duration: 2.5, width: 64, height: 48}},
		{name: "cover art is not a video", out: `{"streams":[{"codec_type":"audio"},{"codec_type":"video","width":600,"height":600,"disposition":{"attached_pic":1}}],"format":{"duration":"200"}}`,
			err: "no video stream"},
		{name: "no length", out: `{"streams":[{"codec_type":"video","width":64,"height":48}],"format":{}}`, err: "length can't be read"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseVideoProbe([]byte(c.out))
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("err = %v, want %q", err, c.err)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, c.want)
			}
		})
	}
}

// videoTool is a ReadVideo over a workspace holding clip.mp4: five seconds of 640×360 test pattern with a tone.
func videoTool(t *testing.T) (*ReadVideoTool, string) {
	t.Helper()
	ffmpeg, ffprobe, ok := videoReaders()
	if !ok {
		t.Skip("ffmpeg and ffprobe aren't installed")
	}
	ws := t.TempDir()
	cmd := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=duration=5:size=640x360:rate=10", "-f", "lavfi", "-i", "sine=frequency=440:duration=5",
		"-c:v", "mpeg4", "-c:a", "aac", "-shortest", filepath.Join(ws, "clip.mp4"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("make the test video: %v\n%s", err, out)
	}
	return &ReadVideoTool{workspace: ws, ffmpeg: ffmpeg, ffprobe: ffprobe}, ws
}

func TestReadVideoReturnsFrames(t *testing.T) {
	tool, _ := videoTool(t)

	res, err := tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"clip.mp4"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Images) != 5 {
		t.Fatalf("want a frame a second, 5, got %d: %s", len(res.Images), res.Text)
	}
	for _, want := range []string{"clip.mp4 is 0:05.0 long, 640×360, with sound this tool can't play", "Frame 1 at 0:00.5", "Frame 5 at 0:04.5"} {
		if !strings.Contains(res.Text, want) {
			t.Errorf("text lacks %q:\n%s", want, res.Text)
		}
	}
	if config := frameConfig(t, res.Images[0]); config.Width != 640 || config.Height != 360 {
		t.Errorf("a frame smaller than the size limit is %d×%d, want the video's 640×360", config.Width, config.Height)
	}
	if bytes.Equal(res.Images[0].Data, res.Images[4].Data) {
		t.Error("frames from different times are the same image")
	}

	res, err = tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"clip.mp4","start":1,"end":2,"fps":4,"size":200}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Images) != 4 || !strings.Contains(res.Text, "Frames from 0:01.0 to 0:02.0, 4 a second") {
		t.Fatalf("want 4 frames of the second second, got %d:\n%s", len(res.Images), res.Text)
	}
	for _, frame := range res.Images {
		if config := frameConfig(t, frame); max(config.Width, config.Height) != 200 {
			t.Errorf("frame is %d×%d, want its longest side 200", config.Width, config.Height)
		}
	}
}

func frameConfig(t *testing.T, frame ImageAttachment) image.Config {
	t.Helper()
	config, format, err := image.DecodeConfig(bytes.NewReader(frame.Data))
	if err != nil || format != "jpeg" || frame.Mime != "image/jpeg" {
		t.Fatalf("frame is not a JPEG: format %q, mime %q, %v", format, frame.Mime, err)
	}
	return config
}

// A concat list or playlist saved under a video's name would have ffmpeg read whichever files it lists.
func TestReadVideoRefusesListsOfOtherFiles(t *testing.T) {
	tool, ws := videoTool(t)
	if err := os.WriteFile(filepath.Join(ws, "list.mov"), []byte("ffconcat version 1.0\nfile clip.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"list.mov"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Images) != 0 || !strings.Contains(res.Text, "is not a video ReadVideo can read") {
		t.Fatalf("a concat list was read: %d frames, %q", len(res.Images), res.Text)
	}
}

func TestReadVideoOpensOnlyWhatWasResolved(t *testing.T) {
	tool, ws := videoTool(t)
	path := filepath.Join(ws, "clip.mp4")
	resolved, err := ResolveSandboxedPath(ws, path)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "elsewhere.mp4")
	if err := os.Rename(path, outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if probe, err := tool.probe(t.Context(), resolved); err == nil {
		t.Fatalf("read a video a link swapped in after resolution sent outside the workspace: %+v", probe)
	}
	if frame, err := tool.frame(t.Context(), resolved, 1, 200); err == nil {
		t.Fatalf("decoded %d bytes from a video a link swapped in after resolution sent outside the workspace", len(frame))
	}
}

func TestReadVideoOutsideTheWorkspaceNeedsApproval(t *testing.T) {
	tool, ws := videoTool(t)
	outside := t.TempDir()
	if err := os.Rename(filepath.Join(ws, "clip.mp4"), filepath.Join(outside, "clip.mp4")); err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage(fmt.Sprintf(`{"path":%q}`, filepath.Join(outside, "clip.mp4")))

	tool.access = testAccess(permissions.NewEngine(permissions.ModeAcceptEdits, nil), nil)
	res, err := tool.ExecuteResult(t.Context(), args)
	if err != nil || len(res.Images) != 0 || !strings.Contains(res.Text, "outside the workspace") {
		t.Fatalf("read outside the workspace without asking: %d frames, %q, %v", len(res.Images), res.Text, err)
	}

	var asked []string
	tool.access = testAccess(permissions.NewEngine(permissions.ModeAcceptEdits, nil), func(_ context.Context, tool, _, _ string) ConfirmResult {
		asked = append(asked, tool)
		return ConfirmResult{Allowed: true}
	})
	res, err = tool.ExecuteResult(t.Context(), args)
	if err != nil || len(res.Images) == 0 || !slices.Equal(asked, []string{"ReadVideo"}) {
		t.Fatalf("an approved read: %d frames, asked %v, %q, %v", len(res.Images), asked, res.Text, err)
	}
}

func TestReadFileSendsVideosToReadVideo(t *testing.T) {
	ws := t.TempDir()
	// QuickTime's first bytes name no type, so the extension says it is a video.
	if err := os.WriteFile(filepath.Join(ws, "clip.mov"), []byte("\x00\x00\x00\x14ftypqt  \x00\x00\x02\x00qt  \x00\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	for videos, want := range map[bool]string{true: "Use ReadVideo to look at its frames", false: "this machine has no ffmpeg"} {
		tool := &ReadFileTool{workspace: ws, videos: videos}
		res, err := tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"clip.mov"}`))
		if err != nil || !strings.Contains(res.Text, want) {
			t.Errorf("with ReadVideo %v: %q, %v; want it to say %q", videos, res.Text, err, want)
		}
	}
}
