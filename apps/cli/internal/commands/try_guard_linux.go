package commands

import (
	"os"
	"syscall"

	"github.com/jameswlane/devex/apps/cli/internal/trybox"
	"github.com/jameswlane/devex/apps/cli/internal/tryrun"
	"golang.org/x/sys/unix"
)

func tryContainer() bool {
	if os.Geteuid() == 0 || os.Getenv("HOME") != trybox.Home {
		return false
	}
	_, docker := os.Stat("/.dockerenv")
	_, podman := os.Stat("/run/.containerenv")
	if docker != nil && podman != nil {
		return false
	}
	for _, path := range []string{trybox.Dir, tryrun.Input} {
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || unix.Access(path, unix.W_OK) == nil {
			return false
		}
		owner, ok := info.Sys().(*syscall.Stat_t)
		if !ok || owner.Uid != 0 {
			return false
		}
		if path == tryrun.Input && !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}
