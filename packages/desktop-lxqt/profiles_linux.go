package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// PCManFM-Qt forwards requests to the first instance, even if --profile
// names a different one. Refuse an ambiguous session before changing it.
// Only inspect arguments for this user's PCManFM-Qt processes.
func desktopRunning() (bool, error) {
	return scanProfiles("/proc")
}

func scanProfiles(proc string) (bool, error) {
	running := false
	entries, err := os.ReadDir(proc)
	if err != nil {
		return false, fmt.Errorf("cannot check running PCManFM-Qt profiles: %w", err)
	}
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		dir := filepath.Join(proc, entry.Name())
		if !desktopProcess(dir) {
			continue
		}
		args, err := readText(filepath.Join(dir, "cmdline"))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			continue
		}
		if err != nil {
			return false, err
		}
		if args == "" {
			continue
		}
		running = true
		if !usesLXQt(strings.Split(args, "\x00")) {
			return false, errors.New("pcmanfm-qt is running with another profile. Close it before changing LXQt desktop settings")
		}
	}
	return running, nil
}

// An upgrade may have replaced the running executable, and the session
// can start a different installation from the one on the plugin's PATH.
func desktopProcess(dir string) bool {
	exe, err := os.Readlink(filepath.Join(dir, "exe"))
	if err != nil {
		return false
	}
	name := strings.TrimSuffix(filepath.Base(exe), " (deleted)")
	if name != "pcmanfm-qt" && name != ".pcmanfm-qt-wrapped" {
		return false
	}
	var stat syscall.Stat_t
	return syscall.Stat(dir, &stat) == nil && int(stat.Uid) == os.Geteuid()
}

func usesLXQt(args []string) bool {
	for i, arg := range args {
		if name, ok := strings.CutPrefix(arg, "--profile="); ok {
			return name == "lxqt"
		}
		if arg == "--profile" || arg == "-p" {
			return i+1 < len(args) && args[i+1] == "lxqt"
		}
	}
	return false
}
