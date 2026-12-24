// Package gocache is a sandboxed go command's build cache, over the GOCACHEPROG protocol: it answers from the sandbox's cache, then from the user's, which it only reads, and writes the sandbox's alone.
package gocache

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/piko/internal/env"
)

// UserDir is the build cache the user's own go commands keep on disk, or "" where they keep none or use a GOCACHEPROG.
func UserDir() string {
	dir := setting("GOCACHE")
	if dir == "" {
		base, err := os.UserCacheDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(base, "go-build")
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() || !filepath.IsAbs(dir) || setting("GOCACHEPROG") != "" {
		return ""
	}
	return dir
}

// setting is what the user's go commands take for name: the environment's value or, where that is empty, the one go env -w wrote.
func setting(name string) string {
	if v, _ := env.Lookup(name); v != "" {
		return v
	}
	path, _ := env.Lookup("GOENV")
	if path == "off" {
		return ""
	}
	if path == "" {
		config, err := os.UserConfigDir()
		if err != nil {
			return ""
		}
		path = filepath.Join(config, "go", "env")
	}
	data, _ := os.ReadFile(path)
	var value string
	for line := range strings.Lines(string(data)) {
		if v, ok := strings.CutPrefix(line, name+"="); ok {
			value = strings.TrimRight(v, "\r\n")
		}
	}
	return value
}

// Main serves the go command that started this process, with the caches in args: the sandbox's and the user's.
func Main(args []string) error {
	if len(args) != 2 {
		return errors.New("go-cache takes two folders")
	}
	dir, from := args[0], args[1]
	// A command that moved GOCACHE wants a cache of its own.
	if moved, _ := env.Lookup("GOCACHE"); moved != "" && moved != dir {
		dir, from = moved, ""
	}
	return Serve(dir, from, os.Stdin, os.Stdout)
}

// request and response mirror cmd/go/internal/cacheprog, which only the go command can import.
type request struct {
	ID       int64
	Command  string
	ActionID []byte
	BodySize int64
}

type response struct {
	ID            int64
	Err           string     `json:",omitempty"`
	KnownCommands []string   `json:",omitempty"`
	Miss          bool       `json:",omitempty"`
	OutputID      []byte     `json:",omitempty"`
	Size          int64      `json:",omitempty"`
	Time          *time.Time `json:",omitempty"`
	DiskPath      string     `json:",omitempty"`
}

type cache struct{ dir, from string }

// entry is what an action's file records: the output it made, named by its content's SHA-256.
type entry struct {
	output [sha256.Size]byte
	size   int64
	time   time.Time
}

// Serve answers a go command until it closes the cache or in ends. dir is the cache it writes, and from the one it reads what dir lacks from, or "" for none.
func Serve(dir, from string, in io.Reader, out io.Writer) error {
	c := &cache{dir: dir, from: from}
	enc := json.NewEncoder(out)
	var mu sync.Mutex
	reply := func(r response) {
		mu.Lock()
		defer mu.Unlock()
		_ = enc.Encode(r)
	}
	reply(response{KnownCommands: []string{"get", "put", "close"}})
	var gets sync.WaitGroup
	defer gets.Wait()
	r := bufio.NewReaderSize(in, 1<<16)
	for {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var req request
		if err := json.Unmarshal(line, &req); err != nil {
			return fmt.Errorf("read request: %w", err)
		}
		switch {
		case req.Command == "close":
			gets.Wait()
			c.trim(time.Now())
			reply(response{ID: req.ID})
			return nil
		case len(req.ActionID) != sha256.Size:
			return fmt.Errorf("%s request with a %d-byte action ID", req.Command, len(req.ActionID))
		case req.Command == "get":
			gets.Go(func() { reply(c.get(req)) })
		case req.Command == "put":
			resp, err := c.put(req, r)
			if err != nil {
				return fmt.Errorf("read body: %w", err)
			}
			reply(resp)
		default:
			return fmt.Errorf("unknown request %q", req.Command)
		}
	}
}

func (c *cache) get(req request) response {
	action := hex.EncodeToString(req.ActionID)
	e, path, ok := lookup(c.dir, action)
	if ok {
		markUsed(file(c.dir, action, "a"))
		markUsed(file(c.dir, hex.EncodeToString(e.output[:]), "d"))
	} else if c.from != "" {
		e, path, ok = c.take(action)
	}
	if !ok {
		return response{ID: req.ID, Miss: true}
	}
	return response{ID: req.ID, OutputID: e.output[:], Size: e.size, Time: &e.time, DiskPath: path}
}

// put stores the body that follows req in r. Its error is one reading r, past which no request can be read.
func (c *cache) put(req request, r *bufio.Reader) (response, error) {
	body := io.Reader(bytes.NewReader(nil))
	if req.BodySize > 0 {
		if _, err := r.ReadSlice('"'); err != nil {
			return response{}, err
		}
		body = base64.NewDecoder(base64.StdEncoding, io.LimitReader(r, int64(base64.StdEncoding.EncodedLen(int(req.BodySize)))))
	}
	resp := response{ID: req.ID}
	if path, err := c.store(hex.EncodeToString(req.ActionID), req.BodySize, body); err != nil {
		resp.Err = err.Error()
	} else {
		resp.DiskPath = path
	}
	if req.BodySize > 0 {
		// What a failed write left of the body would be read as the next request.
		if _, err := io.Copy(io.Discard, body); err != nil {
			return response{}, err
		}
		if _, err := r.ReadSlice('\n'); err != nil {
			return response{}, err
		}
	}
	return resp, nil
}

func (c *cache) store(action string, size int64, body io.Reader) (string, error) {
	tmp := c.temp(action)
	defer os.Remove(tmp)
	h := sha256.New()
	n, err := write(tmp, 0o666, io.TeeReader(body, h))
	if err != nil {
		return "", err
	}
	if n != size {
		return "", fmt.Errorf("body is %d bytes, not %d", n, size)
	}
	e := entry{output: [sha256.Size]byte(h.Sum(nil)), size: n, time: time.Now()}
	path, ok := c.output(e)
	if !ok {
		if err := os.Rename(tmp, path); err != nil {
			return "", err
		}
	}
	return path, c.record(action, e)
}

// take brings action's entry from the user's cache into the sandbox's, so that it stays when the user's is trimmed.
func (c *cache) take(action string) (entry, string, bool) {
	e, src, ok := lookup(c.from, action)
	if !ok || isTestResult(src, e.size) {
		return entry{}, "", false
	}
	path, ok := c.output(e)
	if !ok {
		tmp := c.temp(action)
		defer os.RemoveAll(tmp)
		dst := tmp
		// A folder holds a program go run or go tool built, under the program's own name.
		if program := filepath.Base(src); program != filepath.Base(path) {
			if err := os.Mkdir(tmp, 0o777); err != nil {
				return entry{}, "", false
			}
			dst, path = filepath.Join(tmp, program), filepath.Join(path, program)
		}
		if cloneOrCopy(dst, src) != nil || !e.matches(dst) {
			return entry{}, "", false
		}
		// A clone keeps its source's time, by which the next trim could remove it.
		now := time.Now()
		if os.Chtimes(tmp, now, now) != nil || os.Rename(tmp, c.outputFile(e)) != nil {
			return entry{}, "", false
		}
	}
	return e, path, c.record(action, e) == nil
}

// lookup is dir's entry for action and the file holding its output.
func lookup(dir, action string) (entry, string, bool) {
	data, err := os.ReadFile(file(dir, action, "a"))
	if err != nil {
		return entry{}, "", false
	}
	e, ok := parseEntry(string(data), action)
	if !ok {
		return entry{}, "", false
	}
	path := outputIn(file(dir, hex.EncodeToString(e.output[:]), "d"))
	info, err := os.Stat(path)
	return e, path, err == nil && info.Mode().IsRegular() && info.Size() == e.size
}

func parseEntry(data, action string) (entry, bool) {
	f := strings.Fields(data)
	if len(f) != 5 || f[0] != "v1" || f[1] != action || !strings.HasSuffix(data, "\n") {
		return entry{}, false
	}
	output, err := hex.DecodeString(f[2])
	size, sizeErr := strconv.ParseInt(f[3], 10, 64)
	nanos, timeErr := strconv.ParseInt(f[4], 10, 64)
	if err != nil || len(output) != sha256.Size || sizeErr != nil || size < 0 || timeErr != nil {
		return entry{}, false
	}
	return entry{output: [sha256.Size]byte(output), size: size, time: time.Unix(0, nanos)}, true
}

// record writes the entry as the go command itself does, which reads this cache where it runs without this program.
func (c *cache) record(action string, e entry) error {
	tmp := c.temp(action)
	defer os.Remove(tmp)
	if _, err := write(tmp, 0o666, strings.NewReader(fmt.Sprintf("v1 %s %x %20d %20d\n", action, e.output, e.size, e.time.UnixNano()))); err != nil {
		return err
	}
	return os.Rename(tmp, file(c.dir, action, "a"))
}

// file is where the go command keeps an ID's action, kind a, or output, kind d.
func file(dir, id, kind string) string { return filepath.Join(dir, id[:2], id+"-"+kind) }

func (c *cache) outputFile(e entry) string { return file(c.dir, hex.EncodeToString(e.output[:]), "d") }

// output is where e's output is in the sandbox's cache, and whether it is there already.
func (c *cache) output(e entry) (string, bool) {
	path := outputIn(c.outputFile(e))
	if !e.matches(path) {
		return c.outputFile(e), false
	}
	markUsed(c.outputFile(e))
	return path, true
}

// outputIn is the program in path where it is a folder, or path.
func outputIn(path string) string {
	if files, err := os.ReadDir(path); err == nil && len(files) == 1 {
		return filepath.Join(path, files[0].Name())
	}
	return path
}

// temp is a new name beside action's file. Its -d has a trim remove what a killed command left there.
func (c *cache) temp(action string) string {
	return filepath.Join(c.dir, action[:2], "tmp-"+rand.Text()+"-d")
}

func (e entry) matches(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return err == nil && n == e.size && [sha256.Size]byte(h.Sum(nil)) == e.output
}

// isTestResult reports what the go command keeps of a test that passed: its inputs, coverage profile or output. Passing outside the sandbox isn't passing in it, and the user may have expired it with go clean -testcache.
func isTestResult(path string, size int64) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head, tail := make([]byte, min(size, 16)), make([]byte, min(size, 4096))
	_, _ = f.ReadAt(head, 0)
	_, _ = f.ReadAt(tail, size-int64(len(tail)))
	last := bytes.TrimSuffix(tail, []byte("\n"))
	last = last[bytes.LastIndexByte(last, '\n')+1:]
	return bytes.HasPrefix(head, []byte("# test log\n")) || bytes.HasPrefix(head, []byte("mode: ")) || bytes.HasPrefix(last, []byte("ok  \t"))
}

func cloneOrCopy(dst, src string) error {
	if clone(dst, src) == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	_, err = write(dst, info.Mode().Perm(), in)
	return err
}

func write(path string, perm os.FileMode, r io.Reader) (int64, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, r)
	return n, errors.Join(err, f.Close())
}

// These are the go command's own, which trims no cache a program keeps for it.
const (
	markInterval = time.Hour
	trimInterval = 24 * time.Hour
	trimLimit    = 5 * 24 * time.Hour
)

// markUsed keeps path from the next trim.
func markUsed(path string) {
	now := time.Now()
	if info, err := os.Stat(path); err == nil && now.Sub(info.ModTime()) >= markInterval {
		_ = os.Chtimes(path, now, now)
	}
}

// trim removes what went unused for trimLimit, at most once per trimInterval.
func (c *cache) trim(now time.Time) {
	stamp := filepath.Join(c.dir, "trim.txt")
	data, _ := os.ReadFile(stamp)
	if last, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64); err == nil {
		if since := now.Sub(time.Unix(last, 0)); since < trimInterval && since > -markInterval {
			return
		}
	}
	if err := os.WriteFile(stamp, []byte(strconv.FormatInt(now.Unix(), 10)), 0o666); err != nil {
		return
	}
	cutoff := now.Add(-trimLimit - markInterval)
	for i := range 256 {
		sub := filepath.Join(c.dir, fmt.Sprintf("%02x", i))
		files, _ := os.ReadDir(sub)
		for _, f := range files {
			if !strings.HasSuffix(f.Name(), "-a") && !strings.HasSuffix(f.Name(), "-d") {
				continue
			}
			if info, err := f.Info(); err == nil && info.ModTime().Before(cutoff) {
				_ = os.RemoveAll(filepath.Join(sub, f.Name()))
			}
		}
	}
}
