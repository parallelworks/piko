package piko

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/piko/serverapi"
	"golang.org/x/sync/semaphore"
)

const (
	videoFramesMax     = 20
	videoFramesDefault = 12
	videoFrameSize     = 768
	videoFrameSizeMin  = 160
	videoFrameSizeMax  = 1568
	videoReadTimeout   = 2 * time.Minute
)

// videoFormats are the containers cameras, phones and screen recorders write. None of them names another file, so
// a playlist or concat list saved under a video's name can't make ffmpeg read files the call was never allowed.
const videoFormats = "mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,avi,mpegts,mpeg,asf,flv,ogg"

// videoCodecs are the decoders ffmpeg and ffprobe may open: the common ones for pictures, sound and subtitles, so a
// file made for one of ffmpeg's rarely used decoders is refused rather than decoded. ffprobe opens a decoder for
// every stream, so a video's sound and subtitle decoders have to be here too.
var videoCodecs = strings.Join([]string{
	"h264", "hevc", "vp8", "vp9", "av1", "libdav1d", "libaom-av1", "mpeg4", "msmpeg4", "msmpeg4v2", "msmpeg4v3", "h263",
	"mpeg1video", "mpeg2video", "mjpeg", "prores", "theora", "vc1", "wmv1", "wmv2", "wmv3", "flv", "dnxhd", "qtrle", "png", "rawvideo",
	"aac", "aac_fixed", "aac_latm", "opus", "libopus", "vorbis", "libvorbis", "mp3", "mp3float", "mp2", "mp2float", "ac3", "ac3_fixed",
	"eac3", "flac", "alac", "amrnb", "amrwb", "libopencore_amrnb", "libopencore_amrwb", "wmav1", "wmav2", "adpcm_ima_qt",
	"pcm_s16le", "pcm_s16be", "pcm_s24le", "pcm_s24be", "pcm_s32le", "pcm_s32be", "pcm_f32le", "pcm_f32be", "pcm_u8", "pcm_mulaw", "pcm_alaw",
	"pcm_bluray", "pcm_dvd", "adpcm_ms", "adpcm_ima_wav", "dca", "truehd", "wmapro", "dvvideo",
	"mov_text", "subrip", "webvtt", "ass", "ssa", "pgssub", "dvdsub", "dvbsub", "cc_dec",
}, ",")

// videoRuns caps the ffmpeg and ffprobe processes all ReadVideo calls run at once, as each decodes on every core.
var videoRuns = semaphore.NewWeighted(4)

var errVideoChanged = errors.New("the file changed while it was being read")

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
		"One call returns at most %d frames. Returns frames only: it can't play the sound.", videoFramesMax)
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
	read := videoRead{tool: t, path: resolved, shown: args.Path, file: info}

	readCtx, cancel := context.WithTimeout(ctx, videoReadTimeout)
	defer cancel()
	probe, err := read.probe(readCtx)
	if err != nil {
		if slow, stopped := t.stopped(ctx, readCtx, args.Path); stopped != nil || slow != "" {
			return TextResult(slow), stopped
		}
		return TextResult(fmt.Sprintf("Error: %s is not a video ReadVideo can read: %s", args.Path, err)), nil
	}
	stretch, note := planVideoFrames(args, probe.duration)
	if stretch.count == 0 {
		return TextResult("Error: " + note), nil
	}

	starts, err := read.frameStarts(readCtx, probe, stretch.start, stretch.end)
	if err != nil {
		if slow, stopped := t.stopped(ctx, readCtx, args.Path); stopped != nil || slow != "" {
			return TextResult(slow), stopped
		}
		return TextResult(fmt.Sprintf("Error: ReadVideo could not read the frames of %s: %s", args.Path, err)), nil
	}
	picked, repeats := pickVideoFrames(stretch.times, starts)
	if len(picked) == 0 {
		return TextResult(fmt.Sprintf("Error: %s has no frame from %s to %s", args.Path, videoClock(stretch.start, 1), videoClock(stretch.end, 1))), nil
	}

	size := videoFrameSize
	if args.Size != nil {
		size = min(max(*args.Size, videoFrameSizeMin), videoFrameSizeMax)
	}
	frames := make([]videoFrame, len(picked))
	var wg sync.WaitGroup
	for i, at := range picked {
		wg.Go(func() { frames[i] = read.frame(readCtx, at, size) })
	}
	wg.Wait()
	if slow, stopped := t.stopped(ctx, readCtx, args.Path); stopped != nil || slow != "" {
		return TextResult(slow), stopped
	}
	return videoResult(args.Path, probe, stretch, frames, repeats, note), nil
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

// videoResult lists the frames read, each at the time it starts showing, with the images in the same order.
func videoResult(shown string, probe videoProbe, stretch videoStretch, frames []videoFrame, repeats int, note string) ToolResult {
	// Past ten frames a second, tenths no longer tell neighbouring frames apart.
	digits := 1
	if stretch.rate > 10 {
		digits = 2
	}
	var text strings.Builder
	fmt.Fprintf(&text, "%s is %s long, %d×%d", shown, videoClock(probe.duration, 1), probe.width, probe.height)
	if probe.audio {
		text.WriteString(", with sound this tool can't play")
	}
	fmt.Fprintf(&text, ". Frames from %s to %s, %s a second, attached below in order:\n", videoClock(stretch.start, 1), videoClock(stretch.end, 1), strconv.FormatFloat(stretch.rate, 'g', 3, 64))
	var images []ImageAttachment
	var missing []string
	failure := ""
	for _, f := range frames {
		if f.data == nil {
			missing = append(missing, videoClock(f.at, digits))
			failure = cmp.Or(failure, f.failure)
			continue
		}
		images = append(images, ImageAttachment{Mime: "image/jpeg", Data: f.data})
		fmt.Fprintf(&text, "Frame %d at %s\n", len(images), videoClock(f.at, digits))
	}
	if len(images) == 0 {
		return TextResult(fmt.Sprintf("Error: ReadVideo could not decode %s: %s", shown, failure))
	}
	if repeats > 0 {
		fmt.Fprintf(&text, "%d of the times asked for still showed a frame listed before it, as the video has no new frame there.\n", repeats)
	}
	if len(missing) > 0 {
		fmt.Fprintf(&text, "The frames at %s could not be decoded.\n", strings.Join(missing, ", "))
	}
	if note != "" {
		text.WriteString(note + "\n")
	}
	return ToolResult{Text: strings.TrimSuffix(text.String(), "\n"), Images: images}
}

// videoRead is one call's video: where it is, how the call named it, and the file the call was allowed to read.
type videoRead struct {
	tool  *ReadVideoTool
	path  string
	shown string
	file  os.FileInfo
}

type videoProbe struct {
	duration, start float64
	width, height   int
	audio           bool
}

var errVideoLength = errors.New("its length can't be read")

func (r videoRead) probe(ctx context.Context) (videoProbe, error) {
	out, log, err := r.run(ctx, r.tool.ffprobe, func(input string) []string {
		return []string{"-v", "level+error", "-protocol_whitelist", "file", "-format_whitelist", videoFormats, "-codec_whitelist", videoCodecs,
			"-show_entries", "format=duration,start_time:stream=codec_type,width,height,duration:stream_disposition=attached_pic:stream_side_data=rotation:stream_tags=DURATION", "-of", "json", input}
	})
	if err != nil {
		return videoProbe{}, errors.New(r.failure(log, err))
	}
	probe, err := parseVideoProbe(out)
	if !errors.Is(err, errVideoLength) {
		return probe, err
	}
	// A video written as a stream, as a browser's screen recorder writes one, stores no length, but its last frame ends there.
	out, log, err = r.run(ctx, r.tool.ffprobe, func(input string) []string {
		return []string{"-v", "level+error", "-protocol_whitelist", "file", "-format_whitelist", videoFormats, "-codec_whitelist", videoCodecs,
			"-select_streams", "v:0", "-show_entries", "packet=pts_time,duration_time", "-of", "csv=p=0", input}
	})
	if err != nil {
		return videoProbe{}, errors.New(r.failure(log, err))
	}
	for line := range strings.Lines(string(out)) {
		pts, length, _ := strings.Cut(strings.TrimSpace(line), ",")
		at, err := strconv.ParseFloat(pts, 64)
		if err != nil {
			continue
		}
		lasts, _ := strconv.ParseFloat(length, 64)
		probe.duration = max(probe.duration, at+lasts-probe.start)
	}
	if probe.duration <= 0 {
		return videoProbe{}, errVideoLength
	}
	return probe, nil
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
			Tags map[string]string `json:"tags"`
		} `json:"streams"`
		Format struct {
			Duration  string `json:"duration"`
			StartTime string `json:"start_time"`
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
			if streamDuration == "" || streamDuration == "N/A" {
				streamDuration = tagSeconds(s.Tags)
			}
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
	if start, err := strconv.ParseFloat(parsed.Format.StartTime, 64); err == nil && start > 0 {
		probe.start = start
	}
	// The picture's own length first: sound can run on past the last frame.
	for _, d := range []string{streamDuration, parsed.Format.Duration} {
		if seconds, err := strconv.ParseFloat(d, 64); err == nil && seconds > 0 && !math.IsInf(seconds, 0) {
			probe.duration = seconds
			return probe, nil
		}
	}
	return probe, errVideoLength
}

// tagSeconds is a stream's DURATION tag, as Matroska stores each stream's length, in seconds; "" when it has none.
func tagSeconds(tags map[string]string) string {
	for key, value := range tags {
		if !strings.EqualFold(key, "DURATION") && !strings.HasPrefix(strings.ToUpper(key), "DURATION-") {
			continue
		}
		parts := strings.Split(value, ":")
		if len(parts) != 3 {
			continue
		}
		hours, errH := strconv.Atoi(parts[0])
		minutes, errM := strconv.Atoi(parts[1])
		seconds, errS := strconv.ParseFloat(parts[2], 64)
		if errH == nil && errM == nil && errS == nil {
			return strconv.FormatFloat(float64(hours*3600+minutes*60)+seconds, 'f', -1, 64)
		}
	}
	return ""
}

// frameStarts are the times the video's frames from start to end begin, from its packets, without decoding. The read
// begins at the keyframe before start, so the frame already showing at start is among them; it runs a second past
// end, as frames are stored in decoding order, not the order they show in.
func (r videoRead) frameStarts(ctx context.Context, probe videoProbe, start, end float64) ([]float64, error) {
	interval := strconv.FormatFloat(start+probe.start, 'f', 6, 64) + "%" + strconv.FormatFloat(end+probe.start+1, 'f', 6, 64)
	out, log, err := r.run(ctx, r.tool.ffprobe, func(input string) []string {
		return []string{"-v", "level+error", "-protocol_whitelist", "file", "-format_whitelist", videoFormats, "-codec_whitelist", videoCodecs,
			"-select_streams", "v:0", "-read_intervals", interval, "-show_entries", "packet=pts_time,dts_time", "-of", "csv=p=0", input}
	})
	if err != nil {
		return nil, errors.New(r.failure(log, err))
	}
	var starts []float64
	for line := range strings.Lines(string(out)) {
		pts, dts, _ := strings.Cut(strings.TrimSpace(line), ",")
		at, err := strconv.ParseFloat(pts, 64)
		if err != nil {
			at, err = strconv.ParseFloat(dts, 64)
		}
		if err == nil {
			starts = append(starts, at-probe.start)
		}
	}
	slices.Sort(starts)
	return slices.Compact(starts), nil
}

// pickVideoFrames is the frame showing at each time: the last to start at or before it, or the first after it where
// none starts before. Each frame comes once; repeats counts the times that fell on a frame already picked.
func pickVideoFrames(times, starts []float64) (picked []float64, repeats int) {
	for _, t := range times {
		i, _ := slices.BinarySearch(starts, t+1e-6)
		var at float64
		switch {
		case i > 0:
			at = starts[i-1]
		case len(starts) > 0:
			at = starts[0]
		default:
			continue
		}
		if len(picked) > 0 && picked[len(picked)-1] == at {
			repeats++
			continue
		}
		picked = append(picked, at)
	}
	return picked, repeats
}

type videoFrame struct {
	at      float64
	data    []byte
	failure string
}

// frame is the frame that starts at a time, as a JPEG whose longest side is at most size. ffmpeg seeks to the first
// frame at or after the time it is given, so it is given a moment before, as the start read from the packets is rounded.
func (r videoRead) frame(ctx context.Context, at float64, size int) videoFrame {
	filters := fmt.Sprintf("scale=w='min(%d,iw)':h='min(%d,ih)':force_original_aspect_ratio=decrease:out_range=full,format=yuvj420p", size, size)
	out, log, err := r.run(ctx, r.tool.ffmpeg, func(input string) []string {
		return []string{"-nostdin", "-hide_banner", "-loglevel", "level+error",
			"-protocol_whitelist", "file", "-format_whitelist", videoFormats, "-codec_whitelist", videoCodecs,
			"-ss", strconv.FormatFloat(max(at-0.0005, 0), 'f', 6, 64), "-i", input,
			"-frames:v", "1", "-an", "-sn", "-dn", "-vf", filters, "-c:v", "mjpeg", "-q:v", "4", "-f", "image2pipe", "pipe:1"}
	})
	if err != nil || len(out) == 0 {
		return videoFrame{at: at, failure: r.failure(log, err)}
	}
	return videoFrame{at: at, data: out}
}

// run runs ffmpeg or ffprobe on the video, returning its output and its log. It reads the video through a descriptor
// opened as ReadFile opens a file, and only while it is still the file the call was allowed to read, so a link swapped
// in since can't send it to another file. Windows passes no descriptor, so there it names the path. Each run opens its
// own, as two runs sharing one would share where it reads.
func (r videoRead) run(ctx context.Context, program string, args func(input string) []string) ([]byte, string, error) {
	if err := videoRuns.Acquire(ctx, 1); err != nil {
		return nil, "", err
	}
	defer videoRuns.Release(1)
	input := "file:" + r.path
	var inherited []*os.File
	if runtime.GOOS != "windows" {
		f, err := r.open()
		if err != nil {
			return nil, "", err
		}
		defer f.Close()
		inherited, input = []*os.File{f}, "file:/dev/fd/3"
	}
	cmd := exec.CommandContext(ctx, program, args(input)...)
	cmd.ExtraFiles = inherited
	cmd.Dir = r.tool.workspace
	cmd.Env = childEnv()
	var log bytes.Buffer
	cmd.Stderr = &log
	out, err := cmd.Output()
	return out, log.String(), err
}

func (r videoRead) open() (*os.File, error) {
	f, err := openReadFile(r.tool.workspace, "", r.path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !os.SameFile(info, r.file) {
		f.Close()
		return nil, cmp.Or(err, errVideoChanged)
	}
	return f, nil
}

var (
	ffmpegCodecRefused = regexp.MustCompile(`Codec \(([^)]+)\) not on whitelist`)
	ffmpegLogTags      = regexp.MustCompile(`^(\[[^\]]*\] )+`)
)

// failure says why ffmpeg or ffprobe read nothing, in terms of the video rather than of ffmpeg's options and descriptors.
func (r videoRead) failure(log string, err error) string {
	if m := ffmpegCodecRefused.FindStringSubmatch(log); m != nil {
		return fmt.Sprintf("it holds %s, which ReadVideo doesn't decode", m[1])
	}
	if strings.Contains(log, "Format not on whitelist") {
		return "it isn't in a video format ReadVideo reads"
	}
	lines := strings.Split(strings.TrimSpace(log), "\n")
	for _, line := range slices.Backward(lines) {
		if strings.Contains(line, "[error]") || strings.Contains(line, "[fatal]") {
			line = strings.TrimSpace(ffmpegLogTags.ReplaceAllString(line, ""))
			return strings.NewReplacer("file:/dev/fd/3: ", "", "file:/dev/fd/3", r.shown, "file:"+r.path, r.shown).Replace(line)
		}
	}
	if err != nil {
		return err.Error()
	}
	return "it holds no frame there"
}

type videoStretch struct {
	start, end, rate float64
	count            int
	times            []float64
}

// planVideoFrames places the frames a call takes, each in the middle of an equal part of its stretch, so none is a cut
// at either end. A note says what was changed to fit the video and the frame limit, or why no frame can be taken.
func planVideoFrames(args readVideoArgs, duration float64) (videoStretch, string) {
	s := videoStretch{end: duration}
	var notes []string
	if args.Start != nil {
		s.start = max(*args.Start, 0)
	}
	if args.End != nil {
		s.end = *args.End
	}
	if s.end > duration {
		s.end = duration
		notes = append(notes, fmt.Sprintf("The video ends at %s.", videoClock(duration, 1)))
	}
	if s.start >= s.end {
		return videoStretch{}, fmt.Sprintf("the stretch asked for holds no frames; start must come before end, inside the video, which is %s long", videoClock(duration, 1))
	}
	span := s.end - s.start
	frames := min(float64(videoFramesDefault), math.Ceil(span))
	if args.FPS != nil && *args.FPS > 0 {
		frames = span * *args.FPS
	}
	if frames > videoFramesMax {
		frames = videoFramesMax
		notes = append(notes, fmt.Sprintf("That rate needs more than %d frames, the most one call takes; ask for a shorter stretch to look closer.", videoFramesMax))
	}
	s.count = max(1, int(math.Round(frames)))
	s.rate = float64(s.count) / span
	step := span / float64(s.count)
	for k := range s.count {
		s.times = append(s.times, s.start+(float64(k)+0.5)*step)
	}
	return s, strings.Join(notes, " ")
}

// videoClock is a time in a video as m:ss with digits places of a second, or h:mm:ss past an hour.
func videoClock(seconds float64, digits int) string {
	scale := int(math.Pow10(digits))
	parts := int(math.Round(max(seconds, 0) * float64(scale)))
	clock := fmt.Sprintf("%02d.%0*d", parts/scale%60, digits, parts%scale)
	minutes := parts / scale / 60
	if minutes < 60 {
		return fmt.Sprintf("%d:%s", minutes, clock)
	}
	return fmt.Sprintf("%d:%02d:%s", minutes/60, minutes%60, clock)
}

var (
	videoExtensions = []string{".3gp", ".avi", ".flv", ".m2ts", ".m4v", ".mkv", ".mov", ".mp4", ".mpeg", ".mpg", ".mts", ".ogv", ".ts", ".webm", ".wmv"}
	// Sound files whose first bytes read as a video's: an .m4a is an MP4 holding only sound.
	audioExtensions = []string{".aac", ".flac", ".m4a", ".m4b", ".mp3", ".oga", ".ogg", ".opus", ".wav", ".weba"}
)

// isVideoFile reports whether a file is a video, by its first bytes or, for the QuickTime files phones write, which
// those don't name, by its extension.
func isVideoFile(path string, header []byte) bool {
	ext := strings.ToLower(filepath.Ext(path))
	if slices.Contains(audioExtensions, ext) {
		return false
	}
	return strings.HasPrefix(http.DetectContentType(header), "video/") || slices.Contains(videoExtensions, ext)
}
