package winprereq

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"golang.org/x/term"
)

var gitTerminal = func(out io.Writer) bool {
	file, ok := out.(*os.File)
	return ok && term.IsTerminal(int(file.Fd()))
}

// gitProgress passes winget's live output on and adds a line when winget has
// been silent. Winget's output and the timer write from different goroutines.
type gitProgress struct {
	mu              sync.Mutex
	out             io.Writer
	active, midLine bool
}

func (p *gitProgress) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(data) > 0 {
		p.active, p.midLine = true, data[len(data)-1] != '\n'
	}
	return p.out.Write(data)
}

// waiting says that DevEx still waits, unless winget drew something since the last call.
func (p *gitProgress) waiting() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.active {
		p.endLine()
		_, _ = fmt.Fprintln(p.out, "Still waiting for winget to install Git for Windows.")
	}
	p.active = false
}

func (p *gitProgress) endLine() {
	if p.midLine {
		_, _ = fmt.Fprintln(p.out)
	}
	p.midLine = false
}

// Some winget versions draw progress even on a pipe. Others stay quiet
// throughout the download, so keep reporting that we are waiting.
func runGitInstaller(cmd *exec.Cmd, out io.Writer) error {
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	progress := &gitProgress{out: out}
	terminal := gitTerminal(out)
	if terminal {
		cmd.Stdout = progress
	}
	err := waitForWinget(cmd, progress)
	progress.endLine()
	if err == nil {
		return nil
	}
	// On a terminal, stdout is already on the screen.
	if text := wingetDiagnostics(stdout.String() + "\n" + stderr.String()); text != "" {
		return fmt.Errorf("%w\n%s", err, text)
	}
	return err
}

func waitForWinget(cmd *exec.Cmd, progress *gitProgress) error {
	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			progress.waiting()
		case err := <-done:
			return err
		}
	}
}

// Match a whole progress frame (a bar, optionally followed by a percent
// or a byte count), never the words around a glyph in a localized message.
const wingetAmount = `[\p{N}.,٫٬\s\p{Zs}]+`

var wingetBar = regexp.MustCompile(`^[█▉▊▋▌▍▎▏▓▒░]{3,}(?:` + wingetAmount +
	`(?:[%٪％]|\p{L}+\s*/` + wingetAmount + `\p{L}+))?$`)

func wingetDiagnostics(output string) string {
	// A terminal can erase the spinner without a carriage return.
	output = ansi.Strip(strings.ReplaceAll(output, "\x1b[K", "\r"))
	var lines []string
	for _, frame := range strings.FieldsFunc(output, func(r rune) bool { return r == '\r' || r == '\n' }) {
		line := strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, frame))
		switch line {
		case "", "-", "\\", "|", "/":
			continue
		}
		if !wingetBar.MatchString(line) {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}
