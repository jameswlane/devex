package main

import (
	"regexp"
	"strings"
)

// ronToken matches one comment, #![enable(...)] line, string, character, word or
// other symbol. An unfinished comment or string starts with a lone slash or
// quote. A raw string with more than two hashes, which this can't read, starts
// with r###.
var ronToken = regexp.MustCompile(`(?s)//[^\n]*|/\*.*?\*/|#!\[[^\]]*\]|` +
	`r###|r##".*?"##|r#".*?"#|r"[^"]*"|"(?:\\.|[^"\\])*"|'(?:\\[^']+|\\'|[^'\\])'|\w+|\S`)

var ronClosers = map[string]string{"(": ")", "[": "]", "{": "}"}

var ronStringEscaper = strings.NewReplacer(
	`\`, `\\`,
	`"`, `\"`,
	"\n", `\n`,
	"\r", `\r`,
	"\t", `\t`,
)

// escapeRONString escapes a string for use inside a RON double-quoted literal.
func escapeRONString(s string) string {
	return ronStringEscaper.Replace(s)
}

func isRONTrivia(token string) bool {
	return strings.HasPrefix(token, "//") || strings.HasPrefix(token, "/*") || strings.HasPrefix(token, "#!")
}

func isInvalidRONToken(token string) bool {
	if strings.HasPrefix(token, "/*") && strings.Contains(token[2:], "/*") {
		return true
	}
	return token == "/" || token == "r###" || token == `"` || token == "'"
}

func stepRONBracket(closers []string, token string) ([]string, bool) {
	if closer, ok := ronClosers[token]; ok {
		return append(closers, closer), true
	}
	if token == ")" || token == "]" || token == "}" {
		if len(closers) == 0 || closers[len(closers)-1] != token {
			return nil, false
		}
		return closers[:len(closers)-1], true
	}
	return closers, true
}

type ronFieldScanner struct {
	name     string
	closers  []string
	body     int
	from     int
	to       int
	previous string
	inValue  bool
}

func (s *ronFieldScanner) step(token string, start, end int) bool {
	if (s.body >= 0 && len(s.closers) == 0) || (s.previous == ":" && (token == "," || token == ")")) {
		return false
	}
	if s.inValue && len(s.closers) == 1 && (token == "," || token == ")") {
		s.inValue = false
	}
	if s.inValue {
		if s.from < 0 {
			s.from = start
		}
		s.to = end
	}
	if len(s.closers) == 1 && s.previous == s.name && token == ":" {
		s.inValue = true
	}
	if s.body < 0 {
		if token != "(" {
			return false
		}
		s.body = end
	}
	var ok bool
	s.closers, ok = stepRONBracket(s.closers, token)
	s.previous = token
	return ok
}

// setRONField sets the field called name in the outer struct of a RON file and
// keeps everything else. It reports false when content isn't one complete struct.
func setRONField(content, name, value string) (string, bool) {
	s := ronFieldScanner{name: name, body: -1, from: -1, to: -1}
	for _, pos := range ronToken.FindAllStringIndex(content, -1) {
		token := content[pos[0]:pos[1]]
		if isInvalidRONToken(token) {
			return "", false
		}
		if isRONTrivia(token) {
			continue
		}
		if !s.step(token, pos[0], pos[1]) {
			return "", false
		}
	}
	if s.body < 0 || len(s.closers) > 0 {
		return "", false
	}
	if s.from < 0 {
		return content[:s.body] + "\n    " + name + ": " + value + "," + content[s.body:], true
	}
	return content[:s.from] + value + content[s.to:], true
}

// unquoteRONString decodes a standard or raw RON string token.
func unquoteRONString(token string) (string, bool) {
	switch {
	case strings.HasPrefix(token, `r##"`) && strings.HasSuffix(token, `"##`):
		return token[4 : len(token)-3], true
	case strings.HasPrefix(token, `r#"`) && strings.HasSuffix(token, `"#`):
		return token[3 : len(token)-2], true
	case strings.HasPrefix(token, `r"`) && strings.HasSuffix(token, `"`):
		return token[2 : len(token)-1], true
	case len(token) >= 2 && token[0] == '"' && token[len(token)-1] == '"':
		return unescapeRONDoubleQuoted(token[1 : len(token)-1]), true
	default:
		return "", false
	}
}

func unescapeRONDoubleQuoted(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' || i+1 >= len(raw) {
			b.WriteByte(raw[i])
			continue
		}
		i++
		switch raw[i] {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		default:
			b.WriteByte(raw[i])
		}
	}
	return b.String()
}

type ronListScanner struct {
	target     string
	openIdx    int
	closeIdx   int
	count      int
	expectItem bool
	found      bool
}

func (s *ronListScanner) step(token string, start, end int) bool {
	if s.closeIdx >= 0 {
		return false
	}
	if s.openIdx < 0 {
		if token != "[" {
			return false
		}
		s.openIdx = end
		return true
	}
	if token == "]" {
		s.closeIdx = start
		return true
	}
	if token == "," {
		if s.expectItem {
			return false
		}
		s.expectItem = true
		return true
	}
	if !s.expectItem {
		return false
	}
	val, ok := unquoteRONString(token)
	if !ok {
		return false
	}
	if val == s.target {
		s.found = true
	}
	s.count++
	s.expectItem = false
	return true
}

// ensureRONStringItem ensures item is present in a top-level RON list of
// strings, preserving existing items and formatting. It reports false when
// content is not a valid list of strings.
func ensureRONStringItem(content, item string) (string, bool) {
	s := ronListScanner{target: item, openIdx: -1, closeIdx: -1, expectItem: true}
	for _, pos := range ronToken.FindAllStringIndex(content, -1) {
		token := content[pos[0]:pos[1]]
		if isInvalidRONToken(token) {
			return "", false
		}
		if isRONTrivia(token) {
			continue
		}
		if !s.step(token, pos[0], pos[1]) {
			return "", false
		}
	}
	if s.closeIdx < 0 {
		return "", false
	}
	if s.found {
		return content, true
	}
	quoted := `"` + escapeRONString(item) + `"`
	prefix := ""
	if s.count > 0 && !s.expectItem {
		prefix = ", "
	} else if s.count > 0 {
		prefix = " "
	}
	return content[:s.closeIdx] + prefix + quoted + content[s.closeIdx:], true
}

func tokenizeRON(content string) ([]string, bool) {
	var tokens []string
	for _, pos := range ronToken.FindAllStringIndex(content, -1) {
		token := content[pos[0]:pos[1]]
		if isInvalidRONToken(token) {
			return nil, false
		}
		if isRONTrivia(token) {
			continue
		}
		tokens = append(tokens, token)
	}
	return tokens, len(tokens) > 0
}

func parseRONStringListTokens(tokens []string) ([]string, int, bool) {
	if len(tokens) == 0 || tokens[0] != "[" {
		return nil, 0, false
	}
	var items []string
	expectItem := true
	for i := 1; i < len(tokens); i++ {
		switch tok := tokens[i]; tok {
		case "]":
			return items, i + 1, true
		case ",":
			if expectItem {
				return nil, 0, false
			}
			expectItem = true
		default:
			val, ok := unquoteRONString(tok)
			if !expectItem || !ok {
				return nil, 0, false
			}
			items = append(items, val)
			expectItem = false
		}
	}
	return nil, 0, false
}

// parseRONOptionList parses a RON Option<Vec<String>> (None or Some([...])).
func parseRONOptionList(content string) ([]string, bool) {
	tokens, ok := tokenizeRON(content)
	if !ok {
		return nil, false
	}
	if len(tokens) == 1 && tokens[0] == "None" {
		return nil, true
	}
	if len(tokens) < 4 || tokens[0] != "Some" || tokens[1] != "(" || tokens[len(tokens)-1] != ")" {
		return nil, false
	}
	items, consumed, ok := parseRONStringListTokens(tokens[2 : len(tokens)-1])
	if !ok || consumed != len(tokens)-3 {
		return nil, false
	}
	return items, true
}

// parseRONOptionWings parses a RON Option<(Vec<String>, Vec<String>)>.
func parseRONOptionWings(content string) ([]string, []string, bool) {
	tokens, ok := tokenizeRON(content)
	if !ok {
		return nil, nil, false
	}
	if len(tokens) == 1 && tokens[0] == "None" {
		return nil, nil, true
	}
	if len(tokens) < 7 || tokens[0] != "Some" || tokens[1] != "(" || tokens[2] != "(" ||
		tokens[len(tokens)-2] != ")" || tokens[len(tokens)-1] != ")" {
		return nil, nil, false
	}
	inner := tokens[3 : len(tokens)-2]
	left, n1, ok := parseRONStringListTokens(inner)
	if !ok || n1 >= len(inner) || inner[n1] != "," {
		return nil, nil, false
	}
	right, n2, ok := parseRONStringListTokens(inner[n1+1:])
	if !ok {
		return nil, nil, false
	}
	rest := inner[n1+1+n2:]
	if len(rest) > 1 || (len(rest) == 1 && rest[0] != ",") {
		return nil, nil, false
	}
	return left, right, true
}

func formatRONStringList(items []string) string {
	quoted := make([]string, len(items))
	for i, item := range items {
		quoted[i] = `"` + escapeRONString(item) + `"`
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}
