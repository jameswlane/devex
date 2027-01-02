package shellrc

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Key preserves alias values and quoted whitespace. A line whose quoting
// we cannot follow must match exactly before we drop it from a startup file.
func (d Dialect) Key(line string) string {
	line = strings.TrimSpace(line)
	if d.IsAlias(line) || (d.ps && strings.HasPrefix(line, guardPrefix)) || !utf8.ValidString(line) {
		return line
	}
	key, ok := d.squeeze(line)
	if !ok {
		return line
	}
	if d.ps {
		return key
	}
	return normalizeHome(key)
}

// squeeze joins runs of unquoted, unescaped whitespace.
func (d Dialect) squeeze(line string) (string, bool) {
	var out strings.Builder
	var state quoteState
	var space bool
	wordStart := true
	for i, r := range line {
		outside := state.outside()
		if outside && unicode.IsSpace(r) {
			space, wordStart = true, true
			state.dollar = false
			continue
		}
		if space {
			out.WriteByte(' ')
			space = false
		}
		if outside && wordStart && r == '#' {
			return out.String() + line[i:], true // a comment
		}
		if !state.escaped && d.uncertain(line[i:], state.quote) {
			return "", false
		}
		out.WriteRune(r)
		state.advance(d, r)
		wordStart = outside && d.endsWord(r)
	}
	return out.String(), state.outside()
}

type quoteState struct {
	quote                 rune
	escaped, ansi, dollar bool
}

func (s quoteState) outside() bool { return s.quote == 0 && !s.escaped }

func (s *quoteState) advance(d Dialect, r rune) {
	switch {
	case s.escaped:
		s.escaped = false
	case d.escapes(r, s.quote, s.ansi):
		s.escaped = true
	case s.quote == 0:
		s.quote = d.quote(r)
		s.ansi = s.dollar && s.quote == '\''
		s.dollar = r == '$' && !s.dollar // $$ is the process ID
		return
	case s.quote == d.quote(r):
		s.quote = 0
	}
	s.dollar = false
}

// endsWord reports whether a # right after r starts a comment.
func (d Dialect) endsWord(r rune) bool {
	return strings.ContainsRune(";()|&", r) || d.ps && strings.ContainsRune("{}", r)
}

func (d Dialect) quote(r rune) rune {
	if d.ps {
		return quoteKind(r)
	}
	if r == '\'' || r == '"' {
		return r
	}
	return 0
}

// In ordinary single quotes bash and zsh take backslashes literally.
// Fish allows escaped quotes and backslashes there, as does $'...' in bash.
func (d Dialect) escapes(r, quote rune, ansi bool) bool {
	if d.ps {
		return r == '`' && quote != '\''
	}
	return r == '\\' && (quote != '\'' || d.fish || ansi)
}

// uncertain reports whether rest starts a substitution that can hold quoted
// strings of its own. We follow only simple ones, such as ${HOME} and
// eval "$(starship init bash)". A default as in ${A:-a  b} keeps its spaces.
func (d Dialect) uncertain(rest string, quote rune) bool {
	if quote == '\'' {
		return false
	}
	if rest[0] == '`' {
		return !d.ps && !d.fish
	}
	if after, ok := strings.CutPrefix(rest, "${"); ok && !d.fish {
		name, _, closed := strings.Cut(after, "}")
		return !closed || strings.ContainsAny(name, " \t{\"'\\")
	}
	after, ok := strings.CutPrefix(rest, "$(")
	if !ok || quote != '"' {
		return false
	}
	command, _, closed := strings.Cut(after, ")")
	return !closed || strings.ContainsFunc(command, func(r rune) bool {
		return r == '(' || d.quote(r) != 0 || d.escapes(r, 0, false)
	})
}
