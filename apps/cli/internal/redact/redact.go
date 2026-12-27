package redact

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
)

const (
	placeholder       = "[REDACTED]"
	minCleanedUnbound = 6
)

type textRange struct {
	start int
	end   int
}

type form struct {
	text      string
	bytes     []byte
	pathOnly  bool
	hasSep    bool
	startsSep bool
	endsSep   bool
}

// Redactor hides a fixed set of sensitive values (along with their path-cleaned
// and escaped forms) from strings, streaming writers, and JSON payloads.
type Redactor struct {
	forms    []form
	exactRaw map[string]bool
	maxLen   int
}

// New builds a Redactor for values. Empty values are ignored.
func New(values []string) *Redactor {
	if len(values) == 0 {
		return &Redactor{}
	}
	// Map form text -> pathOnly. An unrestricted form (pathOnly=false) always
	// overrides a path-only form of the same text.
	seen := make(map[string]bool, len(values)*3)
	var order []string
	addForm := func(s string, pathOnly bool) {
		if s == "" {
			return
		}
		if prev, exists := seen[s]; exists {
			if prev && !pathOnly {
				seen[s] = false
			}
			return
		}
		seen[s] = pathOnly
		order = append(order, s)
	}
	addEscaped := func(base string, pathOnly bool) {
		addForm(base, pathOnly)
		for _, q := range []string{strconv.Quote(base), strconv.QuoteToASCII(base)} {
			addForm(q[1:len(q)-1], pathOnly)
		}
		if j, err := json.Marshal(base); err == nil && len(j) >= 2 {
			addForm(string(j[1:len(j)-1]), pathOnly)
		}
	}

	var exactRaw map[string]bool
	for _, raw := range values {
		if raw == "" {
			continue
		}
		if exactRaw == nil {
			exactRaw = make(map[string]bool, len(values))
		}
		exactRaw[raw] = true
		addEscaped(raw, false)

		cleaned := filepath.Clean(raw)
		if !isTrivialCleaned(cleaned) {
			addEscaped(cleaned, cleaned != raw && len(cleaned) < minCleanedUnbound)
		}
		trimmed := trimLeadingParentDirs(cleaned)
		if trimmed != cleaned && !isTrivialCleaned(trimmed) {
			addEscaped(trimmed, trimmed != raw && len(trimmed) < minCleanedUnbound)
		}
	}
	if len(order) == 0 {
		return &Redactor{}
	}
	forms := make([]form, 0, len(order))
	maxLen := 0
	for _, text := range order {
		f := form{
			text:      text,
			bytes:     []byte(text),
			pathOnly:  seen[text],
			hasSep:    containsPathSep(text),
			startsSep: isPathSep(text[0]),
			endsSep:   isPathSep(text[len(text)-1]),
		}
		forms = append(forms, f)
		if len(text) > maxLen {
			maxLen = len(text)
		}
	}
	return &Redactor{
		forms:    forms,
		exactRaw: exactRaw,
		maxLen:   maxLen,
	}
}

func isTrivialCleaned(s string) bool {
	if s == "" || s == "." || s == ".." {
		return true
	}
	for i := 0; i < len(s); i++ {
		if s[i] != '/' && s[i] != '\\' {
			return false
		}
	}
	return true
}

func trimLeadingParentDirs(s string) string {
	prefix := ".." + string(filepath.Separator)
	for strings.HasPrefix(s, prefix) {
		s = s[len(prefix):]
	}
	return s
}

func isPathSep(b byte) bool {
	return os.IsPathSeparator(b)
}

func containsPathSep(s string) bool {
	for i := 0; i < len(s); i++ {
		if isPathSep(s[i]) {
			return true
		}
	}
	return false
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func (f form) leftOK(hasPrev bool, prevByte byte) bool {
	return !hasPrev || f.startsSep || !isASCIIAlphaNum(prevByte)
}

func (f form) pathMatch(hasPrev bool, prevByte byte, hasNext bool, nextByte byte) bool {
	if !f.leftOK(hasPrev, prevByte) {
		return false
	}
	if hasNext && !f.endsSep && isASCIIAlphaNum(nextByte) {
		return false
	}
	// Go's path errors read "open name: reason".
	named := hasPrev && prevByte == ' ' && hasNext && nextByte == ':'
	return named || f.hasSep || (hasPrev && isPathSep(prevByte)) || (hasNext && isPathSep(nextByte))
}

// Redact replaces every occurrence of any configured value (and its expanded
// forms) in text with [REDACTED], merging overlapping ranges.
func (r *Redactor) Redact(text string) string {
	if r == nil || len(r.forms) == 0 || text == "" {
		return text
	}
	ranges := mergeRanges(r.findStringRanges(text))
	if len(ranges) == 0 {
		return text
	}
	return replaceRanges(text, ranges, placeholder)
}

type redactedError struct {
	error
	text string
}

func (e redactedError) Error() string { return e.text }
func (e redactedError) Unwrap() error { return e.error }

// Error returns err with its text redacted. The result still unwraps to err,
// so callers can test what it is.
func (r *Redactor) Error(err error) error {
	if err == nil {
		return nil
	}
	text := r.Redact(err.Error())
	if text == err.Error() {
		return err
	}
	return redactedError{err, text}
}

func (r *Redactor) findStringRanges(text string) []textRange {
	if r == nil || len(r.forms) == 0 || text == "" {
		return nil
	}
	var ranges []textRange
	for _, f := range r.forms {
		for offset := 0; offset < len(text); {
			idx := strings.Index(text[offset:], f.text)
			if idx < 0 {
				break
			}
			start := offset + idx
			end := start + len(f.text)
			offset = start + 1
			if f.pathOnly {
				hasPrev, prevByte := start > 0, byte(0)
				if hasPrev {
					prevByte = text[start-1]
				}
				hasNext, nextByte := end < len(text), byte(0)
				if hasNext {
					nextByte = text[end]
				}
				if !f.pathMatch(hasPrev, prevByte, hasNext, nextByte) {
					continue
				}
			}
			ranges = append(ranges, textRange{start: start, end: end})
		}
	}
	return outsidePlaceholders(text, ranges)
}

// outsidePlaceholders drops the ranges that lie inside a [REDACTED] already in
// text. An error passes several boundaries, and a value such as "E" must not
// be replaced again inside the placeholder that hid it.
func outsidePlaceholders(text string, ranges []textRange) []textRange {
	if len(ranges) == 0 || !strings.Contains(text, placeholder) {
		return ranges
	}
	return slices.DeleteFunc(ranges, func(r textRange) bool {
		from := max(0, r.end-len(placeholder))
		idx := strings.Index(text[from:], placeholder)
		return idx >= 0 && from+idx <= r.start && r.end <= from+idx+len(placeholder)
	})
}

func (r *Redactor) findByteRanges(data []byte, streamHasPrev bool, streamPrevByte byte, atEOF bool) []textRange {
	if r == nil || len(r.forms) == 0 || len(data) == 0 {
		return nil
	}
	var ranges []textRange
	for _, f := range r.forms {
		for offset := 0; offset < len(data); {
			idx := bytes.Index(data[offset:], f.bytes)
			if idx < 0 {
				break
			}
			start := offset + idx
			end := start + len(f.bytes)
			offset = start + 1
			if f.pathOnly {
				var hasPrev bool
				var prevByte byte
				if start > 0 {
					hasPrev, prevByte = true, data[start-1]
				} else {
					hasPrev, prevByte = streamHasPrev, streamPrevByte
				}
				var hasNext bool
				var nextByte byte
				if end < len(data) {
					hasNext, nextByte = true, data[end]
				} else if !atEOF && !f.endsSep {
					// Wait for the next byte (or Close) before deciding.
					continue
				}
				if !f.pathMatch(hasPrev, prevByte, hasNext, nextByte) {
					continue
				}
			}
			ranges = append(ranges, textRange{start: start, end: end})
		}
	}
	return ranges
}

// Writer wraps w so sensitive values split across any number of writes are
// replaced with [REDACTED]. The output equals Redact of the whole text, unless
// that text already contains [REDACTED]. Close flushes any held bytes without closing w.
func (r *Redactor) Writer(w io.Writer) io.WriteCloser {
	return &redactingWriter{
		redactor: r,
		dst:      w,
	}
}

type redactingWriter struct {
	mu       sync.Mutex
	redactor *Redactor
	dst      io.Writer
	buf      []byte
	covered  int
	hasPrev  bool
	prevByte byte
	closed   bool
}

func (w *redactingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if len(p) == 0 {
		return 0, nil
	}
	if w.redactor == nil || len(w.redactor.forms) == 0 {
		n, err := w.dst.Write(p)
		if err != nil {
			return n, err
		}
		return len(p), nil
	}

	w.buf = append(w.buf, p...)
	if err := w.flushLocked(false); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *redactingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed {
		return nil
	}
	w.closed = true
	if w.redactor == nil || len(w.redactor.forms) == 0 {
		return nil
	}
	err := w.flushLocked(true)
	w.buf = nil
	w.covered = 0
	return err
}

func (w *redactingWriter) flushLocked(atEOF bool) error {
	if len(w.buf) == 0 {
		return nil
	}
	ranges := mergeRanges(w.redactor.findByteRanges(w.buf, w.hasPrev, w.prevByte, atEOF))

	holdStart := len(w.buf)
	if !atEOF {
		holdStart = w.holdStartLocked()
	}

	var out []byte
	covered := w.covered

	// Absorb any confirmed range that overlaps the already-emitted placeholder.
	for len(ranges) > 0 && ranges[0].start < covered {
		if ranges[0].end > covered {
			covered = ranges[0].end
		}
		ranges = ranges[1:]
	}

	// Emit confirmed ranges whose start cannot be bridged with anything earlier.
	for len(ranges) > 0 && ranges[0].start <= holdStart {
		r := ranges[0]
		if r.start > covered {
			out = append(out, w.buf[covered:r.start]...)
		}
		out = append(out, placeholder...)
		covered = r.end
		ranges = ranges[1:]
	}

	// Emit finalized plain bytes before holdStart.
	if covered < holdStart {
		out = append(out, w.buf[covered:holdStart]...)
		covered = holdStart
	}

	if len(out) > 0 {
		if _, err := w.dst.Write(out); err != nil {
			return err
		}
	}

	if holdStart > 0 {
		w.prevByte = w.buf[holdStart-1]
		w.hasPrev = true
		rem := len(w.buf) - holdStart
		if rem == 0 {
			w.buf = w.buf[:0]
		} else {
			copy(w.buf, w.buf[holdStart:])
			w.buf = w.buf[:rem]
		}
		if cap(w.buf) > 4096 && cap(w.buf) > w.redactor.maxLen*4 {
			trimmed := make([]byte, len(w.buf))
			copy(trimmed, w.buf)
			w.buf = trimmed
		}
		if covered > holdStart {
			covered -= holdStart
		} else {
			covered = 0
		}
	}
	w.covered = covered
	return nil
}

// holdStartLocked returns the earliest byte offset in w.buf whose suffix could
// still become a match (or needs one more byte to confirm a short path form).
func (w *redactingWriter) holdStartLocked() int {
	n := len(w.buf)
	holdStart := n
	leftByteAt := func(pos int) (bool, byte) {
		if pos > 0 {
			return true, w.buf[pos-1]
		}
		return w.hasPrev, w.prevByte
	}
	for _, f := range w.redactor.forms {
		fLen := len(f.bytes)
		// Check whether a suffix of w.buf is a proper prefix of f.
		maxK := fLen - 1
		if maxK > n {
			maxK = n
		}
		for k := maxK; k >= 1; k-- {
			pos := n - k
			if pos >= holdStart {
				break
			}
			if !bytes.Equal(w.buf[pos:], f.bytes[:k]) {
				continue
			}
			if f.pathOnly {
				hasPrev, prevByte := leftByteAt(pos)
				if !f.leftOK(hasPrev, prevByte) {
					continue
				}
			}
			holdStart = pos
		}
		// Check whether a suffix equals a short path form that still needs one
		// more byte to judge its right boundary.
		if f.pathOnly && !f.endsSep && n >= fLen {
			pos := n - fLen
			if pos < holdStart && bytes.Equal(w.buf[pos:], f.bytes) {
				hasPrev, prevByte := leftByteAt(pos)
				if f.leftOK(hasPrev, prevByte) {
					holdStart = pos
				}
			}
		}
	}
	return holdStart
}

// JSON redacts sensitive values inside string literals (re-encoding only when
// changed) and replaces any JSON number that equals a sensitive value with
// "[REDACTED]" as a JSON string. Everything else stays byte-identical and the
// result remains valid JSON.
func (r *Redactor) JSON(raw []byte) []byte {
	if r == nil || len(r.forms) == 0 || len(raw) == 0 {
		return append([]byte(nil), raw...)
	}
	if !json.Valid(raw) {
		return []byte(r.Redact(string(raw)))
	}

	var out bytes.Buffer
	out.Grow(len(raw))
	i := 0
	for i < len(raw) {
		switch b := raw[i]; b {
		case '"':
			end := scanJSONString(raw, i)
			lit := raw[i:end]
			var decoded string
			if err := json.Unmarshal(lit, &decoded); err == nil {
				if redacted := r.Redact(decoded); redacted != decoded {
					if encoded, err := json.Marshal(redacted); err == nil {
						out.Write(encoded)
						i = end
						continue
					}
				}
			}
			out.Write(lit)
			i = end
		case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
			end := scanJSONNumber(raw, i)
			lit := raw[i:end]
			if r.exactRaw[string(lit)] {
				out.WriteString(`"` + placeholder + `"`)
			} else {
				out.Write(lit)
			}
			i = end
		default:
			out.WriteByte(b)
			i++
		}
	}
	return out.Bytes()
}

func scanJSONString(raw []byte, start int) int {
	i := start + 1
	for i < len(raw) {
		if raw[i] == '\\' {
			i += 2
			continue
		}
		if raw[i] == '"' {
			return i + 1
		}
		i++
	}
	return len(raw)
}

func scanJSONNumber(raw []byte, start int) int {
	i := start
	for i < len(raw) {
		switch raw[i] {
		case '-', '+', '.', 'e', 'E', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
			i++
		default:
			return i
		}
	}
	return i
}

type valuesContextKey struct{}

// WithValues returns a child context carrying any sensitive values already on
// ctx plus values. Empty entries are ignored and duplicates are removed.
func WithValues(ctx context.Context, values []string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	existing := ValuesFrom(ctx)
	seen := make(map[string]bool, len(existing)+len(values))
	merged := make([]string, 0, len(existing)+len(values))
	for _, v := range existing {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		merged = append(merged, v)
	}
	added := false
	for _, v := range values {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		merged = append(merged, v)
		added = true
	}
	if !added {
		return ctx
	}
	return context.WithValue(ctx, valuesContextKey{}, merged)
}

// ValuesFrom returns a copy of the sensitive values attached to ctx, or nil if
// none are present.
func ValuesFrom(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	values, _ := ctx.Value(valuesContextKey{}).([]string)
	if len(values) == 0 {
		return nil
	}
	out := make([]string, len(values))
	copy(out, values)
	return out
}

// Values replaces every occurrence of any non-empty value (and its expanded
// forms) in text with [REDACTED]. It matches every form against the original
// text and merges overlapping ranges, because replacing one value first would
// hide another that overlaps it.
func Values(text string, values []string) string {
	return New(values).Redact(text)
}

// Pattern replaces each match of pattern in text with replacement, widening
// each replaced range to cover any known values that overlap it. When
// replacement begins with "${1}", the first capture group is kept and only
// the text after it is replaced and widened; that group must start the match
// and take part in every match.
func Pattern(text string, pattern *regexp.Regexp, replacement string, values []string) string {
	replacement, keepLabel := strings.CutPrefix(replacement, "${1}")
	valueRanges := mergeRanges(New(values).findStringRanges(text))
	matches := pattern.FindAllStringSubmatchIndex(text, -1)
	ranges := make([]textRange, 0, len(matches))
	for _, match := range matches {
		r := textRange{start: match[0], end: match[1]}
		if keepLabel {
			r.start = match[3]
		}
		// valueRanges are already merged, so one pass covers chained overlaps.
		for _, v := range valueRanges {
			if v.start < r.end && v.end > r.start {
				r.start = min(r.start, v.start)
				r.end = max(r.end, v.end)
			}
		}
		ranges = append(ranges, r)
	}
	return replaceRanges(text, mergeRanges(ranges), replacement)
}

func mergeRanges(ranges []textRange) []textRange {
	if len(ranges) == 0 {
		return nil
	}
	sort.Slice(ranges, func(i, j int) bool {
		return ranges[i].start < ranges[j].start
	})
	merged := ranges[:1]
	for _, next := range ranges[1:] {
		last := &merged[len(merged)-1]
		if next.start < last.end {
			last.end = max(last.end, next.end)
			continue
		}
		merged = append(merged, next)
	}
	return merged
}

func replaceRanges(text string, ranges []textRange, replacement string) string {
	var out strings.Builder
	pos := 0
	for _, r := range ranges {
		out.WriteString(text[pos:r.start])
		out.WriteString(replacement)
		pos = r.end
	}
	out.WriteString(text[pos:])
	return out.String()
}
