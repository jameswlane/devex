//go:build !windows

package main

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// writable reports whether this account can change a folder. access alone is
// not enough: once App Management denied a terminal, macOS answers no for an
// application that the account owns and can still rename and remove.
func writable(path string) bool {
	if unix.Access(path, unix.W_OK) == nil {
		return true
	}
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(owner.Uid) == os.Geteuid() && info.Mode().Perm()&0o200 != 0
}
