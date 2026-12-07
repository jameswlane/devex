//go:build !unix

package main

import "os"

// APT only runs on Unix hosts; elsewhere the plugin never manages sources, so
// the ownership lock is a no-op that keeps the package compiling.
func lockFileExclusive(*os.File) error { return nil }

func unlockFile(*os.File) {}
