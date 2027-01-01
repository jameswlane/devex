package main

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// specifierPattern splits what validatePackageName accepts: a name, extras and
// one version clause.
var specifierPattern = regexp.MustCompile(`^([^\[=!~<>]+)(?:\[[^\]]*\])?(?:(==|!=|~=|>=|<=|>|<)(.*))?$`)

// pep503Separator matches runs of PEP 503 separator characters.
var pep503Separator = regexp.MustCompile(`[-_.]+`)

func splitSpecifier(specifier string) (name, operator, version string) {
	m := specifierPattern.FindStringSubmatch(strings.TrimSpace(specifier))
	if m == nil {
		return specifier, "", ""
	}
	return strings.TrimSpace(m[1]), m[2], strings.TrimSpace(m[3])
}

// normalizePackageName returns the PEP 503 normalized name for a package or
// requirement specifier (lowercase, runs of '-', '_', '.' collapsed to '-').
func normalizePackageName(specifier string) string {
	name, _, _ := splitSpecifier(specifier)
	return pep503Separator.ReplaceAllString(strings.ToLower(strings.TrimSpace(name)), "-")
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
	pre     bool // a pre-release or development release
	post    bool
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
		pre:    m[3] != "" || m[8] != "",
		post:   post >= 0,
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
	have, ok := parsePythonVersion(installed)
	want, wantOK := parsePythonVersion(wanted)
	if !ok || !wantOK {
		return operator == "==" && strings.EqualFold(installed, wanted)
	}
	cmp := have.compare(want)
	equal := cmp == 0 && (want.local == "" || want.local == have.local)
	sameRelease := have.epoch == want.epoch && slices.Equal(have.release, want.release)
	switch operator {
	case "==":
		return equal
	case "!=":
		return !equal
	case ">=":
		return cmp >= 0
	case "<=":
		return cmp <= 0
	case ">": // >1.0 leaves out 1.0.post1
		return cmp > 0 && (!have.post || want.post || !sameRelease)
	case "<": // <1.0 leaves out 1.0rc1
		return cmp < 0 && (!have.pre || want.pre || !sameRelease)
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
