package redact

import (
	"sort"
	"strings"
)

const placeholder = "[REDACTED]"

// Values replaces every occurrence of any non-empty value in text with
// [REDACTED]. It matches every value against the original text and merges
// overlapping ranges, because replacing one value first would hide another
// that overlaps it.
func Values(text string, values []string) string {
	if text == "" || len(values) == 0 {
		return text
	}
	type matchRange struct {
		start int
		end   int
	}
	var ranges []matchRange
	for _, sensitive := range values {
		if sensitive == "" {
			continue
		}
		for offset := 0; offset < len(text); {
			idx := strings.Index(text[offset:], sensitive)
			if idx < 0 {
				break
			}
			start := offset + idx
			ranges = append(ranges, matchRange{start: start, end: start + len(sensitive)})
			offset = start + 1
		}
	}
	if len(ranges) == 0 {
		return text
	}
	sort.Slice(ranges, func(i, j int) bool {
		return ranges[i].start < ranges[j].start
	})

	var out strings.Builder
	cur := ranges[0]
	pos := 0
	for _, next := range ranges[1:] {
		if next.start < cur.end {
			if next.end > cur.end {
				cur.end = next.end
			}
			continue
		}
		out.WriteString(text[pos:cur.start])
		out.WriteString(placeholder)
		pos = cur.end
		cur = next
	}
	out.WriteString(text[pos:cur.start])
	out.WriteString(placeholder)
	out.WriteString(text[cur.end:])
	return out.String()
}
