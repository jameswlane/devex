//go:build !unix && !windows

package utils

import "os"

type fileOwnership struct{}

type fileIdentity struct{}

func ownershipOf(os.FileInfo) fileOwnership { return fileOwnership{} }

func identityOf(string, os.FileInfo) fileIdentity { return fileIdentity{} }

func introducedHardLink(string, os.FileInfo, fileIdentity) bool { return false }

func restoreOwnership(string, fileOwnership, bool) error { return nil }
