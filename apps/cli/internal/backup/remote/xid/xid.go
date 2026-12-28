// Package xid replaces github.com/rs/xid for apps/cli without init-time
// machine-ID probing. Upstream rs/xid runs ioreg on macOS during package
// initialization; minio-go/v7 only uses xid.New().String() for S3 replication
// rule IDs.
package xid

import (
	"crypto/rand"
	"encoding/hex"
)

// ID is a random identifier valid as an S3 replication rule ID.
type ID [12]byte

// New generates a random ID using crypto/rand without init-time work.
func New() ID {
	var id ID
	_, _ = rand.Read(id[:])
	return id
}

// String returns the lowercase hex representation of the ID.
func (id ID) String() string {
	return hex.EncodeToString(id[:])
}
