package tryrun

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/trybox"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

func scriptURL(opt types.InstallOption) string {
	if opt.Provider != "curlpipe" && opt.Provider != "script" {
		return ""
	}
	if url := opt.DownloadURL(); url != "" {
		return url
	}
	for _, field := range strings.Fields(opt.InstallCommand()) {
		field = strings.Trim(field, "'\"")
		if strings.HasPrefix(field, "https://") || strings.HasPrefix(field, "http://") {
			return field
		}
	}
	return ""
}

func inspectScript(ctx context.Context, url string) string {
	const unavailable = "the install script couldn't be searched"
	const limit = 2 << 20
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return unavailable
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return unavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return unavailable
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(data) == 0 || len(data) > limit {
		return unavailable
	}
	return unsupported(string(data))
}

var unitDirs = []string{"/etc/systemd/system", "/etc/systemd/user", "/usr/lib/systemd/system", "/usr/lib/systemd/user", "/lib/systemd/system", "/lib/systemd/user", "/usr/local/lib/systemd/system", "/usr/local/lib/systemd/user", "/etc/init.d", trybox.Home + "/.config/systemd/user", trybox.Home + "/.local/share/systemd/user"}

var unitTypes = []string{".service", ".socket", ".timer", ".path"}

type units map[string]bool

func snapshot(dirs []string) (units, error) {
	files := units{}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			// Packages also install units as links, for example to /opt.
			info, err := os.Stat(filepath.Join(dir, e.Name()))
			if os.IsNotExist(err) || err == nil && !info.Mode().IsRegular() {
				continue
			}
			if err != nil {
				return nil, err
			}
			if filepath.Base(dir) == "init.d" || slices.Contains(unitTypes, filepath.Ext(e.Name())) {
				files[filepath.Join(dir, e.Name())] = true
			}
		}
	}
	return files, nil
}

func enabledUnit(path string) (bool, error) {
	if filepath.Base(filepath.Dir(path)) == "init.d" {
		return true, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return false, fmt.Errorf("can't check unit %s", path)
	}
	for line := range strings.Lines(string(data)) {
		if strings.TrimSpace(line) == "[Install]" {
			return true, nil
		}
	}
	return false, nil
}

func unitOwner(file string, apps []types.CrossPlatformApp) string {
	unit := file
	if slices.Contains(unitTypes, filepath.Ext(file)) {
		unit = strings.TrimSuffix(strings.TrimSuffix(file, filepath.Ext(file)), "@")
	}
	if unit == "" {
		return ""
	}
	for _, a := range apps {
		if strings.EqualFold(unit, a.Name) || slices.ContainsFunc(a.SelectedOption().Packages(), func(pkg string) bool { return strings.EqualFold(pkg, unit) }) {
			return a.Name
		}
	}
	return ""
}

// packageOf asks the package manager which package a file belongs to. It may
// know a unit in /lib by its path in /usr/lib, or the other way around.
func packageOf(ctx context.Context, path string) string {
	other := "/usr" + path
	if rest, ok := strings.CutPrefix(path, "/usr/lib/"); ok {
		other = "/lib/" + rest
	}
	for _, query := range [][]string{{"dpkg-query", "-S"}, {"rpm", "-qf", "--qf", "%{NAME}\n"}, {"pacman", "-Qoq"}} {
		if _, err := exec.LookPath(query[0]); err != nil {
			continue
		}
		for _, name := range []string{path, other} {
			out, err := exec.CommandContext(ctx, query[0], append(slices.Clone(query[1:]), name)...).Output()
			if err == nil {
				line, _, _ := strings.Cut(string(out), "\n")
				name, _, _ := strings.Cut(line, ":")
				return strings.TrimSpace(name)
			}
		}
	}
	return ""
}

func newUnits(before, after units, apps []types.CrossPlatformApp, packageOf func(string) string) (map[string][]string, error) {
	grouped := map[string][]string{}
	for path := range after {
		if before[path] {
			continue
		}
		// An alias that a setup script made belongs to the package of its unit.
		path, err := filepath.EvalSymlinks(path)
		if err != nil {
			return nil, err
		}
		ok, err := enabledUnit(path)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		file := filepath.Base(path)
		owner := unitOwner(file, apps)
		if owner == "" {
			pkg := packageOf(path)
			owner = unitOwner(pkg, apps)
			if pkg == "" && len(apps) == 1 {
				owner = apps[0].Name
			}
		}
		if !slices.Contains(grouped[owner], file) {
			grouped[owner] = append(grouped[owner], file)
		}
	}
	return grouped, nil
}

func unitSummary(files []string) string {
	if len(files) == 0 {
		return ""
	}
	slices.Sort(files)
	names := strings.Join(files[:min(len(files), 3)], ", ")
	if len(files) > 3 {
		names += fmt.Sprintf(" and %d more", len(files)-3)
	}
	return serviceReason + " (" + names + ")"
}
