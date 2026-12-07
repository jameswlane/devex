//go:build !unix

package main

import "os"

// Homebrew only runs on Unix hosts; elsewhere the ownership lock is a no-op
// that keeps cross-OS compilation and vetting clean.
func lockFileExclusive(*os.File) error { return nil }

func unlockFile(*os.File) {}
