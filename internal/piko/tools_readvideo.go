package piko

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/parallelworks/piko/serverapi"
	"golang.org/x/sync/errgroup"
)

const (
	videoFramesMax     = 20
	videoFramesDefault = 12
	videoFrameSize     = 768
	videoFrameSizeMin  = 160
	videoFrameSizeMax  = 1568
	videoReadTimeout   = 2 * time.Minute
	videoReadWorkers   = 4
)

// videoFormats are the containers cameras, phones and screen recorders write. None of them names another file, so
// a playlist or concat list saved under a video's name can't make ffmpeg read files the call was never allowed.
const videoFormats = "mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,avi,mpegts,mpeg,asf,flv,ogg"

// ReadVideoTool shows the model frames of a video, from the stretch it chooses at the rate it chooses, which ffmpeg decodes.
type ReadVideoTool struct {
	workspace string
	access    *workspaceAccess
	ffmpeg    string
	ffprobe   string
}

type readVideoArgs struct {
	Path  string   `json:"path"`
	Start *float64 `json:"start,omitempty"`
	End   *float64 `json:"end,omitempty"`
	FPS   *float64 `json:"fps,omitempty"`
	Size  *int     `json:"size,omitempty"`
}

// videoReaders are the ffmpeg and ffprobe ReadVideo runs; ok is false on a machine without both.
func videoReaders() (ffmpeg, ffprobe string, ok bool) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		return "", "", false
	}
	ffprobe, err = exec.LookPath("ffprobe")
	if err != nil {
		return "", "", false
	}
	return ffmpeg, ffprobe, true
}

func (t *ReadVideoTool) Name() string { return "ReadVideo" }

func (t *ReadVideoTool) ConcurrencySafe() bool { return true }

func (t *ReadVideoTool) Header() serverapi.ToolHeader {
	return serverapi.ToolHeader{Label: "Read video", Arg: "path"}
}

func (t *ReadVideoTool) Description() string {
	return fmt.Sprintf("Look at a video file. Returns frames from the stretch you choose, at the rate you choose, each with its time. "+
		"Start with the whole video, then ask for a shorter stretch at a higher fps or size to look closer. "+
		"One call returns at most %d frames. A video a person attached names its path in a <video> note. "+
		"Returns frames only: it can't play the sound.", videoFramesMax)
}

func (t *ReadVideoTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Video file path (absolute or relative to workspace)",
			},
			"start": map[string]any{
				"type":        "number",
				"description": "Where the stretch starts, in seconds (default 0)",
			},
			"end": map[string]any{
				"type":        "number",
				"description": "Where the stretch ends, in seconds (default the end of the video)",
			},
			"fps": map[string]any{
				"type":        "number",
				"description": fmt.Sprintf("Frames per second to take (default about one a second, at most %d frames)", videoFramesDefault),
			},
			"size": map[string]any{
				"type":        "integer",
				"description": fmt.Sprintf("Longest side of each frame in pixels, %d to %d (default %d); larger shows finer detail and uses more context", videoFrameSizeMin, videoFrameSizeMax, videoFrameSize),
			},
		},
		"required": []string{"path"},
	}
}

func (t *ReadVideoTool) Execute(ctx context.Context, rawArgs json.RawMessage) (string, error) {
	res, err := t.ExecuteResult(ctx, rawArgs)
	return res.Text, err
}

func (t *ReadVideoTool) ExecuteResult(ctx context.Context, rawArgs json.RawMessage) (ToolResult, error) {
	args, err := parseArgs[readVideoArgs](rawArgs)
	if err != nil {
		return ToolResult{}, err
	}
	if args.Path == "" {
		return ToolResult{}, errors.New("path is required")
	}

	resolved, err := ResolveSandboxedPath(t.workspace, args.Path)
	if deny := t.access.denyPath(t.workspace, accessRead, args.Path, resolved); deny != "" {
		return TextResult(deny), nil
	}
	deny, escaped, err := t.access.askPath(ctx, t.Name(), rawArgs, t.workspace, accessRead, args.Path, resolved, err)
	if deny != "" || err != nil {
		return TextResult(deny), err
	}
	if escaped != nil {
		if deny, err := t.access.authorize(ctx, t.Name(), rawArgs, resolved, accessRead); deny != "" || err != nil {
			return TextResult(deny), err
		}
	}
	f, err := openReadFile(t.workspace, "", resolved)
	if err != nil {
		return ToolResult{}, fmt.Errorf("open video: %w", err)
	}
	info, err := f.Stat()
	f.Close()
	if err != nil {
		return ToolResult{}, fmt.Errorf("open video: %w", err)
	}
	if !info.Mode().IsRegular() {
		return TextResult(fmt.Sprintf("Error: %s is not a file", args.Path)), nil
	}

	readCtx, cancel := context.WithTimeout(ctx, videoReadTimeout)
	defer cancel()
	probe, err := t.probe(readCtx, resolved)
	if err != nil {
		if slow, stopped := t.stopped(ctx, readCtx, args.Path); stopped != nil || slow != "" {
			return TextResult(slow), stopped
		}
		return TextResult(fmt.Sprintf("Error: %s is not a video ReadVideo can read: %s", args.Path, err)), nil
	}
	stretch, note := planVideoFrames(args, probe.duration)
	if note != "" && stretch.count == 0 {
		return TextResult("Error: " + note), nil
	}

	size := videoFrameSize
	if args.Size != nil {
		size = min(max(*args.Size, videoFrameSizeMin), videoFrameSizeMax)
	}
	frames := make([][]byte, len(stretch.times))
	g, gctx := errgroup.WithContext(readCtx)
	g.SetLimit(videoReadWorkers)
	for i, at := range stretch.times {
		g.Go(func() error {
			frame, err := t.frame(gctx, resolved, at, size)
			frames[i] = frame
			return err
		})
	}
	if err := g.Wait(); err != nil {
		if slow, stopped := t.stopped(ctx, readCtx, args.Path); stopped != nil || slow != "" {
			return TextResult(slow), stopped
		}
		return TextResult(fmt.Sprintf("Error: ReadVideo could not decode %s: %s", args.Path, err)), nil
	}

	var text strings.Builder
	fmt.Fprintf(&text, "%s is %s long, %d×%d", args.Path, videoClock(probe.duration), probe.width, probe.height)
	if probe.audio {
		text.WriteString(", with sound this tool can't play")
	}
	fmt.Fprintf(&text, ". Frames from %s to %s, %s a second, attached below in order:\n", videoClock(stretch.start), videoClock(stretch.end), strconv.FormatFloat(stretch.rate, 'g', 3, 64))
	var images []ImageAttachment
	for i, frame := range frames {
		if len(frame) == 0 {
			fmt.Fprintf(&text, "No frame at %s\n", videoClock(stretch.times[i]))
			continue
		}
		images = append(images, ImageAttachment{Mime: "image/jpeg", Data: frame})
		fmt.Fprintf(&text, "Frame %d at %s\n", len(images), videoClock(stretch.times[i]))
	}
	if note != "" {
		text.WriteString(note + "\n")
	}
	return ToolResult{Text: strings.TrimSuffix(text.String(), "\n"), Images: images}, nil
}

// stopped is the turn's own cancellation, or the words for a read that ran past its time.
func (t *ReadVideoTool) stopped(turn, read context.Context, path string) (slow string, err error) {
	if err := turn.Err(); err != nil {
		return "", err
	}
	if errors.Is(read.Err(), context.DeadlineExceeded) {
		return fmt.Sprintf("Error: reading %s took longer than %s; ask for fewer frames or a shorter stretch", path, videoReadTimeout), nil
	}
	return "", nil
}

type videoProbe struct {
	duration      float64
	width, height int
	audio         bool
}

func (t *ReadVideoTool) probe(ctx context.Context, path string) (videoProbe, error) {
	out, err := t.run(ctx, t.ffprobe, path, func(input string) []string {
		return []string{"-v", "error", "-protocol_whitelist", "file", "-format_whitelist", videoFormats,
			"-show_entries", "format=duration:stream=codec_type,width,height,duration:stream_disposition=attached_pic:stream_side_data=rotation", "-of", "json", input}
	})
	if err != nil {
		return videoProbe{}, err
	}
	return parseVideoProbe(out)
}

func parseVideoProbe(out []byte) (videoProbe, error) {
	var parsed struct {
		Streams []struct {
			CodecType   string `json:"codec_type"`
			Width       int    `json:"width"`
			Height      int    `json:"height"`
			Duration    string `json:"duration"`
			Disposition struct {
				AttachedPic int `json:"attached_pic"`
			} `json:"disposition"`
			SideData []struct {
				Rotation float64 `json:"rotation"`
			} `json:"side_data_list"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return videoProbe{}, fmt.Errorf("unreadable ffprobe output: %w", err)
	}
	var probe videoProbe
	streamDuration := ""
	for _, s := range parsed.Streams {
		switch {
		case s.CodecType == "audio":
			probe.audio = true
		case s.CodecType == "video" && s.Disposition.AttachedPic == 0 && probe.width == 0:
			probe.width, probe.height, streamDuration = s.Width, s.Height, s.Duration
			// A phone held upright stores its frames sideways and says to turn them, which ffmpeg does as it decodes.
			for _, d := range s.SideData {
				if math.Mod(math.Abs(d.Rotation), 180) == 90 {
					probe.width, probe.height = probe.height, probe.width
				}
			}
		}
	}
	if probe.width == 0 {
		return videoProbe{}, errors.New("it has no video stream")
	}
	for _, d := range []string{parsed.Format.Duration, streamDuration} {
		if seconds, err := strconv.ParseFloat(d, 64); err == nil && seconds > 0 && !math.IsInf(seconds, 0) {
			probe.duration = seconds
			break
		}
	}
	if probe.duration == 0 {
		return videoProbe{}, errors.New("its length can't be read")
	}
	return probe, nil
}

// frame is the video's frame at a time, as a JPEG whose longest side is at most size; empty when the video has none there.
func (t *ReadVideoTool) frame(ctx context.Context, path string, at float64, size int) ([]byte, error) {
	scale := fmt.Sprintf("scale=w='min(%d,iw)':h='min(%d,ih)':force_original_aspect_ratio=decrease", size, size)
	return t.run(ctx, t.ffmpeg, path, func(input string) []string {
		return []string{"-nostdin", "-hide_banner", "-loglevel", "error",
			"-protocol_whitelist", "file", "-format_whitelist", videoFormats,
			"-ss", strconv.FormatFloat(at, 'f', 3, 64), "-i", input,
			"-frames:v", "1", "-an", "-sn", "-dn", "-vf", scale, "-c:v", "mjpeg", "-q:v", "4", "-f", "image2pipe", "pipe:1"}
	})
}

// run runs ffmpeg or ffprobe on the video. It reads the video through a descriptor opened as ReadFile opens a file, so
// a link swapped in after the read was allowed can't send it to another file; Windows passes no descriptor, so there
// it names the path. Each run opens its own, as two runs sharing one would share where it reads.
func (t *ReadVideoTool) run(ctx context.Context, program, path string, args func(input string) []string) ([]byte, error) {
	input := "file:" + path
	var inherited []*os.File
	if runtime.GOOS != "windows" {
		f, err := openReadFile(t.workspace, "", path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		inherited, input = []*os.File{f}, "file:/dev/fd/3"
	}
	cmd := exec.CommandContext(ctx, program, args(input)...)
	cmd.ExtraFiles = inherited
	cmd.Dir = t.workspace
	cmd.Env = childEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			lines := strings.Split(detail, "\n")
			return nil, errors.New(strings.TrimSpace(lines[len(lines)-1]))
		}
		return nil, err
	}
	return out, nil
}

type videoStretch struct {
	start, end, rate float64
	count            int
	times            []float64
}

// planVideoFrames places the frames a call takes, each in the middle of an equal part of its stretch, so none is a cut
// at either end. A note says what was changed to fit the video and the frame limit, or why no frame can be taken.
func planVideoFrames(args readVideoArgs, duration float64) (videoStretch, string) {
	s := videoStretch{start: 0, end: duration}
	var notes []string
	if args.Start != nil {
		s.start = max(*args.Start, 0)
	}
	if args.End != nil {
		s.end = *args.End
	}
	if s.end > duration {
		s.end = duration
		notes = append(notes, fmt.Sprintf("The video ends at %s.", videoClock(duration)))
	}
	if s.start >= s.end {
		return videoStretch{}, fmt.Sprintf("the stretch from %s to %s holds no frames; the video is %s long", videoClock(s.start), videoClock(s.end), videoClock(duration))
	}
	span := s.end - s.start
	if args.FPS != nil && *args.FPS > 0 {
		s.count = max(1, int(math.Round(span**args.FPS)))
	} else {
		s.count = min(videoFramesDefault, max(1, int(math.Ceil(span))))
	}
	if s.count > videoFramesMax {
		s.count = videoFramesMax
		notes = append(notes, fmt.Sprintf("That rate needs more than %d frames, the most one call takes; ask for a shorter stretch to look closer.", videoFramesMax))
	}
	s.rate = float64(s.count) / span
	step := span / float64(s.count)
	for k := range s.count {
		s.times = append(s.times, s.start+(float64(k)+0.5)*step)
	}
	return s, strings.Join(notes, " ")
}

// videoClock is a time in a video as m:ss.s, or h:mm:ss.s past an hour.
func videoClock(seconds float64) string {
	tenths := int(math.Round(seconds * 10))
	clock := fmt.Sprintf("%02d.%d", tenths/10%60, tenths%10)
	minutes := tenths / 600
	if minutes < 60 {
		return fmt.Sprintf("%d:%s", minutes, clock)
	}
	return fmt.Sprintf("%d:%02d:%s", minutes/60, minutes%60, clock)
}

var videoExtensions = []string{".3gp", ".avi", ".flv", ".m2ts", ".m4v", ".mkv", ".mov", ".mp4", ".mpeg", ".mpg", ".mts", ".ogv", ".ts", ".webm", ".wmv"}

// isVideoFile reports whether a file is a video, by its first bytes or, for the QuickTime files phones write, which
// those don't name, by its extension.
func isVideoFile(path string, header []byte) bool {
	return strings.HasPrefix(http.DetectContentType(header), "video/") || slices.Contains(videoExtensions, strings.ToLower(filepath.Ext(path)))
}
