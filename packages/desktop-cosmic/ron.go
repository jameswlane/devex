package main

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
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

// hasUnsupportedRON reports whether content has valid RON that DevEx can't edit:
// a comment in a comment, or a raw string with more than two hashes.
func hasUnsupportedRON(content string) bool {
	for _, token := range ronToken.FindAllString(content, -1) {
		if isInvalidRONToken(token) {
			return len(token) > 1
		}
	}
	return false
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
		return unescapeRONDoubleQuoted(token[1 : len(token)-1])
	default:
		return "", false
	}
}

func decodeRONUnicodeEscape(raw string, pos int) (rune, int, bool) {
	if pos < len(raw) && raw[pos] == '{' {
		end := strings.IndexByte(raw[pos+1:], '}')
		if end < 1 || end > 6 {
			return 0, 0, false
		}
		v, err := strconv.ParseUint(raw[pos+1:pos+1+end], 16, 32)
		if err != nil || v > utf8.MaxRune || !utf8.ValidRune(rune(v)) {
			return 0, 0, false
		}
		return rune(v), pos + 1 + end + 1, true
	}
	if pos+4 > len(raw) {
		return 0, 0, false
	}
	v, err := strconv.ParseUint(raw[pos:pos+4], 16, 16)
	if err != nil || !utf8.ValidRune(rune(v)) {
		return 0, 0, false
	}
	return rune(v), pos + 4, true
}

func decodeRONEscape(raw string, pos int) (rune, int, bool) {
	if pos >= len(raw) {
		return 0, 0, false
	}
	switch raw[pos] {
	case '"', '\'', '\\':
		return rune(raw[pos]), pos + 1, true
	case 'n':
		return '\n', pos + 1, true
	case 'r':
		return '\r', pos + 1, true
	case 't':
		return '\t', pos + 1, true
	case '0':
		return 0, pos + 1, true
	case 'b':
		return '\b', pos + 1, true
	case 'f':
		return '\f', pos + 1, true
	case 'x':
		if pos+3 > len(raw) {
			return 0, 0, false
		}
		v, err := strconv.ParseUint(raw[pos+1:pos+3], 16, 8)
		if err != nil {
			return 0, 0, false
		}
		return rune(v), pos + 3, true
	case 'u':
		return decodeRONUnicodeEscape(raw, pos+1)
	default:
		return 0, 0, false
	}
}

func unescapeRONDoubleQuoted(raw string) (string, bool) {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); {
		if raw[i] != '\\' {
			b.WriteByte(raw[i])
			i++
			continue
		}
		r, next, ok := decodeRONEscape(raw, i+1)
		if !ok {
			return "", false
		}
		b.WriteRune(r)
		i = next
	}
	return b.String(), true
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

type ronStringItem struct {
	raw   string
	value string
}

func parseRONStringListTokens(tokens []string) ([]ronStringItem, int, bool) {
	if len(tokens) == 0 || tokens[0] != "[" {
		return nil, 0, false
	}
	var items []ronStringItem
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
			items = append(items, ronStringItem{raw: tok, value: val})
			expectItem = false
		}
	}
	return nil, 0, false
}

// parseRONStringList parses a top-level RON Vec<String> ([...]).
func parseRONStringList(content string) ([]ronStringItem, bool) {
	tokens, ok := tokenizeRON(content)
	if !ok {
		return nil, false
	}
	items, consumed, ok := parseRONStringListTokens(tokens)
	if !ok || consumed != len(tokens) {
		return nil, false
	}
	return items, true
}

// parseRONOptionList parses a RON Option<Vec<String>> (None or Some([...])).
func parseRONOptionList(content string) ([]ronStringItem, bool) {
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
func parseRONOptionWings(content string) ([]ronStringItem, []ronStringItem, bool) {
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

func rawRONItems(items []ronStringItem) []string {
	raw := make([]string, len(items))
	for i, item := range items {
		raw[i] = item.raw
	}
	return raw
}

func quoteRONStrings(items []string) []string {
	quoted := make([]string, len(items))
	for i, item := range items {
		quoted[i] = `"` + escapeRONString(item) + `"`
	}
	return quoted
}

func formatRONRawList(rawTokens []string) string {
	return "[" + strings.Join(rawTokens, ", ") + "]"
}

type ronField struct {
	name  string
	value []string
}

func scanRONField(tokens []string, start int) (ronField, int, bool) {
	if start+2 >= len(tokens) || tokens[start+1] != ":" {
		return ronField{}, 0, false
	}
	name := tokens[start]
	var closers []string
	i := start + 2
	for ; i < len(tokens); i++ {
		tok := tokens[i]
		if len(closers) == 0 && tok == "," {
			break
		}
		var ok bool
		closers, ok = stepRONBracket(closers, tok)
		if !ok {
			return ronField{}, 0, false
		}
	}
	if len(closers) != 0 || i == start+2 {
		return ronField{}, 0, false
	}
	next := i
	if next < len(tokens) && tokens[next] == "," {
		next++
	}
	return ronField{name: name, value: tokens[start+2 : i]}, next, true
}

// parseRONTopLevelFields reads the fields of a RON struct. It reports false for a
// repeated field, which COSMIC refuses.
func parseRONTopLevelFields(content string) ([]ronField, bool) {
	tokens, ok := tokenizeRON(content)
	if !ok || len(tokens) < 2 || tokens[0] != "(" || tokens[len(tokens)-1] != ")" {
		return nil, false
	}
	inner := tokens[1 : len(tokens)-1]
	var fields []ronField
	seen := make(map[string]bool)
	for pos := 0; pos < len(inner); {
		f, next, ok := scanRONField(inner, pos)
		if !ok || seen[f.name] {
			return nil, false
		}
		seen[f.name] = true
		fields = append(fields, f)
		pos = next
	}
	return fields, true
}

func isRONUint64(tok string) bool {
	if tok == "" || tok[0] < '0' || tok[0] > '9' {
		return false
	}
	digits, base := strings.ReplaceAll(tok, "_", ""), 10
	for prefix, prefixBase := range map[string]int{"0x": 16, "0o": 8, "0b": 2} {
		if rest, ok := strings.CutPrefix(digits, prefix); ok {
			digits, base = rest, prefixBase
			break
		}
	}
	_, err := strconv.ParseUint(digits, base, 64)
	return err == nil
}

func isRONFloat32(tokens []string) bool {
	if len(tokens) == 0 {
		return false
	}
	joined := strings.ReplaceAll(strings.Join(tokens, ""), "_", "")
	if !strings.ContainsAny(joined, "0123456789") {
		return false
	}
	v, err := strconv.ParseFloat(joined, 32)
	return err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
}

func isRONFloat32Triple(tokens []string) bool {
	var count int
	start := 0
	for i := 0; i <= len(tokens); i++ {
		if i < len(tokens) && tokens[i] != "," {
			continue
		}
		if i == start {
			return i == len(tokens) && count == 3
		}
		if !isRONFloat32(tokens[start:i]) {
			return false
		}
		count++
		start = i + 1
	}
	return count == 3
}

func isValidScalingMode(val []string) bool {
	if len(val) == 1 {
		return val[0] == "Stretch" || val[0] == "Zoom"
	}
	if len(val) < 5 || val[0] != "Fit" || val[1] != "(" || val[len(val)-1] != ")" {
		return false
	}
	open, closeTok := val[2], val[len(val)-2]
	if (open != "(" || closeTok != ")") && (open != "[" || closeTok != "]") {
		return false
	}
	return isRONFloat32Triple(val[3 : len(val)-2])
}

func validBackgroundEntryField(name string, val []string) bool {
	switch name {
	case "output":
		if len(val) != 1 {
			return false
		}
		_, ok := unquoteRONString(val[0])
		return ok
	case "filter_by_theme":
		return len(val) == 1 && (val[0] == "true" || val[0] == "false")
	case "rotation_frequency", "transition_duration":
		return len(val) == 1 && isRONUint64(val[0])
	case "filter_method":
		return len(val) == 1 && (val[0] == "Nearest" || val[0] == "Linear" || val[0] == "Lanczos")
	case "scaling_mode":
		return isValidScalingMode(val)
	case "sampling_method":
		return len(val) == 1 && (val[0] == "Alphanumeric" || val[0] == "Random")
	default:
		return true
	}
}

// backgroundEntryFields are all the cosmic-bg Entry fields in 1.12.0. It refuses
// an entry with any other field, but a newer COSMIC can have more.
var backgroundEntryFields = []string{
	"output", "source", "filter_by_theme", "rotation_frequency", "transition_duration",
	"filter_method", "scaling_mode", "sampling_method",
}

// setBackgroundSource sets the source of a cosmic-bg Entry and keeps its other
// fields. It also returns the fields that COSMIC 1.12.0 doesn't have. It reports
// false when content isn't an entry.
func setBackgroundSource(content, source string) (string, []string, bool) {
	fields, ok := parseRONTopLevelFields(content)
	if !ok {
		return "", nil, false
	}
	var unknown []string
	needsFilter := true // COSMIC 1.0.9 can't read an entry without it.
	for _, f := range fields {
		if f.name == "filter_by_theme" {
			needsFilter = false
		}
		if !slices.Contains(backgroundEntryFields, f.name) {
			unknown = append(unknown, f.name)
		}
	}
	edited, ok := setRONField(content, "source", source)
	if ok && needsFilter {
		edited, ok = setRONField(edited, "filter_by_theme", "false")
	}
	return edited, unknown, ok
}

// requiredBackgroundEntryFields are the cosmic-bg Entry fields without a serde
// default in both 1.0.9 and 1.12.0, excluding source and filter_by_theme (which set-background writes).
var requiredBackgroundEntryFields = []string{"output", "rotation_frequency"}

// invalidBackgroundEntryField checks known cosmic-bg Entry fields (1.0.9 and
// 1.12.0) and required fields in a parseable RON struct. Unknown fields and
// unparseable files are ignored here (unparseable files are replaced with a
// safety copy by set-background).
func invalidBackgroundEntryField(content string) (string, string, bool) {
	fields, ok := parseRONTopLevelFields(content)
	if !ok {
		return "", "", false
	}
	seen := make(map[string]bool, len(fields))
	for _, f := range fields {
		if !validBackgroundEntryField(f.name, f.value) {
			return f.name, "invalid", true
		}
		seen[f.name] = true
	}
	for _, req := range requiredBackgroundEntryFields {
		if !seen[req] {
			return req, "missing required", true
		}
	}
	return "", "", false
}
