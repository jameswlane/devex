package main

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// pep503Separator matches runs of PEP 503 separator characters.
var pep503Separator = regexp.MustCompile(`[-_.]+`)

// specifierPattern splits a Python requirement into name, optional extras, and
// optional version clauses.
var specifierPattern = regexp.MustCompile(`^([^\[=!~<>@\s;]+)(?:\[[^\]]*\])?\s*(.*)$`)

var clausePattern = regexp.MustCompile(`^(===|==|!=|~=|>=|<=|>|<)\s*(.+)$`)

// extractPackageName strips environment markers, direct URL references, extras,
// and version specifiers from a requirement string.
func extractPackageName(specifier string) string {
	s := strings.TrimSpace(specifier)
	if before, _, ok := strings.Cut(s, ";"); ok {
		s = strings.TrimSpace(before)
	}
	if before, _, ok := strings.Cut(s, "@"); ok {
		s = strings.TrimSpace(before)
	}
	m := specifierPattern.FindStringSubmatch(s)
	if m == nil {
		return s
	}
	return strings.TrimSpace(m[1])
}

// normalizePackageName returns the PEP 503 normalized name for a package or
// requirement specifier (lowercase, runs of '-', '_', '.' collapsed to '-').
func normalizePackageName(specifier string) string {
	name := extractPackageName(specifier)
	if name == "" {
		return ""
	}
	return pep503Separator.ReplaceAllString(strings.ToLower(name), "-")
}

func splitSpecifier(specifier string) (name, operator, version string) {
	s := strings.TrimSpace(specifier)
	if before, _, ok := strings.Cut(s, ";"); ok {
		s = strings.TrimSpace(before)
	}
	m := specifierPattern.FindStringSubmatch(s)
	if m == nil {
		return specifier, "", ""
	}
	rest := strings.TrimSpace(m[2])
	if rest == "" {
		return m[1], "", ""
	}
	// When a specifier has a single clause, return it directly for callers
	// that inspect one operator/version pair.
	if !strings.Contains(rest, ",") {
		if cm := clausePattern.FindStringSubmatch(rest); cm != nil {
			return m[1], cm[1], strings.TrimSpace(cm[2])
		}
	}
	return m[1], "", ""
}

// satisfiesSpecifier reports whether installedVersion meets every version
// clause in specifier (if any).
func satisfiesSpecifier(installedVersion, specifier string) bool {
	s := strings.TrimSpace(specifier)
	if before, _, ok := strings.Cut(s, ";"); ok {
		s = strings.TrimSpace(before)
	}
	if before, _, ok := strings.Cut(s, "@"); ok {
		s = strings.TrimSpace(before)
	}
	m := specifierPattern.FindStringSubmatch(s)
	if m == nil {
		return true
	}
	rest := strings.TrimSpace(m[2])
	if rest == "" {
		return true
	}
	for _, raw := range strings.Split(rest, ",") {
		clause := strings.TrimSpace(raw)
		if clause == "" {
			continue
		}
		cm := clausePattern.FindStringSubmatch(clause)
		if cm == nil {
			return false
		}
		if !satisfies(installedVersion, cm[1], strings.TrimSpace(cm[2])) {
			return false
		}
	}
	return true
}

// versionPattern reads a Python version (PEP 440) in any spelling pip accepts:
// epoch, release, pre-release, post-release, development release, local label.
var versionPattern = regexp.MustCompile(`^v?(?:(\d+)!)?(\d+(?:\.\d+)*)` +
	`(?:[-_.]?(alpha|a|beta|b|preview|pre|rc|c)[-_.]?(\d*))?` +
	`(?:-(\d+)|[-_.]?(post|rev|r)[-_.]?(\d*))?` +
	`(?:[-_.]?(dev)[-_.]?(\d*))?(?:\+(.+))?$`)

type pythonVersion struct {
	release []int // without trailing zeros, because 1.0 equals 1
	parts   int   // how many release numbers were written
	epoch   int
	suffix  []int // orders 1.0.dev1 < 1.0a1 < 1.0rc1 < 1.0 < 1.0.post1
	local   string
}

func parsePythonVersion(s string) (pythonVersion, bool) {
	m := versionPattern.FindStringSubmatch(strings.ToLower(strings.TrimSpace(s)))
	if m == nil {
		return pythonVersion{}, false
	}
	number := func(s string) int {
		n, _ := strconv.Atoi(s) // an omitted number is 0
		return n
	}
	const none = 1 << 30
	pre, post, dev := none, -1, none
	switch {
	case m[3] != "":
		pre = map[byte]int{'a': 0, 'b': 1, 'c': 2, 'r': 2, 'p': 2}[m[3][0]]
	case m[8] != "" && m[5] == "" && m[6] == "":
		pre = -1
	}
	if m[5] != "" || m[6] != "" {
		post = number(m[5] + m[7])
	}
	if m[8] != "" {
		dev = number(m[9])
	}
	v := pythonVersion{
		epoch:  number(m[1]),
		suffix: []int{pre, number(m[4]), post, dev},
		local:  strings.NewReplacer("-", ".", "_", ".").Replace(m[10]),
	}
	for _, part := range strings.Split(m[2], ".") {
		v.release = append(v.release, number(part))
	}
	v.parts = len(v.release)
	for len(v.release) > 1 && v.release[len(v.release)-1] == 0 {
		v.release = v.release[:len(v.release)-1]
	}
	return v, true
}

// compare orders two versions without their local labels.
func (v pythonVersion) compare(other pythonVersion) int {
	if v.epoch != other.epoch {
		return v.epoch - other.epoch
	}
	if c := slices.Compare(v.release, other.release); c != 0 {
		return c
	}
	return slices.Compare(v.suffix, other.suffix)
}

// satisfies reports whether the installed version meets a version clause.
func satisfies(installed, operator, wanted string) bool {
	if operator == "===" {
		return strings.EqualFold(strings.TrimSpace(installed), strings.TrimSpace(wanted))
	}
	have, ok := parsePythonVersion(installed)
	want, wantOK := parsePythonVersion(wanted)
	if !ok || !wantOK {
		return operator == "==" && strings.EqualFold(installed, wanted)
	}
	cmp := have.compare(want)
	equal := cmp == 0 && (want.local == "" || want.local == have.local)
	switch operator {
	case "==":
		return equal
	case "!=":
		return !equal
	case ">=":
		return cmp >= 0
	case "<=":
		return cmp <= 0
	case ">":
		return cmp > 0
	case "<":
		return cmp < 0
	default: // ~=2.2 means 2.2 or later within 2.*
		if want.parts < 2 || have.epoch != want.epoch || cmp < 0 {
			return false
		}
		for i := range want.parts - 1 {
			if at(have.release, i) != at(want.release, i) {
				return false
			}
		}
		return true
	}
}

// at returns a release number, or 0 for one that was left out.
func at(release []int, i int) int {
	if i < len(release) {
		return release[i]
	}
	return 0
}
