//go:build unix

package sdk

import (
	"fmt"
	"os"
)

func chownTransportFiles(privilege *OperationPrivilege, paths ...string) error {
	if os.Geteuid() != 0 || privilege == nil || privilege.Scope != ScopeUser {
		return nil
	}
	resolver := NewPrivilegeResolver()
	if !resolver.Elevated {
		return nil
	}
	identity, err := resolver.ResolveUser(privilege.User)
	if err != nil {
		return err
	}
	if identity.UID == "0" {
		return nil
	}
	uid, gid, err := installOwnerIDs(identity)
	if err != nil {
		return err
	}
	for _, p := range paths {
		if err := os.Chown(p, uid, gid); err != nil {
			return fmt.Errorf("set transport owner for %s: %w", p, err)
		}
	}
	return nil
}
