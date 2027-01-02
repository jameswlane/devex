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
	for i, r := range line {
		if state.outside() && unicode.IsSpace(r) {
			space = true
			state.dollar = false
			continue
		}
		if space {
			out.WriteByte(' ')
			space = false
		}
		if !d.ps && state.outside() && startsComment(line, i) {
			return out.String() + line[i:], true
		}
		if !d.ps && !state.escaped && uncertainQuote(line[i:], state.quote) {
			return "", false
		}
		out.WriteRune(r)
		state.advance(d, r)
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
		s.dollar = r == '$'
		return
	case s.quote == d.quote(r):
		s.quote = 0
	}
	s.dollar = false
}

func startsComment(line string, i int) bool {
	return line[i] == '#' && (i == 0 || strings.IndexByte(" \t;()|&", line[i-1]) >= 0)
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

// Command substitutions can start their own quoted strings. Only follow
// simple cases like eval "$(starship init bash)" inside double quotes.
func uncertainQuote(rest string, quote rune) bool {
	if quote == '\'' {
		return false
	}
	if rest[0] == '`' {
		return true
	}
	if quote != '"' || !strings.HasPrefix(rest, "$(") {
		return false
	}
	command, _, closed := strings.Cut(rest[2:], ")")
	return !closed || strings.ContainsAny(command, "(\"'\\")
}
