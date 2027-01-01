package setup

import (
	"fmt"
	"math"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/cellbuf"
)

// minScrollRows is the fewest rows of a step worth scrolling above a pinned
// footer; with less, the footer scrolls along.
const minScrollRows = 3

// scrollState is the scroll position of the step on screen. Bubble Tea renders
// after every update, so the sizes always describe what the user sees.
type scrollState struct {
	step         string // the step the position belongs to
	offset       int    // first line shown
	page         int    // lines shown at once
	cursorLine   int    // line of the highlighted item, -1 without one
	followCursor bool   // keep cursorLine on screen in the next render
}

// cursorVisible reports whether the highlighted item is on screen. A step that
// highlights nothing, or is not rendered yet, counts as visible.
func (s *scrollState) cursorVisible() bool {
	return s.page == 0 || s.cursorLine < 0 || (s.cursorLine >= s.offset && s.cursorLine < s.offset+s.page)
}

// showCursor brings the highlighted item into view and reports whether it was
// there already, so a key never changes an item the user can't see.
func (s *scrollState) showCursor() bool {
	visible := s.cursorVisible()
	s.followCursor = true
	return visible
}

// scroll moves by lines. The next render clamps the offset.
func (s *scrollState) scroll(lines int) {
	s.offset += lines
	s.followCursor = false
}

// handleKey handles the keys that only scroll.
func (s *scrollState) handleKey(key string) bool {
	switch key {
	case "pgdown":
		s.scroll(s.page)
	case "pgup":
		s.scroll(-s.page)
	case "home":
		s.scroll(-s.offset)
	case "end":
		s.scroll(math.MaxInt32)
	default:
		return false
	}
	return true
}

// fit wraps a rendered step to the terminal and, when it is still too tall,
// shows the part at the scroll position above the footer. Bubble Tea would
// otherwise cut long lines and drop the top of the view. An empty footer means
// the step's last paragraph, which is its key help. Before the terminal size is
// known the text stays as it is.
func (s *scrollState) fit(step, content, footer string, width, height int) string {
	return strings.NewReplacer(cursorMark, "", cursorEnd, "").Replace(s.layout(step, content, footer, width, height))
}

func (s *scrollState) layout(step, content, footer string, width, height int) string {
	if s.step != step {
		*s = scrollState{step: step}
	}
	full := content
	if footer != "" {
		full = strings.TrimRight(content, "\n") + "\n\n" + footer
	}
	if width <= 0 {
		return full
	}
	content = strings.TrimRight(content, "\n")
	body := wrapLines(strings.TrimRight(full, "\n"), width)
	s.cursorLine = cursorLine(body)
	if height <= 0 || len(body) <= height {
		s.offset, s.page = 0, len(body)
		view := strings.Join(body, "\n")
		if len(body) < height {
			// Bubble Tea erases an unchanged last line when a view gets
			// shorter, so end on an empty one.
			view += "\n"
		}
		return view
	}

	if footer == "" {
		if i := strings.LastIndex(content, "\n\n"); i > 0 {
			content, footer = strings.TrimRight(content[:i], "\n"), content[i+2:]
		}
	}
	var pinned []string
	if footer != "" {
		pinned = wrapLines(footer, width)
	}
	// One row is for the hint that there is more.
	s.page = max(1, height-1-len(pinned))
	if len(pinned) > 0 && s.page >= minScrollRows && cursorLine(pinned) < 0 {
		body = wrapLines(content, width)
		s.cursorLine = cursorLine(body)
	} else {
		pinned, s.page = nil, max(1, height-1)
	}

	if s.followCursor && s.cursorLine >= 0 {
		last := max(s.cursorLine, markedLine(body, cursorEnd)-1)
		s.offset = min(max(s.offset, last-s.page+1), s.cursorLine)
	}
	s.offset = max(0, min(s.offset, len(body)-s.page))
	end := min(len(body), s.offset+s.page)
	view := append([]string{}, body[s.offset:end]...)
	if height > 1 {
		view = append(view, scrollHint(s.offset, len(body)-end, width))
	}
	return strings.Join(append(view, pinned...), "\n")
}

// scrollHint says how many lines are out of view in each direction.
func scrollHint(above, below, width int) string {
	var parts []string
	if above > 0 {
		parts = append(parts, fmt.Sprintf("↑ %d more", above))
	}
	if below > 0 {
		parts = append(parts, fmt.Sprintf("↓ %d more", below))
	}
	if len(parts) == 0 {
		return ""
	}
	hint := ansi.Truncate(strings.Join(parts, " · ")+" (PgUp/PgDn)", width, "")
	return lipgloss.NewStyle().Foreground(lipgloss.Color("#6B7280")).Render(hint)
}

// cursorMark precedes the ">" of the highlighted item. It is an invisible
// character that fit removes, so text that merely starts with ">" is not
// mistaken for the highlighted item.
const cursorMark = "\x1f"

// cursorEnd comes after a highlighted item of more than one line, so that the
// whole item scrolls into view. fit removes it too.
const cursorEnd = "\x1e"

// cursorLine finds the highlighted item.
func cursorLine(lines []string) int { return markedLine(lines, cursorMark) }

func markedLine(lines []string, mark string) int {
	for i, line := range lines {
		if strings.Contains(line, mark) {
			return i
		}
	}
	return -1
}

// wrapLines wraps text to width, keeping styles, and indents continuation
// lines like the line they continue.
func wrapLines(text string, width int) []string {
	var lines []string
	// A tab measures as zero columns but moves the terminal's cursor.
	text = strings.ReplaceAll(text, "\t", "    ")
	for line := range strings.SplitSeq(text, "\n") {
		if lipgloss.Width(line) <= width {
			lines = append(lines, line)
			continue
		}
		indent := min(len(line)-len(strings.TrimLeft(line, " ")), width/2)
		prefix := line[:indent]
		wrapped := cellbuf.Wrap(strings.TrimLeft(line, " "), width-indent, "")
		// Wrap can leave a line too wide when a hyphen follows its last space.
		wrapped = ansi.Hardwrap(wrapped, width-indent, true)
		for i, part := range strings.Split(wrapped, "\n") {
			// The space at the break can end up on a line of its own; keep
			// only its styles.
			if i > 0 && strings.TrimSpace(ansi.Strip(part)) == "" {
				lines[len(lines)-1] += strings.TrimSpace(part)
				continue
			}
			lines = append(lines, prefix+part)
		}
	}
	return lines
}
