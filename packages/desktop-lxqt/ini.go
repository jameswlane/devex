package main

import "strings"

// setINIValue sets key in section of a Qt settings file and keeps every other
// line. Lines before the first section belong to General. Every occurrence of
// the key changes, because Qt uses the last one.
func setINIValue(content, section, key, value string) string {
	entry := key + "=" + value
	lines := strings.SplitAfter(content, "\n")
	current, header, found := "General", -1, false
	for i, line := range lines {
		text := strings.TrimSpace(line)
		if strings.HasPrefix(text, "[") && strings.HasSuffix(text, "]") {
			current = text[1 : len(text)-1]
			if current == section {
				header = i
			}
			continue
		}
		name, _, ok := strings.Cut(text, "=")
		if ok && current == section && strings.TrimSpace(name) == key {
			lines[i] = strings.Replace(line, text, entry, 1)
			found = true
		}
	}
	if found {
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
