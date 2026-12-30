//go:build unix

package homeowner

import (
	"os"
	"syscall"
)

// openFlags refuse a symlink and never block on a FIFO swapped in for a file.
const openFlags = os.O_RDONLY | syscall.O_NONBLOCK | syscall.O_NOFOLLOW

func ownerAndLinks(info os.FileInfo) (uid int, links uint64) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, 0
	}
	return int(stat.Uid), uint64(stat.Nlink) //nolint:unconvert // Nlink is uint16 on darwin
}

// Owner returns the numeric owner and group when the filesystem supplies them.
func Owner(info os.FileInfo) (uid, gid int, ok bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, -1, false
	}
	return int(stat.Uid), int(stat.Gid), true
}
