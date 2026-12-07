package code

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	// oneShotIdleDelay is how long a -p run prints nothing before the spinner shows.
	oneShotIdleDelay = time.Second
	// oneShotDotEvery is the silence each dot stands for when stderr is not a terminal.
	oneShotDotEvery = 5 * time.Second
)

var oneShotSpinnerStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("12")) // the TUI's activity spinner color

// oneShotProgress is a -p run's output. Every write goes through it, so the
// waiting indicator on stderr is erased before anything else prints.
type oneShotProgress struct {
	mu     sync.Mutex
	stdout io.Writer
	stderr io.Writer
	tty    bool
	// shared is set when stdout lands where stderr does, so the answer's text moves the line the indicator draws on.
	shared bool
	quiet  bool
	now    func() time.Time
	last   time.Time
	// lineOpen marks a partial line: an indicator drawn now would overwrite or split it.
	lineOpen bool
	drawn    bool
	dots     int
	frame    int
}

func newOneShotProgress() *oneShotProgress {
	return &oneShotProgress{
		stdout: os.Stdout,
		stderr: os.Stderr,
		tty:    oneShotColor,
		shared: sameOutput(os.Stdout, os.Stderr),
		quiet:  flagQuiet || flagOutputFormat != "text",
		now:    time.Now,
		last:   time.Now(),
	}
}

// sameOutput reports whether two streams reach the same terminal, file or pipe (as with 2>&1).
func sameOutput(a, b *os.File) bool {
	ai, err := a.Stat()
	if err != nil {
		return false
	}
	bi, err := b.Stat()
	if err != nil {
		return false
	}
	return os.SameFile(ai, bi)
}

// answer writes the model's answer, the only thing stdout ever carries.
func (p *oneShotProgress) answer(s string) { p.write(p.stdout, s, p.shared) }

// diag writes a diagnostic --quiet keeps: a notice, a warning, a plan's path.
func (p *oneShotProgress) diag(s string) { p.write(p.stderr, s, true) }

// progress writes a line of the run's progress, which --quiet drops.
func (p *oneShotProgress) progress(s string) {
	if !p.quiet {
		p.diag(s)
	}
}

func (p *oneShotProgress) write(w io.Writer, s string, movesLine bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.eraseLocked()
	fmt.Fprint(w, s)
	p.last = p.now()
	if movesLine && s != "" {
		p.lineOpen = !strings.HasSuffix(s, "\n")
	}
}

// tick redraws the indicator once the run has printed nothing for a while.
func (p *oneShotProgress) tick() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.quiet || p.lineOpen {
		return
	}
	idle := p.now().Sub(p.last)
	if !p.tty {
		if idle >= time.Duration(p.dots+1)*oneShotDotEvery {
			fmt.Fprint(p.stderr, ".")
			p.dots++
		}
		return
	}
	if idle < oneShotIdleDelay {
		return
	}
	frame := spinner.Dot.Frames[p.frame%len(spinner.Dot.Frames)]
	p.frame++
	line := oneShotSpinnerStyle.Render(frame) + "Working… " + oneShotGutterStyle.Render("("+idle.Truncate(time.Second).String()+")")
	fmt.Fprint(p.stderr, "\r"+ansi.EraseEntireLine+decorate(line))
	p.drawn = true
}

func (p *oneShotProgress) eraseLocked() {
	switch {
	case p.drawn:
		fmt.Fprint(p.stderr, "\r"+ansi.EraseEntireLine)
		p.drawn = false
	case p.dots > 0:
		fmt.Fprintln(p.stderr)
		p.dots = 0
	}
}

// animate ticks the indicator until the returned stop, which also erases it.
// Stop may be called more than once, so a caller can also defer it for a panic.
func (p *oneShotProgress) animate() (stop func()) {
	if p.quiet {
		return func() {}
	}
	ticker := time.NewTicker(spinner.Dot.FPS)
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		for {
			select {
			case <-ticker.C:
				p.tick()
			case <-done:
				return
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			ticker.Stop()
			close(done)
			<-finished
			p.mu.Lock()
			p.eraseLocked()
			p.mu.Unlock()
		})
	}
}
