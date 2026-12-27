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

// fileNamesOnly replaces every path under the configuration directories, the
// config file's directory or the home directory with its last element, so an
// error names a file without telling the client where the user keeps it.
func (s *server) fileNamesOnly(message string) string {
	dirs := append(config.EffectiveConfigDirs(s.opts.Settings), s.opts.Settings.HomeDir)
	for _, file := range []string{viper.ConfigFileUsed(), viper.GetString("config")} {
		if file != "" {
			dirs = append(dirs, filepath.Dir(file))
		}
	}
	// The longest directory first: a shorter one may be its parent.
	slices.SortFunc(dirs, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	for _, dir := range dirs {
		for _, spelling := range pathSpellings(dir) {
			under := regexp.MustCompile(regexp.QuoteMeta(spelling) + `(?:[/\\]+[^\s"':,;\])}]*)?`)
			message = under.ReplaceAllStringFunc(message, filepath.Base)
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
// does, which doubles Windows separators. Relative and root directories are
// left out: they tell nothing about the user and match too much.
func pathSpellings(dir string) []string {
	if !filepath.IsAbs(dir) || filepath.Dir(dir) == filepath.Clean(dir) {
		return nil
	}
	dir = filepath.Clean(dir)
	return slices.Compact([]string{strings.Trim(strconv.Quote(dir), `"`), dir})
}
