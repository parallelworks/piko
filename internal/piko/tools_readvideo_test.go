package piko

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/parallelworks/piko/internal/approval"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/permissions"
	"github.com/stretchr/testify/require"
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
		{name: "a stretch at a rate", args: readVideoArgs{StartSeconds: seconds(4), EndSeconds: seconds(5), FPS: seconds(4)}, duration: 10, times: []float64{4.125, 4.375, 4.625, 4.875}},
		{name: "an end past the video stops at it", args: readVideoArgs{StartSeconds: seconds(2), EndSeconds: seconds(30)}, duration: 4, times: []float64{2.5, 3.5}, note: "The video ends at 4.0 seconds."},
		{name: "a negative start is the beginning", args: readVideoArgs{StartSeconds: seconds(-3), EndSeconds: seconds(1)}, duration: 4, times: []float64{0.5}},
		{name: "a rate past the limit takes the limit", args: readVideoArgs{FPS: seconds(30)}, duration: 2, note: "That rate needs more than 20 frames"},
		{name: "a stretch past the end holds nothing", args: readVideoArgs{StartSeconds: seconds(9)}, duration: 4, note: "holds no frames"},
		{name: "an end before the start holds nothing", args: readVideoArgs{EndSeconds: seconds(-5)}, duration: 4, note: "holds no frames"},
		{name: "an end equal to the start holds nothing, as the end is exclusive", args: readVideoArgs{StartSeconds: seconds(2), EndSeconds: seconds(2)}, duration: 4, note: "holds no frames"},
		{name: "a rate too large for an int takes the limit", args: readVideoArgs{FPS: seconds(2e18)}, duration: 2, note: "That rate needs more than 20 frames"},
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

func TestVideoSeconds(t *testing.T) {
	for seconds, want := range map[float64]string{-5: "0.0", 0: "0.0", 4.25: "4.3", 61.5: "61.5", 3600: "3600.0", 3725.4: "3725.4"} {
		if got := videoSeconds(seconds, 1); got != want {
			t.Errorf("videoSeconds(%v, 1) = %q, want %q", seconds, got, want)
		}
	}
	for seconds, want := range map[float64]string{2.1: "2.10", 2.15: "2.15", 59.999: "60.00", 3725.05: "3725.05", 30000.0 / 1001: "29.97"} {
		if got := videoSeconds(seconds, 2); got != want {
			t.Errorf("videoSeconds(%v, 2) = %q, want %q", seconds, got, want)
		}
	}
}

func TestVideoRate(t *testing.T) {
	for rate, want := range map[string]float64{"30000/1001": 30000.0 / 1001, "10/1": 10, "25": 25, "0/0": 0, "N/A": 0, "1/0": 0, "": 0} {
		if got := videoRate(rate); got != want {
			t.Errorf("videoRate(%q) = %v, want %v", rate, got, want)
		}
	}
	for rate, want := range map[float64]string{30000.0 / 1001: "29.97", 10: "10", 7.5: "7.5", 23.976: "23.98", 0: "0"} {
		if got := videoFPS(rate); got != want {
			t.Errorf("videoFPS(%v) = %q, want %q", rate, got, want)
		}
	}
}

func TestPickVideoFrames(t *testing.T) {
	cases := []struct {
		name          string
		times, starts []float64
		keys          []float64
		picked        []float64
		from          []float64
		repeats       int
	}{
		{name: "the frame showing, not the next", times: []float64{0.5, 1.5, 2.5, 3.5}, starts: []float64{0, 0.2, 2, 3}, picked: []float64{0.2, 2, 3}, repeats: 1},
		{name: "a frame starting at the time", times: []float64{1}, starts: []float64{0, 1, 2}, picked: []float64{1}},
		{name: "packets in decoding order", times: []float64{0.5, 1.5, 2.5}, starts: []float64{0, 2, 1, 3}, picked: []float64{0, 1, 2}},
		{name: "a rounded exact timestamp", times: []float64{1}, starts: []float64{0, 1.0000005, 2}, picked: []float64{1.0000005}},
		{name: "nonfinite packet times", times: []float64{0.5}, starts: []float64{math.NaN(), math.Inf(1), 0}, picked: []float64{0}},

		{name: "before the first frame, the first", times: []float64{0.01, 0.5}, starts: []float64{0.05, 0.1}, picked: []float64{0.05, 0.1}},
		{name: "past the last frame, the last", times: []float64{4.95, 4.99}, starts: []float64{4.8, 4.9}, picked: []float64{4.9}, repeats: 1},
		{name: "no frames", times: []float64{1}, picked: nil},

		{name: "the keyframe before each frame, to decode from", times: []float64{0.5, 1.5, 2.5}, starts: []float64{0, 0.5, 1, 2, 2.5},
			keys: []float64{0, 2}, picked: []float64{0.5, 1, 2.5}, from: []float64{0, 0, 2}},
		{name: "a keyframe past the frame is no start for it", times: []float64{0.75}, starts: []float64{0.5, 1}, keys: []float64{1}, picked: []float64{0.5}, from: []float64{math.NaN()}},
		{name: "the keyframes need not arrive in order", times: []float64{3}, starts: []float64{0, 2, 1, 3}, keys: []float64{2, 0}, picked: []float64{3}, from: []float64{2}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			picker := newVideoFramePicker(c.times)
			for _, at := range c.starts {
				picker.add(at, slices.Contains(c.keys, at))
			}
			picked, repeats := picker.frames()
			times := make([]float64, len(picked))
			from := make([]float64, len(picked))
			for i, f := range picked {
				times[i], from[i] = f.at, f.key
			}
			if !slices.Equal(times, c.picked) || repeats != c.repeats {
				t.Fatalf("picked %v with %d repeats, want %v with %d", times, repeats, c.picked, c.repeats)
			}
			if c.from != nil && !slices.EqualFunc(from, c.from, func(a, b float64) bool { return (math.IsNaN(a) && math.IsNaN(b)) || a == b }) {
				t.Errorf("decode from %v, want %v", from, c.from)
			}
		})
	}
}

func TestVideoPacketScanKeepsOnlyRequestedCandidates(t *testing.T) {
	reader, writer := io.Pipe()
	t.Cleanup(func() { reader.Close() })
	t.Cleanup(func() { writer.Close() })
	written := make(chan error, 1)
	go func() {
		buffer := bufio.NewWriter(writer)
		for i := range 1_000_000 {
			if _, err := fmt.Fprintf(buffer, "%.3f,N/A\n", float64(i)/1000); err != nil {
				written <- err
				return
			}
		}
		err := buffer.Flush()
		writer.CloseWithError(err)
		written <- err
	}()
	picker := newVideoFramePicker([]float64{0.5, 500.5, 999.5})
	packets := 0
	if err := scanVideoPackets(reader, func(pts, _, _ string) {
		at, err := strconv.ParseFloat(pts, 64)
		if err != nil {
			t.Fatalf("packet timestamp %q: %v", pts, err)
		}
		picker.add(at, false)
		packets++
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	picked, repeats := picker.frames()
	times := make([]float64, len(picked))
	for i := range picked {
		times[i] = picked[i].at
	}
	if packets != 1_000_000 || len(picker.starts) != 3 || !slices.Equal(times, picker.times) || repeats != 0 {
		t.Fatalf("%d packets retained %d candidates, picked %v (%d repeats)", packets, len(picker.starts), times, repeats)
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
		{name: "the selected stream skips cover art", out: `{"streams":[{"index":0,"codec_type":"video","width":600,"height":600,"disposition":{"attached_pic":1}},{"index":2,"codec_type":"video","width":160,"height":120,"duration":"2"}],"format":{"duration":"5"}}`,
			want: videoProbe{duration: 2, width: 160, height: 120, stream: 2}},
		{name: "cover art is not a video", out: `{"streams":[{"codec_type":"audio"},{"codec_type":"video","width":600,"height":600,"disposition":{"attached_pic":1}}],"format":{"duration":"200"}}`,
			err: "no video stream"},
		{name: "the picture's length ahead of the sound's", out: `{"streams":[{"codec_type":"video","width":64,"height":48,"duration":"2.0"},{"codec_type":"audio","duration":"5.0"}],"format":{"duration":"5.0","start_time":"1.4"}}`,
			want: videoProbe{duration: 2, start: 1.4, width: 64, height: 48, audio: true}},
		{name: "Matroska's stream length tag", out: `{"streams":[{"codec_type":"video","width":64,"height":48,"tags":{"DURATION":"00:01:02.500000000"}},{"codec_type":"audio","tags":{"DURATION":"00:01:05.000000000"}}],"format":{"duration":"65.0"}}`,
			want: videoProbe{duration: 62.5, width: 64, height: 48, audio: true}},
		{name: "the average rate, as a screen recording's nominal one counts frames it hasn't", out: `{"streams":[{"codec_type":"video","width":64,"height":48,"r_frame_rate":"1000/1","avg_frame_rate":"10/1"}],"format":{"duration":"3"}}`,
			want: videoProbe{duration: 3, fps: 10, width: 64, height: 48}},
		{name: "the nominal rate when there's no average", out: `{"streams":[{"codec_type":"video","width":64,"height":48,"r_frame_rate":"30000/1001","avg_frame_rate":"0/0"}],"format":{"duration":"3"}}`,
			want: videoProbe{duration: 3, fps: 30000.0 / 1001, width: 64, height: 48}},
		{name: "no frame rate", out: `{"streams":[{"codec_type":"video","width":64,"height":48,"r_frame_rate":"0/0"}],"format":{"duration":"3"}}`,
			want: videoProbe{duration: 3, width: 64, height: 48}},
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
	for _, want := range []string{"clip.mp4 is 5.0 seconds long, 640×360, 10 fps, with sound this tool can't play", "Frames from 0.0 to 5.0 seconds (end exclusive) at 1 fps", "Frame 1 at 0.5s", "Frame 5 at 4.5s"} {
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

	res, err = tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"clip.mp4","start_seconds":1,"end_seconds":2,"fps":4,"size":200}`))
	if err != nil {
		t.Fatal(err)
	}
	// Each frame is the one showing at its time, labelled with the time it starts: the clip has one every 0.1 s.
	if len(res.Images) != 4 || !strings.Contains(res.Text, "Frames from 1.0 to 2.0 seconds (end exclusive) at 4 fps") || !strings.Contains(res.Text, "Frame 1 at 1.1s") {
		t.Fatalf("want 4 frames of the second second, got %d:\n%s", len(res.Images), res.Text)
	}
	for _, frame := range res.Images {
		if config := frameConfig(t, frame); max(config.Width, config.Height) != 200 {
			t.Errorf("frame is %d×%d, want its longest side 200", config.Width, config.Height)
		}
	}
}

func frameConfig(t *testing.T, frame modelimage.Attachment) image.Config {
	t.Helper()
	config, format, err := image.DecodeConfig(bytes.NewReader(frame.Data))
	if err != nil || format != "jpeg" || frame.Mime != "image/jpeg" {
		t.Fatalf("frame is not a JPEG: format %q, mime %q, %v", format, frame.Mime, err)
	}
	return config
}

// ffmpeg writes a test video with args into the workspace under name.
func writeVideo(t *testing.T, tool *ReadVideoTool, ws, name string, args ...string) string {
	t.Helper()
	path := filepath.Join(ws, name)
	cmd := exec.CommandContext(t.Context(), tool.ffmpeg, append([]string{"-nostdin", "-loglevel", "error", "-y"}, args...)...)
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = out, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("make %s: %v\n%s", name, err, stderr.String())
	}
	return path
}

func TestReadVideoHoldsTheLastFrameToTheEnd(t *testing.T) {
	tool, _ := videoTool(t)
	res, err := tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"clip.mp4","start_seconds":4,"end_seconds":5,"fps":20}`))
	if err != nil {
		t.Fatal(err)
	}
	// The clip has a frame every 0.1 s, the last at 4.9 s, so twenty times a second falls on each of them twice.
	for _, want := range []string{"Frame 1 at 4.00s", "Frame 10 at 4.90s", "10 of the times asked for still showed a frame listed before it"} {
		if !strings.Contains(res.Text, want) {
			t.Errorf("text lacks %q:\n%s", want, res.Text)
		}
	}
	if len(res.Images) != 10 {
		t.Errorf("want each of the last second's 10 frames once, got %d:\n%s", len(res.Images), res.Text)
	}
}

// A screen recording stores a frame only when the screen changes, so a frame can show for seconds.
func TestReadVideoShowsHeldFrames(t *testing.T) {
	tool, ws := videoTool(t)
	writeVideo(t, tool, ws, "held.mkv", "-f", "lavfi", "-i", "testsrc=duration=4:size=64x48:rate=1",
		"-vf", `settb=1/1000,setpts='if(eq(N\,1)\,200\,N*1000)'`, "-fps_mode", "passthrough", "-enc_time_base", "1/1000", "-c:v", "mpeg4", "-f", "matroska", "pipe:1")
	res, err := tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"held.mkv"}`))
	if err != nil {
		t.Fatal(err)
	}
	// Frames start at 0, 0.2, 2 and 3 s; the frame from 0.2 s shows at 0.5 s and 1.5 s.
	for _, want := range []string{"Frame 1 at 0.2s", "Frame 2 at 2.0s", "Frame 3 at 3.0s", "1 of the times asked for"} {
		if !strings.Contains(res.Text, want) {
			t.Errorf("text lacks %q:\n%s", want, res.Text)
		}
	}
	if len(res.Images) != 3 {
		t.Errorf("want 3 frames, got %d:\n%s", len(res.Images), res.Text)
	}
}

// Matroska stores no length for each stream but a tag, and sound can run on past the last frame.
func TestReadVideoPlansAgainstThePicture(t *testing.T) {
	tool, ws := videoTool(t)
	// Written to a file, not a pipe: Matroska stores the lengths only where it can seek back.
	cmd := exec.CommandContext(t.Context(), tool.ffmpeg, "-nostdin", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=duration=2:size=64x48:rate=10",
		"-f", "lavfi", "-i", "sine=duration=5", "-c:v", "mpeg4", "-c:a", "aac", filepath.Join(ws, "long-sound.mkv"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("make long-sound.mkv: %v\n%s", err, out)
	}
	res, err := tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"long-sound.mkv"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Images) != 2 || !strings.Contains(res.Text, "long-sound.mkv is 2.0 seconds long") {
		t.Fatalf("want the picture's 2 seconds, got %d frames:\n%s", len(res.Images), res.Text)
	}
}

// A browser's screen recorder writes a video as a stream, which stores no length.
func TestReadVideoWithNoStoredLength(t *testing.T) {
	tool, ws := videoTool(t)
	writeVideo(t, tool, ws, "stream.mkv", "-f", "lavfi", "-i", "testsrc=duration=3:size=320x240:rate=10", "-c:v", "mpeg4", "-f", "matroska", "pipe:1")
	res, err := tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"stream.mkv"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Images) != 3 || !strings.Contains(res.Text, "stream.mkv is 3.0 seconds long") {
		t.Fatalf("want the 3 seconds read from the frames, got %d frames:\n%s", len(res.Images), res.Text)
	}
}

func TestReadVideoUsesOneStreamForMetadataPacketsAndFrames(t *testing.T) {
	tool, ws := videoTool(t)
	writeVideo(t, tool, ws, "tracks.mkv", "-f", "lavfi", "-i", "sine=duration=5",
		"-f", "lavfi", "-i", "color=c=red:size=160x120:rate=2:duration=2",
		"-f", "lavfi", "-i", "color=c=blue:size=640x480:rate=10:duration=5",
		"-map", "0:a", "-map", "1:v", "-map", "2:v", "-c:a", "aac", "-c:v", "mpeg4",
		"-disposition:v:0", "0", "-disposition:v:1", "0", "-f", "matroska", "pipe:1")
	res, err := tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"tracks.mkv"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Images) != 2 || !strings.Contains(res.Text, "is 2.0 seconds long, 160×120, 2 fps") {
		t.Fatalf("want the first video stream's 2 seconds, got %d frames: %s", len(res.Images), res.Text)
	}
	for _, frame := range res.Images {
		if config := frameConfig(t, frame); config.Width != 160 || config.Height != 120 {
			t.Fatalf("decoded the wrong stream: %d×%d", config.Width, config.Height)
		}
		img, _, err := image.Decode(bytes.NewReader(frame.Data))
		if err != nil {
			t.Fatal(err)
		}
		red, _, blue, _ := img.At(80, 60).RGBA()
		if red <= blue {
			t.Fatalf("want the red first video stream, got red=%d blue=%d", red, blue)
		}
	}
}

// A crop is in the frame as shown, after ffmpeg turns a phone's video upright, and is taken before the frame is scaled.
func TestReadVideoCropsFrames(t *testing.T) {
	tool, ws := videoTool(t)
	// Red top left, green top right, blue bottom left, white bottom right.
	writeVideo(t, tool, ws, "quadrants.mp4",
		"-f", "lavfi", "-i", "color=c=red:size=160x120:rate=10:duration=1", "-f", "lavfi", "-i", "color=c=green:size=160x120:rate=10:duration=1",
		"-f", "lavfi", "-i", "color=c=blue:size=160x120:rate=10:duration=1", "-f", "lavfi", "-i", "color=c=white:size=160x120:rate=10:duration=1",
		"-filter_complex", "[0:v][1:v]hstack[t];[2:v][3:v]hstack[b];[t][b]vstack", "-c:v", "mpeg4", "-f", "mp4", "-movflags", "frag_keyframe+empty_moov", "pipe:1")
	isGreen := func(frame modelimage.Attachment) {
		t.Helper()
		img, _, err := image.Decode(bytes.NewReader(frame.Data))
		if err != nil {
			t.Fatal(err)
		}
		red, green, blue, _ := img.At(img.Bounds().Dx()/2, img.Bounds().Dy()/2).RGBA()
		if green <= red || green <= blue {
			t.Errorf("want green at the centre, got red=%d green=%d blue=%d", red, green, blue)
		}
	}

	res, err := tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"quadrants.mp4","crop":{"x":160,"width":160,"height":120},"size":1568}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Images) != 1 || !strings.Contains(res.Text, "320×240, 10 fps") || !strings.Contains(res.Text, "each cropped to 160×120 at x 160, y 0 before scaling") {
		t.Fatalf("want the top right quarter: %d frames:\n%s", len(res.Images), res.Text)
	}
	if config := frameConfig(t, res.Images[0]); config.Width != 160 || config.Height != 120 {
		t.Errorf("crop came back %d×%d, want its own 160×120, as a frame is never scaled up", config.Width, config.Height)
	}
	isGreen(res.Images[0])

	// Stored sideways and turned upright as it decodes, as a phone held upright records: the top left quarter of the
	// frame as shown is green, and a crop names it there.
	rotated := writeVideo(t, tool, ws, "phone.mp4", "-display_rotation", "90", "-i", filepath.Join(ws, "quadrants.mp4"), "-c", "copy",
		"-movflags", "frag_keyframe+empty_moov", "-f", "mp4", "pipe:1")
	res, err = tool.ExecuteResult(t.Context(), json.RawMessage(fmt.Sprintf(`{"path":%q,"crop":{"width":120,"height":160}}`, rotated)))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Images) != 1 || !strings.Contains(res.Text, "240×320, 10 fps") {
		t.Fatalf("want the upright frame's top left quarter: %d frames:\n%s", len(res.Images), res.Text)
	}
	isGreen(res.Images[0])

	for _, crop := range []string{
		`{"x":-1,"y":0,"width":10,"height":10}`, `{"x":320,"y":0,"width":10,"height":10}`, `{"x":311,"y":0,"width":10,"height":10}`,
		`{"x":0,"y":0,"width":321,"height":10}`, `{"x":0,"y":0,"width":10}`, `{"x":0,"y":0,"width":0,"height":10}`,
		`{"x":9223372036854775807,"y":0,"width":9223372036854775807,"height":10}`,
	} {
		res, err := tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"quadrants.mp4","crop":`+crop+`}`))
		if err != nil || len(res.Images) != 0 || !strings.Contains(res.Text, "crop must be a rectangle inside the 320×240 frame") {
			t.Errorf("crop %s: %d frames, %q, %v", crop, len(res.Images), res.Text, err)
		}
	}
}

// MPEG-TS is the container whose seek lands on the keyframe after the time asked for and whose landing ffmpeg presents
// as time zero, so each frame has to be chosen by its own timestamp: a video that changes colour each second, with
// frames stored out of order, comes back in its colours.
func TestReadVideoShowsTheFrameAtItsTimeInMPEGTS(t *testing.T) {
	tool, ws := videoTool(t)
	colours := []string{"red", "green", "blue", "yellow", "magenta", "cyan"}
	var inputs, labels []string
	for i, colour := range colours {
		inputs = append(inputs, "-f", "lavfi", "-i", fmt.Sprintf("color=c=%s:size=160x120:rate=25:duration=1", colour))
		labels = append(labels, fmt.Sprintf("[%d:v]", i))
	}
	writeVideo(t, tool, ws, "seconds.ts", slices.Concat(inputs, []string{"-filter_complex", strings.Join(labels, "") + "concat=n=6:v=1:a=0",
		"-c:v", "mpeg2video", "-g", "50", "-bf", "2", "-f", "mpegts", "pipe:1"})...)

	res, err := tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"seconds.ts","fps":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Images) != 12 {
		t.Fatalf("want 12 frames, got %d:\n%s", len(res.Images), res.Text)
	}
	for i, frame := range res.Images {
		if got := frameColour(t, frame); got != colours[i/2] {
			t.Errorf("frame %d shows %s, want %s: the frame at its time isn't the one shown", i+1, got, colours[i/2])
		}
	}
}

// frameColour is the colour at the middle of a frame of one flat colour, named as ffmpeg names it.
func frameColour(t *testing.T, frame modelimage.Attachment) string {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(frame.Data))
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, _ := img.At(img.Bounds().Dx()/2, img.Bounds().Dy()/2).RGBA()
	name := ""
	for _, channel := range []struct {
		high uint32
		name string
	}{{r, "red"}, {g, "green"}, {b, "blue"}} {
		if channel.high > 0x8000 {
			name += channel.name
		}
	}
	if name == "" {
		return "black"
	}
	if mixed, ok := map[string]string{"redgreen": "yellow", "redblue": "magenta", "greenblue": "cyan"}[name]; ok {
		return mixed
	}
	return name
}

// MPEG-PS is refused: ffprobe flags none of its keyframes after the first and ffmpeg's seek into it lands past the
// keyframe asked for, so no frame read could be started at the right place.
func TestReadVideoRefusesMPEGPS(t *testing.T) {
	tool, ws := videoTool(t)
	writeVideo(t, tool, ws, "clip.mpg", "-f", "lavfi", "-i", "testsrc=duration=2:size=64x48:rate=10", "-c:v", "mpeg2video", "-f", "mpeg", "pipe:1")

	res, err := tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"clip.mpg"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Images) != 0 || !strings.Contains(res.Text, "isn't in a video format ReadVideo reads") {
		t.Fatalf("an MPEG-PS file was read, or the refusal names another reason: %d frames, %q", len(res.Images), res.Text)
	}
}

// A playlist or concat list saved under a video's name could have ffmpeg read other files; only video containers open.
func TestReadVideoReadsOnlyVideoContainers(t *testing.T) {
	tool, ws := videoTool(t)
	// NUT is a container ffmpeg opens whatever the file is called, but not one phones or cameras write.
	writeVideo(t, tool, ws, "other.mov", "-i", filepath.Join(ws, "clip.mp4"), "-c", "copy", "-f", "nut", "pipe:1")
	res, err := tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"other.mov"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Images) != 0 || !strings.Contains(res.Text, "isn't in a video format ReadVideo reads") || strings.Contains(res.Text, "/dev/fd") {
		t.Fatalf("a NUT file was read, or the refusal names ffmpeg's input: %d frames, %q", len(res.Images), res.Text)
	}
}

func TestReadVideoDecodesOnlyCommonCodecs(t *testing.T) {
	tool, ws := videoTool(t)
	writeVideo(t, tool, ws, "lossless.mkv", "-f", "lavfi", "-i", "testsrc=duration=1:size=64x48:rate=10", "-c:v", "ffv1", "-f", "matroska", "pipe:1")
	res, err := tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"lossless.mkv"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Images) != 0 || !strings.Contains(res.Text, "it holds ffv1, which ReadVideo doesn't decode") {
		t.Fatalf("an FFV1 video was decoded: %d frames, %q", len(res.Images), res.Text)
	}
}

func TestReadVideoOpensOnlyWhatWasResolved(t *testing.T) {
	tool, ws := videoTool(t)
	path := filepath.Join(ws, "clip.mp4")
	resolved, err := fspath.ResolveSandboxed(ws, path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		t.Fatal(err)
	}
	read := videoRead{tool: tool, path: resolved, shown: "clip.mp4", file: info}
	outside := filepath.Join(t.TempDir(), "elsewhere.mp4")
	if err := os.Rename(path, outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if probe, err := read.probe(t.Context()); err == nil {
		t.Fatalf("read a video a link swapped in after resolution sent outside the workspace: %+v", probe)
	}
	if frame := read.frame(t.Context(), videoProbe{}, videoFrame{at: 1}, 200, nil); frame.data != nil {
		t.Fatalf("decoded %d bytes from a video a link swapped in after resolution sent outside the workspace", len(frame.data))
	}

	// Outside the workspace, where a read was approved, the file read is still the one approved.
	approved := filepath.Join(t.TempDir(), "approved.mp4")
	if err := os.Rename(outside, approved); err != nil {
		t.Fatal(err)
	}
	if info, err = os.Stat(approved); err != nil {
		t.Fatal(err)
	}
	read = videoRead{tool: tool, path: approved, shown: approved, file: info}
	if _, err := read.probe(t.Context()); err != nil {
		t.Fatalf("the approved video: %v", err)
	}
	other := writeVideo(t, tool, filepath.Dir(approved), "other.mp4", "-f", "lavfi", "-i", "testsrc=duration=1:size=64x48:rate=10", "-c:v", "mpeg4", "-f", "mp4", "-movflags", "frag_keyframe+empty_moov", "pipe:1")
	if err := os.Rename(other, approved); err != nil {
		t.Fatal(err)
	}
	if _, err := read.probe(t.Context()); err == nil || !strings.Contains(err.Error(), errVideoChanged.Error()) {
		t.Fatalf("read a file put in place of the approved one: %v", err)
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
	tool.access = testAccess(permissions.NewEngine(permissions.ModeAcceptEdits, nil), func(_ context.Context, tool, _, _ string) approval.Answer {
		asked = append(asked, tool)
		return approval.Answer{Allowed: true}
	})
	res, err = tool.ExecuteResult(t.Context(), args)
	if err != nil || len(res.Images) == 0 || !slices.Equal(asked, []string{"ReadVideo"}) {
		t.Fatalf("an approved read: %d frames, asked %v, %q, %v", len(res.Images), asked, res.Text, err)
	}
}

// ReadVideo refuses a video a deny rule covers and asks about one an ask rule covers, as named or through a link, before it looks at the file, so this needs no ffmpeg.
func TestReadVideoKeepsToTheRulesOnItsPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ReadVideo is unavailable on Windows")
	}
	ws := t.TempDir()
	writeFileContents(t, ws, map[string]string{"clip.mp4": "no video"})
	require.NoError(t, os.Symlink(filepath.Join(ws, "clip.mp4"), filepath.Join(ws, "link")))
	for name, why := range map[string]string{"clip.mp4": "", "link": " (a deny rule covers where it leads through a symbolic link)"} {
		args := json.RawMessage(`{"path":"` + name + `"}`)

		denied := &ReadVideoTool{workspace: ws, access: testAccess(denyEngine("ReadFile(*.mp4)"), nil)}
		res, err := denied.ExecuteResult(t.Context(), args)
		require.NoError(t, err)
		require.Equal(t, "Error: Permission to read "+filepath.Join(ws, name)+" has been denied"+why+".", res.Text)

		for _, rule := range []string{"ReadFile(*.mp4)", "ReadFile(" + name + ")"} {
			engine := permissions.NewEngine(permissions.ModeBypass, nil)
			engine.SetRules([]permissions.Rule{askRule(rule)})
			var asked []string
			covered := &ReadVideoTool{workspace: ws, access: testAccess(engine, func(_ context.Context, tool, _, reason string) approval.Answer {
				asked = append(asked, tool+": "+reason)
				return approval.Answer{DenyMessage: "not that one"}
			})}
			_, err = covered.ExecuteResult(t.Context(), args)
			require.Equal(t, []string{"ReadVideo: rule " + rule + " says to ask"}, asked, name)
			require.Equal(t, "not that one", declined(t, err))
		}
	}
}

func TestReadFileSendsVideosToReadVideo(t *testing.T) {
	ws := t.TempDir()
	// QuickTime's first bytes name no type, so the extension says it is a video.
	if err := os.WriteFile(filepath.Join(ws, "clip.mov"), []byte("\x00\x00\x00\x14ftypqt  \x00\x00\x02\x00qt  \x00\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	// An .m4a is an MP4 holding only sound.
	if err := os.WriteFile(filepath.Join(ws, "voice.m4a"), []byte("\x00\x00\x00\x1cftypM4A \x00\x00\x00\x00M4A mp42isom\x00\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := (&ReadFileTool{workspace: ws, videos: true}).ExecuteResult(t.Context(), json.RawMessage(`{"path":"voice.m4a"}`))
	if err != nil || !strings.Contains(res.Text, "binary file") {
		t.Errorf("a sound file: %q, %v; want it called binary, not a video", res.Text, err)
	}
	for videos, want := range map[bool]string{true: "Use ReadVideo to look at its frames", false: "ReadVideo is unavailable on this machine"} {
		tool := &ReadFileTool{workspace: ws, videos: videos}
		res, err := tool.ExecuteResult(t.Context(), json.RawMessage(`{"path":"clip.mov"}`))
		if err != nil || !strings.Contains(res.Text, want) {
			t.Errorf("with ReadVideo %v: %q, %v; want it to say %q", videos, res.Text, err, want)
		}
	}
}
