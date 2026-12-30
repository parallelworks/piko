package piko

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

	"github.com/parallelworks/piko/internal/env"
	"github.com/parallelworks/piko/internal/fspath"
	"github.com/parallelworks/piko/internal/modelimage"
	"github.com/parallelworks/piko/internal/pathguard"
	"github.com/parallelworks/piko/internal/regularfile"
	"github.com/parallelworks/piko/internal/textutil"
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
// MPEG-PS (.mpg, .vob) is left out: ffprobe flags none of its keyframes after the first, and ffmpeg's seek into one
// lands past the keyframe asked for, so the frame shown under a time can't be guaranteed to be the one at that time.
const videoFormats = "mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,avi,mpegts,asf,flv,ogg"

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

// videoScanLead is how long in seconds before a stretch the video's packets are read from, so the keyframe before each
// frame's time has been read too: longer than the keyframe interval of the videos met in practice.
const videoScanLead = 10

// videoTSKeyframeLead is how long in seconds before a keyframe MPEG-TS is asked to seek to, as its seek lands on the
// first keyframe at or after the time asked for, so a keyframe itself can be passed over when its time is rounded.
const videoTSKeyframeLead = 0.5

var errVideoChanged = errors.New("the file changed while it was being read")

// ReadVideoTool shows the model frames of a video, from the stretch it chooses at the rate it chooses, which ffmpeg decodes.
type ReadVideoTool struct {
	workspace string
	access    *workspaceAccess
	ffmpeg    string
	ffprobe   string
}

// readVideoArgs takes what OpenAI's video_read tool asks for, by its names: a stretch in seconds with the end
// exclusive, a frame rate, a size and an optional crop. See the Responses API guide "Video understanding".
type readVideoArgs struct {
	Path         string     `json:"path"`
	StartSeconds *float64   `json:"start_seconds,omitempty"`
	EndSeconds   *float64   `json:"end_seconds,omitempty"`
	FPS          *float64   `json:"fps,omitempty"`
	Size         *int       `json:"size,omitempty"`
	Crop         *videoCrop `json:"crop,omitempty"`
}

// videoCrop is the rectangle of each frame, as shown, to keep before it is scaled, in pixels from the frame's top left.
type videoCrop struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// videoReaders are the ffmpeg and ffprobe ReadVideo runs; they require secure descriptor passing.
func videoReaders() (ffmpeg, ffprobe string, ok bool) {
	if runtime.GOOS == "windows" {
		return "", "", false
	}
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
	return fmt.Sprintf("Look at a video file. Returns frames from the stretch you choose, at the rate you choose, each labelled with its time in seconds. "+
		"Start with the whole video, then ask for a shorter stretch at a higher fps or size, or a crop, to look closer. "+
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
			"start_seconds": map[string]any{
				"type":        "number",
				"description": "Where the stretch starts, in seconds from the start of the video (default 0)",
			},
			"end_seconds": map[string]any{
				"type":        "number",
				"description": "Where the stretch ends, in seconds; the end itself isn't included (default the end of the video)",
			},
			"fps": map[string]any{
				"type":        "number",
				"description": fmt.Sprintf("Frames per second to take across the stretch (default about one a second, at most %d frames)", videoFramesDefault),
			},
			"size": map[string]any{
				"type":        "integer",
				"description": fmt.Sprintf("Longest side of each frame returned, in pixels, %d to %d (default %d); larger shows finer detail and uses more context", videoFrameSizeMin, videoFrameSizeMax, videoFrameSize),
			},
			"crop": map[string]any{
				"type":        "object",
				"description": "Rectangle of the frame to keep, before it is scaled to size, to read small text or one corner. It must lie inside the frame, whose width and height the result reports.",
				"properties": map[string]any{
					"x":      map[string]any{"type": "integer", "description": "Left edge, in pixels from the frame's left (default 0)"},
					"y":      map[string]any{"type": "integer", "description": "Top edge, in pixels from the frame's top (default 0)"},
					"width":  map[string]any{"type": "integer", "description": "Width in pixels"},
					"height": map[string]any{"type": "integer", "description": "Height in pixels"},
				},
				"required": []string{"width", "height"},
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
	if runtime.GOOS == "windows" {
		return ToolResult{}, errors.New("ReadVideo requires secure file-descriptor access, which is unavailable on Windows")
	}
	args, err := parseArgs[readVideoArgs](rawArgs)
	if err != nil {
		return ToolResult{}, err
	}
	if args.Path == "" {
		return ToolResult{}, errors.New("path is required")
	}

	resolved, err := fspath.ResolveSandboxed(t.workspace, args.Path)
	if deny := t.access.denyPath(t.workspace, pathguard.Read, args.Path, resolved); deny != "" {
		return TextResult(deny), nil
	}
	deny, escaped, err := t.access.askPath(ctx, t.Name(), rawArgs, t.workspace, pathguard.Read, args.Path, resolved, err)
	if deny != "" || err != nil {
		return TextResult(deny), err
	}
	if escaped != nil {
		if deny, err := t.access.authorize(ctx, t.Name(), rawArgs, resolved, pathguard.Read); deny != "" || err != nil {
			return TextResult(deny), err
		}
	}
	f, err := openVideoFile(ctx, t.workspace, resolved)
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
	crop, err := args.cropWithin(probe)
	if err != nil {
		return TextResult("Error: " + err.Error()), nil
	}
	stretch, note := planVideoFrames(args, probe.duration)
	if stretch.count == 0 {
		return TextResult("Error: " + note), nil
	}

	picked, repeats, err := read.pickFrames(readCtx, probe, stretch)
	if err != nil {
		if slow, stopped := t.stopped(ctx, readCtx, args.Path); stopped != nil || slow != "" {
			return TextResult(slow), stopped
		}
		return TextResult(fmt.Sprintf("Error: ReadVideo could not read the frames of %s: %s", args.Path, err)), nil
	}
	if len(picked) == 0 {
		return TextResult(fmt.Sprintf("Error: %s has no frame between %s and %s seconds", args.Path, videoSeconds(stretch.start, 1), videoSeconds(stretch.end, 1))), nil
	}

	size := videoFrameSize
	if args.Size != nil {
		size = min(max(*args.Size, videoFrameSizeMin), videoFrameSizeMax)
	}
	frames := make([]videoFrame, len(picked))
	var wg sync.WaitGroup
	for i, picked := range picked {
		wg.Go(func() { frames[i] = read.frame(readCtx, probe, picked, size, crop) })
	}
	wg.Wait()
	if slow, stopped := t.stopped(ctx, readCtx, args.Path); stopped != nil || slow != "" {
		return TextResult(slow), stopped
	}
	return videoResult(args.Path, probe, stretch, crop, frames, repeats, note), nil
}

// cropWithin is the rectangle of each frame to keep, nil for the whole frame, or why the one asked for names no part of it.
func (a readVideoArgs) cropWithin(probe videoProbe) (*videoCrop, error) {
	if a.Crop == nil {
		return nil, nil
	}
	c := *a.Crop
	// Checked without sums, which numbers large enough overflow.
	if c.X < 0 || c.Y < 0 || c.X >= probe.width || c.Y >= probe.height || c.Width <= 0 || c.Height <= 0 ||
		c.Width > probe.width-c.X || c.Height > probe.height-c.Y {
		return nil, fmt.Errorf("crop must be a rectangle inside the %d×%d frame: x and y start at 0, and width and height are its pixels", probe.width, probe.height)
	}
	return &c, nil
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
func videoResult(shown string, probe videoProbe, stretch videoStretch, crop *videoCrop, frames []videoFrame, repeats int, note string) ToolResult {
	// Past ten frames a second, tenths no longer tell neighbouring frames apart.
	digits := 1
	if stretch.rate > 10 {
		digits = 2
	}
	var text strings.Builder
	fmt.Fprintf(&text, "%s is %s seconds long, %d×%d, %s fps", shown, videoSeconds(probe.duration, 1), probe.width, probe.height, videoFPS(probe.fps))
	if probe.audio {
		text.WriteString(", with sound this tool can't play")
	}
	fmt.Fprintf(&text, ". Frames from %s to %s seconds (end exclusive) at %s fps", videoSeconds(stretch.start, 1), videoSeconds(stretch.end, 1), strconv.FormatFloat(stretch.rate, 'g', 3, 64))
	if crop != nil {
		fmt.Fprintf(&text, ", each cropped to %d×%d at x %d, y %d before scaling", crop.Width, crop.Height, crop.X, crop.Y)
	}
	text.WriteString(", attached below in order:\n")
	var images []modelimage.Attachment
	var missing []string
	failure := ""
	for _, f := range frames {
		if f.data == nil {
			missing = append(missing, videoSeconds(f.at, digits))
			failure = cmp.Or(failure, f.failure)
			continue
		}
		images = append(images, modelimage.Attachment{Mime: "image/jpeg", Data: f.data})
		fmt.Fprintf(&text, "Frame %d at %ss\n", len(images), videoSeconds(f.at, digits))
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
	fps             float64
	width, height   int
	stream          int
	audio           bool
	// seekLead is how long before a keyframe ffmpeg is asked to seek to in this container; see videoTSKeyframeLead.
	seekLead float64
}

// videoRate is a frame rate as ffprobe writes it, such as "30000/1001"; 0 when it names none.
func videoRate(rate string) float64 {
	num, den, ok := strings.Cut(rate, "/")
	if !ok {
		den = "1"
	}
	n, errN := strconv.ParseFloat(num, 64)
	d, errD := strconv.ParseFloat(den, 64)
	if errN != nil || errD != nil || n <= 0 || d <= 0 {
		return 0
	}
	return n / d
}

var errVideoLength = errors.New("its length can't be read")

func (r videoRead) probe(ctx context.Context) (videoProbe, error) {
	out, log, err := r.output(ctx, r.tool.ffprobe, func(input string) []string {
		return []string{"-v", "level+error", "-protocol_whitelist", "file", "-format_whitelist", videoFormats, "-codec_whitelist", videoCodecs,
			"-show_entries", "format=duration,start_time,format_name:stream=index,codec_type,width,height,duration,r_frame_rate,avg_frame_rate:stream_disposition=attached_pic:stream_side_data_list:stream_tags=DURATION", "-of", "json", input}
	})
	if err != nil {
		return videoProbe{}, errors.New(r.failure(log, err))
	}
	probe, err := parseVideoProbe(out)
	if !errors.Is(err, errVideoLength) {
		return probe, err
	}
	// A video written as a stream, as a browser's screen recorder writes one, stores no length, but its last frame ends there.
	log, err = r.run(ctx, r.tool.ffprobe, func(input string) []string {
		return []string{"-v", "level+error", "-protocol_whitelist", "file", "-format_whitelist", videoFormats, "-codec_whitelist", videoCodecs,
			"-select_streams", strconv.Itoa(probe.stream), "-show_entries", "packet=pts_time,duration_time", "-of", "csv=p=0", input}
	}, func(out io.Reader) error {
		return scanVideoPackets(out, func(pts, length, _ string) {
			at, err := strconv.ParseFloat(pts, 64)
			if err != nil || math.IsNaN(at) || math.IsInf(at, 0) {
				return
			}
			lasts, _ := strconv.ParseFloat(length, 64)
			if math.IsNaN(lasts) || math.IsInf(lasts, 0) {
				lasts = 0
			}
			probe.duration = max(probe.duration, at+lasts-probe.start)
		})
	})
	if err != nil {
		return videoProbe{}, errors.New(r.failure(log, err))
	}
	if probe.duration <= 0 {
		return videoProbe{}, errVideoLength
	}
	return probe, nil
}

func parseVideoProbe(out []byte) (videoProbe, error) {
	var parsed struct {
		Streams []struct {
			Index        int    `json:"index"`
			CodecType    string `json:"codec_type"`
			Width        int    `json:"width"`
			Height       int    `json:"height"`
			Duration     string `json:"duration"`
			RFrameRate   string `json:"r_frame_rate"`
			AvgFrameRate string `json:"avg_frame_rate"`
			Disposition  struct {
				AttachedPic int `json:"attached_pic"`
			} `json:"disposition"`
			SideData []struct {
				Rotation float64 `json:"rotation"`
			} `json:"side_data_list"`
			Tags map[string]string `json:"tags"`
		} `json:"streams"`
		Format struct {
			Duration   string `json:"duration"`
			StartTime  string `json:"start_time"`
			FormatName string `json:"format_name"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return videoProbe{}, fmt.Errorf("unreadable ffprobe output: %w", err)
	}
	var probe videoProbe
	streamDuration := ""
	for name := range strings.SplitSeq(parsed.Format.FormatName, ",") {
		if name == "mpegts" {
			probe.seekLead = videoTSKeyframeLead
		}
	}
	for _, s := range parsed.Streams {
		switch {
		case s.CodecType == "audio":
			probe.audio = true
		case s.CodecType == "video" && s.Disposition.AttachedPic == 0 && probe.width == 0:
			probe.width, probe.height, streamDuration = s.Width, s.Height, s.Duration
			probe.stream = s.Index
			// The average rate comes first: a screen recording stores a frame only when the screen changes, so its
			// nominal rate is no guide to how many frames there are.
			probe.fps = cmp.Or(videoRate(s.AvgFrameRate), videoRate(s.RFrameRate))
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

// pickFrames keeps only the frame showing at each requested time, regardless of how many packets the video holds.
// The read begins videoScanLead before start and runs a second past end, as packets arrive in decoding order, so the
// keyframe before each frame's time has been read too: ffprobe's seek lands wherever its container's does.
func (r videoRead) pickFrames(ctx context.Context, probe videoProbe, stretch videoStretch) ([]videoFrame, int, error) {
	// A stretch opening the video is read from the very start, as a seek to its first timestamp lands past the first
	// keyframe in MPEG-TS, where it is judged by decoding time and the first keyframe's is earlier than its picture's.
	interval := "0"
	if from := max(stretch.start-videoScanLead, 0); from > 0 {
		interval = strconv.FormatFloat(from+probe.start, 'f', 6, 64)
	}
	interval += "%" + strconv.FormatFloat(stretch.end+probe.start+1, 'f', 6, 64)
	picker := newVideoFramePicker(stretch.times)
	log, err := r.run(ctx, r.tool.ffprobe, func(input string) []string {
		return []string{"-v", "level+error", "-protocol_whitelist", "file", "-format_whitelist", videoFormats, "-codec_whitelist", videoCodecs,
			"-select_streams", strconv.Itoa(probe.stream), "-read_intervals", interval, "-show_entries", "packet=pts_time,dts_time,flags", "-of", "csv=p=0", input}
	}, func(out io.Reader) error {
		return scanVideoPackets(out, func(pts, dts, flags string) {
			at, err := strconv.ParseFloat(pts, 64)
			if err != nil {
				at, err = strconv.ParseFloat(dts, 64)
			}
			if err == nil {
				picker.add(at-probe.start, strings.Contains(flags, "K"))
			}
		})
	})
	if err != nil {
		return nil, 0, errors.New(r.failure(log, err))
	}
	picked, repeats := picker.frames()
	return picked, repeats, nil
}

// scanVideoPackets visits each packet's comma-separated fields, as ffprobe writes them.
func scanVideoPackets(out io.Reader, visit func(first, second, third string)) error {
	scanner := bufio.NewScanner(out)
	for scanner.Scan() {
		first, rest, _ := strings.Cut(strings.TrimSpace(scanner.Text()), ",")
		second, rest, _ := strings.Cut(rest, ",")
		third, _, _ := strings.Cut(rest, ",")
		visit(first, second, third)
	}
	return scanner.Err()
}

// Packets need not arrive in presentation order, so each requested time retains its greatest preceding timestamp, and
// the keyframes read are kept for the frame reads to start at.
type videoFramePicker struct {
	times, starts []float64
	keys          []float64
	first         float64
}

func newVideoFramePicker(times []float64) videoFramePicker {
	p := videoFramePicker{times: times, starts: make([]float64, len(times)), first: math.Inf(1)}
	for i := range p.starts {
		p.starts[i] = math.Inf(-1)
	}
	return p
}

func (p *videoFramePicker) add(at float64, key bool) {
	if math.IsNaN(at) || math.IsInf(at, 0) {
		return
	}
	p.first = min(p.first, at)
	if key {
		p.keys = append(p.keys, at)
	}
	for i, t := range p.times {
		if at <= t+1e-6 {
			p.starts[i] = max(p.starts[i], at)
		}
	}
}

// keyframeBefore is the last keyframe at or before a time among the packets read, or NaN when none was.
func (p videoFramePicker) keyframeBefore(at float64) float64 {
	key := math.NaN()
	for _, k := range p.keys {
		if k <= at+1e-6 && (math.IsNaN(key) || k > key) {
			key = k
		}
	}
	return key
}

// frames is the frame showing at each requested time, with the keyframe its read starts at, and how many requested
// times still showed a frame listed before them.
func (p videoFramePicker) frames() (picked []videoFrame, repeats int) {
	if math.IsInf(p.first, 1) {
		return nil, 0
	}
	for _, at := range p.starts {
		if math.IsInf(at, -1) {
			at = p.first
		}
		if len(picked) > 0 && picked[len(picked)-1].at == at {
			repeats++
			continue
		}
		picked = append(picked, videoFrame{at: at, key: p.keyframeBefore(at)})
	}
	return picked, repeats
}

type videoFrame struct {
	at      float64
	key     float64
	data    []byte
	failure string
}

// frame is the frame that starts at its time, as a JPEG whose longest side is at most size, keeping crop when one was
// asked for: ffmpeg turns a phone's video upright before the filters, so a crop is in the frame as shown.
//
// The run decodes from the keyframe before the time, as where an input seek lands differs by container: MP4 and Matroska
// land on the keyframe at or before the time asked for and MPEG-TS on the first at or after it, which lands past the
// keyframe itself unless asked for one videoTSKeyframeLead earlier. The frame itself is chosen by its own timestamp,
// kept unshifted with -copyts, and ffmpeg's own dropping is switched off, as it drops by its seek time rather than the
// frame's, and presents the frame it lands on as time zero in MPEG-TS. With no keyframe known before a frame, as in a
// video with keyframes further apart than videoScanLead, the run decodes from the start, the one place a seek to is
// surely before it. No seek is asked for the keyframe at the start: ffmpeg's seek to zero fails on AVI and FLV and
// drops the first frame.
func (r videoRead) frame(ctx context.Context, probe videoProbe, frame videoFrame, size int, crop *videoCrop) videoFrame {
	filters := ""
	if crop != nil {
		filters = fmt.Sprintf("crop=%d:%d:%d:%d,", crop.Width, crop.Height, crop.X, crop.Y)
	}
	filters += fmt.Sprintf("scale=w='min(%d,iw)':h='min(%d,ih)':force_original_aspect_ratio=decrease:out_range=full,format=yuvj420p", size, size)
	from := 0.0
	if !math.IsNaN(frame.key) {
		from = frame.key - probe.seekLead
	}
	seek := []string{"-noaccurate_seek", "-copyts"}
	if from > 0 {
		seek = append(seek, "-ss", strconv.FormatFloat(from, 'f', 6, 64))
	}
	// A moment before the time, as the start read from the packets is rounded.
	threshold := strconv.FormatFloat(probe.start+frame.at-0.0005, 'f', 6, 64)
	out, log, err := r.output(ctx, r.tool.ffmpeg, func(input string) []string {
		return slices.Concat([]string{"-nostdin", "-hide_banner", "-loglevel", "level+error",
			"-protocol_whitelist", "file", "-format_whitelist", videoFormats, "-codec_whitelist", videoCodecs},
			seek, []string{"-i", input,
				"-map", "0:" + strconv.Itoa(probe.stream), "-frames:v", "1", "-an", "-sn", "-dn",
				"-vf", "select='gte(t," + threshold + ")'," + filters,
				"-c:v", "mjpeg", "-q:v", "4", "-f", "image2pipe", "pipe:1"})
	})
	if err != nil || len(out) == 0 {
		return videoFrame{at: frame.at, failure: r.failure(log, err)}
	}
	return videoFrame{at: frame.at, data: out}
}

func (r videoRead) output(ctx context.Context, program string, args func(input string) []string) ([]byte, string, error) {
	var out []byte
	log, err := r.run(ctx, program, args, func(reader io.Reader) error {
		var err error
		out, err = io.ReadAll(io.LimitReader(reader, modelimage.MaxBytes+1))
		if len(out) > modelimage.MaxBytes {
			return errors.New("video command output exceeds the image size limit")
		}
		return err
	})
	return out, log, err
}

// Each run opens its own checked descriptor: sharing one would share its position. There is no pathname fallback
// on platforms without descriptor passing, as a pathname can change after approval.
func (r videoRead) run(ctx context.Context, program string, args func(input string) []string, consume func(io.Reader) error) (string, error) {
	if runtime.GOOS == "windows" {
		return "", errors.New("ReadVideo requires secure file-descriptor access, which is unavailable on Windows")
	}
	if err := videoRuns.Acquire(ctx, 1); err != nil {
		return "", err
	}
	defer videoRuns.Release(1)
	f, err := r.open(ctx)
	if err != nil {
		return "", err
	}
	defer f.Close()
	cmd := exec.CommandContext(ctx, program, args("file:/dev/fd/3")...)
	cmd.ExtraFiles = []*os.File{f}
	cmd.Dir = r.tool.workspace
	cmd.Env = env.Child()
	var log textutil.BoundedOutput
	cmd.Stderr = &log
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	readErr := consume(stdout)
	if readErr != nil {
		_ = cmd.Cancel()
	}
	err = cmd.Wait()
	return string(log.Bytes()), cmp.Or(readErr, err)
}

// openVideoFile leaves what it opened for its caller to check, as a pipe put at the path doesn't hold it.
func openVideoFile(ctx context.Context, workspace, resolved string) (*os.File, error) {
	return regularfile.OpenUnchecked(ctx, func(flag int) (*os.File, error) {
		return openReadFileFlags(workspace, "", resolved, flag)
	})
}

func (r videoRead) open(ctx context.Context) (*os.File, error) {
	f, err := openVideoFile(ctx, r.tool.workspace, r.path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	// A file deleted and replaced can get its old inode number back, which SameFile alone accepts.
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(info, r.file) {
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
// at either end; OpenAI's video_read instead samples from start_seconds at its rate. A note says what was changed to
// fit the video and the frame limit, or why no frame can be taken.
func planVideoFrames(args readVideoArgs, duration float64) (videoStretch, string) {
	s := videoStretch{end: duration}
	var notes []string
	if args.StartSeconds != nil {
		s.start = max(*args.StartSeconds, 0)
	}
	if args.EndSeconds != nil {
		s.end = *args.EndSeconds
	}
	if s.end > duration {
		s.end = duration
		notes = append(notes, fmt.Sprintf("The video ends at %s seconds.", videoSeconds(duration, 1)))
	}
	if s.start >= s.end {
		return videoStretch{}, fmt.Sprintf("the stretch asked for holds no frames; start_seconds must come before end_seconds, inside the video, which is %s seconds long", videoSeconds(duration, 1))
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

// videoSeconds is a time in a video, in seconds with digits places of a second, as the calls name them.
func videoSeconds(seconds float64, digits int) string {
	scale := math.Pow10(digits)
	return strconv.FormatFloat(math.Round(max(seconds, 0)*scale)/scale, 'f', digits, 64)
}

// videoFPS is a frame rate in frames a second, to a hundredth: 30, 29.97 or 7.5.
func videoFPS(rate float64) string {
	return strconv.FormatFloat(math.Round(rate*100)/100, 'f', -1, 64)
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
