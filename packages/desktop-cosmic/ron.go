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

// setRONField sets the field called name in the outer struct of a RON file and
// keeps everything else. It reports false when content isn't one complete struct.
func setRONField(content, name, value string) (string, bool) {
	var closers []string // What the open brackets need, innermost last.
	body := -1           // Where the fields start.
	from, to := -1, -1   // The current value of the field.
	previous, inValue := "", false
	for _, position := range ronToken.FindAllStringIndex(content, -1) {
		token := content[position[0]:position[1]]
		if strings.HasPrefix(token, "/*") && strings.Contains(token[2:], "/*") {
			return "", false // A comment in a comment, which ronToken can't match.
		}
		if strings.HasPrefix(token, "//") || strings.HasPrefix(token, "/*") || strings.HasPrefix(token, "#!") {
			continue
		}
		if token == "/" || token == "r###" || token == `"` || token == "'" || body >= 0 && len(closers) == 0 {
			return "", false
		}
		if previous == ":" && (token == "," || token == ")") {
			return "", false // A field without a value.
		}
		if inValue && len(closers) == 1 && (token == "," || token == ")") {
			inValue = false
		}
		if inValue {
			if from < 0 {
				from = position[0]
			}
			to = position[1]
		}
		if len(closers) == 1 && previous == name && token == ":" {
			inValue = true
		}
		if closer, ok := ronClosers[token]; ok {
			if body < 0 {
				if token != "(" {
					return "", false
				}
				body = position[1]
			}
			closers = append(closers, closer)
		} else if token == ")" || token == "]" || token == "}" {
			if len(closers) == 0 || closers[len(closers)-1] != token {
				return "", false
			}
			closers = closers[:len(closers)-1]
		}
		previous = token
	}
	if body < 0 || len(closers) > 0 {
		return "", false
	}
	if from < 0 {
		return content[:body] + "\n    " + name + ": " + value + "," + content[body:], true
	}
	return content[:from] + value + content[to:], true
}
