//go:build windows

package utils

import (
	"os"
	"syscall"
)

// Windows has no POSIX owner to restore; ACLs are left as they are.
type fileOwnership struct{}

type fileIdentity struct {
	volume, index uint64
	known         bool
}

func ownershipOf(os.FileInfo) fileOwnership { return fileOwnership{} }

func identityOf(path string, _ os.FileInfo) fileIdentity {
	info, err := fileInformation(path)
	if err != nil {
		return fileIdentity{}
	}
	return identityFrom(info)
}

func identityFrom(info *syscall.ByHandleFileInformation) fileIdentity {
	return fileIdentity{
		volume: uint64(info.VolumeSerialNumber),
		index:  uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow),
		known:  true,
	}
}

// introducedHardLink reports a different file that has other names too. When
// the file's identity was known before but cannot be read now, it fails closed.
func introducedHardLink(path string, _ os.FileInfo, before fileIdentity) bool {
	if !before.known {
		return false
	}
	info, err := fileInformation(path)
	if err != nil {
		return true
	}
	return identityFrom(info) != before && info.NumberOfLinks > 1
}

// fileInformation reads the volume, file index and link count of the file at
// path, following a symlink like os.Stat.
func fileInformation(path string) (*syscall.ByHandleFileInformation, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := syscall.CreateFile(name, 0,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return nil, err
	}
	defer syscall.CloseHandle(handle) //nolint:errcheck // read-only handle
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(handle, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

func restoreOwnership(string, fileOwnership, bool) error { return nil }
