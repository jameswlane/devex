package mcpserver

import (
	"bytes"
	"io"
	"regexp"
	"sync"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
)

// diagnosticValueRules remove configured values quoted by package/option,
// scope, and platform-spec validators so MCP diagnostics name the field rather
// than repeating user-supplied values.
var diagnosticValueRules = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`option value "(?:[^"\\]|\\.)*" has no option`), "option value has no option"},
	{regexp.MustCompile(`(option [^\s]+ must be [^,\n]+), not "(?:[^"\\]|\\.)*"`), "$1"},
	{regexp.MustCompile(`invalid package identifier "(?:[^"\\]|\\.)*"`), "invalid package identifier"},
	{regexp.MustCompile(`unexpected manager executable "(?:[^"\\]|\\.)*" for `), "unexpected manager executable for "},
	{regexp.MustCompile(`Unsupported scope "(?:[^"\\]|\\.)*" for `), "Unsupported scope for "},
	{regexp.MustCompile(`unsupported platform (libc|architecture) "(?:[^"\\]|\\.)*" in "(?:[^"\\]|\\.)*"`), "unsupported platform $1"},
	{regexp.MustCompile(`invalid platform target "(?:[^"\\]|\\.)*" in "(?:[^"\\]|\\.)*"`), "invalid platform target"},
	{regexp.MustCompile(`invalid platform version constraint "(?:[^"\\]|\\.)*" in "(?:[^"\\]|\\.)*"`), "invalid platform version constraint"},
	{regexp.MustCompile(`(invalid platform (?:architecture|version constraint)|missing OS or distribution in platform|platform libc constraints are only supported on Linux|platform version constraints are not supported on [^\s]+) in "(?:[^"\\]|\\.)*"`), "$1"},
}

// sanitizeDiagnosticMessage strips configured values and credentials from a
// validation diagnostic before returning it over MCP.
func sanitizeDiagnosticMessage(message string) string {
	message = agentapi.WithoutYAMLValues(message)
	for _, rule := range diagnosticValueRules {
		message = rule.pattern.ReplaceAllString(message, rule.replacement)
	}
	return redact(message)
}

// MaxLogLineLength bounds each diagnostic line a RedactingWriter forwards.
const MaxLogLineLength = 1000

// maxPendingLine bounds the bytes buffered for one unterminated line; the rest
// of an overlong line is dropped.
const maxPendingLine = 64 * 1024

// RedactingWriter forwards diagnostics line by line with credentials, URL
// query strings and secret-looking values removed and each line bounded, so
// installer, plugin and child-process output cannot leak secrets into the MCP
// client's stderr log.
type RedactingWriter struct {
	mu        sync.Mutex
	out       io.Writer
	pending   []byte
	truncated bool
}

// NewRedactingWriter returns a RedactingWriter that writes to out.
func NewRedactingWriter(out io.Writer) *RedactingWriter {
	return &RedactingWriter{out: out}
}

// Write buffers p and forwards every complete line, redacted. It always
// reports len(p) so writers are never told to retry.
func (w *RedactingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			w.buffer(p)
			break
		}
		w.buffer(p[:i])
		if err := w.flush(); err != nil {
			return n, err
		}
		p = p[i+1:]
	}
	return n, nil
}

func (w *RedactingWriter) buffer(p []byte) {
	room := maxPendingLine - len(w.pending)
	if len(p) > room {
		p = p[:room]
		w.truncated = true
	}
	w.pending = append(w.pending, p...)
}

func (w *RedactingWriter) flush() error {
	line := bound(redact(string(bytes.TrimRight(w.pending, "\r"))), MaxLogLineLength)
	if w.truncated && len(line) <= MaxLogLineLength {
		line += "…"
	}
	w.pending, w.truncated = w.pending[:0], false
	_, err := io.WriteString(w.out, line+"\n")
	return err
}

// Close forwards a final unterminated line.
func (w *RedactingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pending) == 0 && !w.truncated {
		return nil
	}
	return w.flush()
}
