package main

import (
	"strconv"
	"strings"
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
	// QSettings also escapes quotes and backslashes in unquoted paths.
	if !strings.HasPrefix(value, `"`) {
		return strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(value)
	}
	if text, err := strconv.Unquote(value); err == nil {
		return text
	}
	return value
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
	if strings.ContainsAny(value, ",;\"\\=") || strings.TrimSpace(value) != value {
		return strconv.Quote(value)
	}
	return value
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
