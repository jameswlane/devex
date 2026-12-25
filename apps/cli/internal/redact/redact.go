package redact

import (
	"regexp"
	"sort"
	"strings"
)

const placeholder = "[REDACTED]"

type textRange struct {
	start int
	end   int
}

// Values replaces every occurrence of any non-empty value in text with
// [REDACTED]. It matches every value against the original text and merges
// overlapping ranges, because replacing one value first would hide another
// that overlaps it.
func Values(text string, values []string) string {
	return replaceRanges(text, mergeRanges(findValueRanges(text, values)), placeholder)
}

// Pattern replaces each match of pattern in text with replacement, widening
// each replaced range to cover any known values that overlap it. When
// replacement begins with "${1}", the first capture group is kept and only
// the text after it is replaced and widened; that group must start the match
// and take part in every match.
func Pattern(text string, pattern *regexp.Regexp, replacement string, values []string) string {
	replacement, keepLabel := strings.CutPrefix(replacement, "${1}")
	valueRanges := mergeRanges(findValueRanges(text, values))
	matches := pattern.FindAllStringSubmatchIndex(text, -1)
	ranges := make([]textRange, 0, len(matches))
	for _, match := range matches {
		r := textRange{start: match[0], end: match[1]}
		if keepLabel {
			r.start = match[3]
		}
		// valueRanges are already merged, so one pass covers chained overlaps.
		for _, v := range valueRanges {
			if v.start < r.end && v.end > r.start {
				r.start = min(r.start, v.start)
				r.end = max(r.end, v.end)
			}
		}
		ranges = append(ranges, r)
	}
	return replaceRanges(text, mergeRanges(ranges), replacement)
}

func findValueRanges(text string, values []string) []textRange {
	var ranges []textRange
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
			ranges = append(ranges, textRange{start: start, end: start + len(sensitive)})
			offset = start + 1
		}
	}
	return ranges
}

func mergeRanges(ranges []textRange) []textRange {
	if len(ranges) == 0 {
		return nil
	}
	sort.Slice(ranges, func(i, j int) bool {
		return ranges[i].start < ranges[j].start
	})
	merged := ranges[:1]
	for _, next := range ranges[1:] {
		last := &merged[len(merged)-1]
		if next.start < last.end {
			last.end = max(last.end, next.end)
			continue
		}
		merged = append(merged, next)
	}
	return merged
}

func replaceRanges(text string, ranges []textRange, replacement string) string {
	var out strings.Builder
	pos := 0
	for _, r := range ranges {
		out.WriteString(text[pos:r.start])
		out.WriteString(replacement)
		pos = r.end
	}
	out.WriteString(text[pos:])
	return out.String()
}
