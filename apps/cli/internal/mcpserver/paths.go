package mcpserver

import (
	"cmp"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
)

// pathBelow matches the rest of a path after a directory. A directory name can
// hold spaces; the last element ends at one, because more text can follow.
const pathBelow = `(?:[/\\]+[^\s/\\"':,;\])}]+(?: +[^\s/\\"':,;\])}]+)*)*[/\\]+[^\s/\\"':,;\])}]*`

// fileNamesOnly replaces every path under the configuration directories, the
// config file's directory or the home directory with its last element, so an
// error names a file without telling the client where the user keeps it.
func (s *server) fileNamesOnly(message string) string {
	dirs := append(config.EffectiveConfigDirs(s.opts.Settings), s.opts.Settings.HomeDir)
	for _, file := range []string{viper.ConfigFileUsed(), viper.GetString("config")} {
		if file == "" {
			continue
		}
		dirs = append(dirs, filepath.Dir(file))
		// The file itself: its name can hold characters that end a path below.
		if filepath.Base(file) != file {
			for _, spelling := range spellings(file) {
				message = strings.ReplaceAll(message, spelling, filepath.Base(spelling))
			}
		}
	}
	// The longest directory first: a shorter one may be its parent.
	slices.SortFunc(dirs, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	for _, dir := range dirs {
		for _, spelling := range pathSpellings(dir) {
			under := regexp.MustCompile(regexp.QuoteMeta(spelling) + `(?:` + pathBelow + `)?`)
			message = under.ReplaceAllStringFunc(message, filepath.Base)
		}
		// A relative directory can be an ordinary word, so a path must follow.
		if relative := filepath.Clean(dir); dir != "" && relative != "." && !filepath.IsAbs(relative) {
			for _, spelling := range spellings(relative) {
				under := regexp.MustCompile(`(^|[\s"'(])` + regexp.QuoteMeta(spelling) + pathBelow)
				message = under.ReplaceAllStringFunc(message, func(match string) string {
					lead, below, _ := strings.Cut(match, spelling)
					return lead + filepath.Base(spelling+below)
				})
			}
		}
	}
	return message
}

// homeAsTilde shortens the home directory to ~, which still locates a file
// among the configuration tiers.
func (s *server) homeAsTilde(message string) string {
	for _, spelling := range pathSpellings(s.opts.Settings.HomeDir) {
		message = strings.ReplaceAll(message, spelling, "~")
	}
	return message
}

// pathSpellings returns dir as messages write it: plain, and escaped as %q
// does, which doubles Windows separators, and with its symlinks and Windows
// short names (RUNNER~1) resolved. Relative and root directories are
// left out: they tell nothing about the user and match too much.
func pathSpellings(dir string) []string {
	if !filepath.IsAbs(dir) || filepath.Dir(dir) == filepath.Clean(dir) {
		return nil
	}
	paths := spellings(filepath.Clean(dir))
	if resolved, err := filepath.EvalSymlinks(dir); err == nil && resolved != filepath.Clean(dir) && filepath.Dir(resolved) != resolved {
		paths = append(paths, spellings(resolved)...)
	}
	return paths
}

func spellings(path string) []string {
	quoted := strconv.Quote(path)
	return slices.Compact([]string{quoted[1 : len(quoted)-1], path})
}
