// Package gitsettings defines the shared validation and canonicalization rules
// for Git configuration keys (section[.subsection].key) and values used by the
// CLI, undo validation, and tool-git.
package gitsettings

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// KeyPattern is the Go/JSON-Schema regular expression matching a syntactically
// valid Git configuration key (section[.subsection].key). It contains no comma
// so it can be embedded directly in a `devex:"keys=..."` struct tag.
const KeyPattern = `^[A-Za-z0-9][A-Za-z0-9-]*(\.[^\x00-\x1f\x7f-\x9f]+)?\.[A-Za-z][A-Za-z0-9-]*$`

// CheckKey validates a Git configuration key for use in settings.
//
// Keys have the form section[.subsection].key where:
//   - section starts with an ASCII letter or digit and contains ASCII letters, digits, or '-'
//   - optional subsection is non-empty, may contain dots, and contains no control characters
//   - key starts with an ASCII letter and contains ASCII letters, digits, or '-'
//
// Git treats section and key case-insensitively and subsection case-sensitively.
// user.name, user.email, and alias.* are rejected because they have dedicated
// top-level configuration fields with stricter rules.
func CheckKey(key string) error {
	section, _, name, hasSubsection, ok := parseKey(key)
	if !ok {
		return fmt.Errorf("invalid Git setting key %q: must be section[.subsection].key", key)
	}
	if strings.EqualFold(section, "alias") {
		return fmt.Errorf("git setting %q is not allowed under settings; use aliases instead", key)
	}
	if !hasSubsection && strings.EqualFold(section, "user") {
		if strings.EqualFold(name, "name") {
			return fmt.Errorf("git setting %q is not allowed under settings; use top-level name instead", key)
		}
		if strings.EqualFold(name, "email") {
			return fmt.Errorf("git setting %q is not allowed under settings; use top-level email instead", key)
		}
	}
	return nil
}

// CanonicalKey returns Git's canonical identity for a syntactically valid key:
// lowercased section and key, with the subsection kept in its original case.
func CanonicalKey(key string) (string, bool) {
	section, subsection, name, hasSubsection, ok := parseKey(key)
	if !ok {
		return "", false
	}
	if hasSubsection {
		return strings.ToLower(section) + "." + subsection + "." + strings.ToLower(name), true
	}
	return strings.ToLower(section) + "." + strings.ToLower(name), true
}

// CheckValue validates a Git configuration value for key. Values must be
// non-empty valid UTF-8 and must not contain control characters other than tab.
// Errors name the key and never echo the value.
func CheckValue(key, value string) error {
	if value == "" {
		return fmt.Errorf("git setting %q value cannot be empty", key)
	}
	if !utf8.ValidString(value) {
		return fmt.Errorf("git setting %q value must be valid UTF-8", key)
	}
	for _, r := range value {
		if r != '\t' && unicode.IsControl(r) {
			return fmt.Errorf("git setting %q value cannot contain control characters", key)
		}
	}
	return nil
}

// Check validates every entry in settings, rejecting invalid keys, invalid
// values, and distinct keys that name the same Git setting (case-insensitive
// section and key, case-sensitive subsection). Every problem is reported in
// sorted key order without echoing values.
func Check(settings map[string]string) error {
	seen := make(map[string]string, len(settings))
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(settings)) {
		if err := CheckKey(key); err != nil {
			errs = append(errs, err)
		} else {
			canon, _ := CanonicalKey(key)
			if prev, dup := seen[canon]; dup {
				errs = append(errs, fmt.Errorf("git setting %q duplicates %q", key, prev))
			} else {
				seen[canon] = key
			}
		}
		if err := CheckValue(key, settings[key]); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func parseKey(key string) (section, subsection, name string, hasSubsection, ok bool) {
	if !utf8.ValidString(key) {
		return "", "", "", false, false
	}
	firstDot := strings.IndexByte(key, '.')
	lastDot := strings.LastIndexByte(key, '.')
	if firstDot <= 0 || lastDot == len(key)-1 {
		return "", "", "", false, false
	}
	section = key[:firstDot]
	name = key[lastDot+1:]
	if !validSection(section) || !validName(name) {
		return "", "", "", false, false
	}
	if firstDot != lastDot {
		hasSubsection = true
		subsection = key[firstDot+1 : lastDot]
		if subsection == "" {
			return "", "", "", false, false
		}
		for _, r := range subsection {
			if unicode.IsControl(r) {
				return "", "", "", false, false
			}
		}
	}
	return section, subsection, name, hasSubsection, true
}

func validSection(s string) bool {
	if len(s) == 0 || !isASCIIAlphaNum(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isASCIIAlphaNum(s[i]) && s[i] != '-' {
			return false
		}
	}
	return true
}

func validName(s string) bool {
	if len(s) == 0 || !isASCIIAlpha(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isASCIIAlphaNum(s[i]) && s[i] != '-' {
			return false
		}
	}
	return true
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isASCIIAlphaNum(b byte) bool {
	return isASCIIAlpha(b) || (b >= '0' && b <= '9')
}
