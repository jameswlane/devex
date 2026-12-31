package main

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf16"
)

// findINI returns the lines that set key in section of a Qt settings file, and
// the last header of that section or -1. Lines before the first section belong
// to General.
func findINI(lines []string, section, key string) (header int, entries []int) {
	current, header := "General", -1
	for i, line := range lines {
		text := strings.TrimSpace(line)
		if name, ok := strings.CutPrefix(text, "["); ok {
			name, _, _ = strings.Cut(name, "]") // A comment can follow.
			if current = strings.TrimSpace(name); current == section {
				header = i
			}
			continue
		}
		name, _, ok := strings.Cut(text, "=")
		if ok && current == section && strings.TrimSpace(name) == key {
			entries = append(entries, i)
		}
	}
	return header, entries
}

// rawINIValue returns the value of key in section. Qt uses the last one.
func rawINIValue(content, section, key string) string {
	lines := strings.Split(content, "\n")
	_, entries := findINI(lines, section, key)
	if len(entries) == 0 {
		return ""
	}
	_, value, _ := strings.Cut(lines[entries[len(entries)-1]], "=")
	return strings.TrimSpace(withoutComment(value))
}

func iniValue(content, section, key string) string {
	value := rawINIValue(content, section, key)
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		value = value[1 : len(value)-1]
	}
	if strings.HasPrefix(value, "@@") {
		value = value[1:]
	}
	if !strings.Contains(value, `\`) {
		return value
	}
	// QSettings consumes all consecutive hex digits for a UTF-16 code unit.
	units := utf16.Encode([]rune(value))
	out := units[:0]
	for len(units) > 0 {
		c := units[0]
		units = units[1:]
		if c == '\\' && len(units) > 0 {
			var ok bool
			c, units, ok = qtEscape(units)
			if !ok {
				continue
			}
		}
		out = append(out, c)
	}
	return string(utf16.Decode(out))
}

const (
	qtControls = "\a\b\f\n\r\t\v\\\""
	qtCodes    = `abfnrtv\"`
)

func qtEscape(s []uint16) (uint16, []uint16, bool) {
	if i := strings.IndexRune(qtCodes, rune(s[0])); i >= 0 {
		return uint16(qtControls[i]), s[1:], true
	}
	if s[0] == '\'' || s[0] == '?' {
		return s[0], s[1:], true
	}
	base := uint16(8)
	if s[0] == 'x' {
		base = 16
		s = s[1:]
	} else if s[0] < '0' || s[0] > '7' {
		return 0, s[1:], false
	}
	var code uint16
	for i, c := range s {
		digit := strings.IndexRune("0123456789abcdef", unicode.ToLower(rune(c)))
		if digit < 0 || digit >= int(base) {
			return code, s[i:], i > 0
		}
		code = code*base + uint16(digit) // #nosec G115 -- digit is below base
	}
	return code, nil, len(s) > 0
}

// setINIValue sets every occurrence of key in section, and keeps every other line.
func setINIValue(content, section, key, value string) string {
	entry := key + "=" + value
	lines := strings.SplitAfter(content, "\n")
	header, entries := findINI(lines, section, key)
	for _, i := range entries {
		line := strings.TrimSpace(withoutComment(lines[i]))
		lines[i] = strings.Replace(lines[i], line, entry, 1)
	}
	if len(entries) > 0 {
		return strings.Join(lines, "")
	}
	if header >= 0 {
		lines[header] = strings.TrimSuffix(lines[header], "\n") + "\n" + entry + "\n"
		return strings.Join(lines, "")
	}
	if content != "" {
		content = strings.TrimSuffix(content, "\n") + "\n\n"
	}
	return content + "[" + section + "]\n" + entry + "\n"
}

func qtString(value string) string {
	var out strings.Builder
	if strings.HasPrefix(value, "@") {
		out.WriteByte('@')
	}
	hex := false
	for _, r := range value {
		i := strings.IndexRune(qtControls, r)
		switch {
		case i >= 0:
			out.WriteByte('\\')
			out.WriteByte(qtCodes[i])
		case r < 32 || hex && strings.ContainsRune("0123456789abcdefABCDEF", r):
			fmt.Fprintf(&out, `\x%x`, r)
			hex = true
			continue
		default:
			out.WriteRune(r)
		}
		hex = false
	}
	if strings.ContainsAny(value, ",;=") || strings.TrimSpace(value) != value {
		return `"` + out.String() + `"`
	}
	return out.String()
}

func withoutComment(line string) string {
	quoted, escape := false, false
	for i, c := range line {
		switch {
		case escape:
			escape = false
		case c == '\\':
			escape = true
		case c == '"':
			quoted = !quoted
		case c == ';' && !quoted:
			return line[:i]
		}
	}
	return line
}
