package sdk

import (
	"os"
	"path/filepath"
	"strings"
)

// artifactOwner returns the account behind sudo when this process runs as
// root on a user's behalf. ok is false otherwise. Tests replace it.
var artifactOwner = func() (identity UserIdentity, ok bool) {
	if os.Geteuid() != 0 {
		return UserIdentity{}, false
	}
	resolved, err := NewPrivilegeResolver().ResolveUser(nil)
	if err != nil || resolved == nil || resolved.UID == "0" {
		return UserIdentity{}, false
	}
	return *resolved, true
}

// artifactChown changes ownership without following a link. Tests replace it.
var artifactChown = os.Lchown

// giveArtifactPathToInvokingUser hands a pin record or cached artifact, and
// the directories above it inside the user's home, back to the invoking user
// when an elevated command wrote them. Without that a later unelevated
// command (status, upgrade, a user-scope install) cannot read the pin or
// reuse the cache. A failure only costs that reuse, so it is not reported.
func giveArtifactPathToInvokingUser(path string) {
	identity, ok := artifactOwner()
	if !ok {
		return
	}
	uid, gid, err := installOwnerIDs(&identity)
	if err != nil {
		return
	}
	_ = artifactChown(path, uid, gid)
	home := filepath.Clean(identity.HomeDir)
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if home == "" || dir == home || !strings.HasPrefix(dir, home+string(filepath.Separator)) {
			return
		}
		_ = artifactChown(dir, uid, gid)
	}
}
