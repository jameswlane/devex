//go:build !unix

package homeowner

import "os"

const openFlags = os.O_RDONLY

// Ownership transfer is a Unix sudo concern; invokingHome is nil here.
func ownerAndLinks(os.FileInfo) (uid int, links uint64) { return -1, 0 }

// Owner reports that numeric Unix ownership is unavailable.
func Owner(os.FileInfo) (uid, gid int, ok bool) { return -1, -1, false }
