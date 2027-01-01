//go:build !windows

package main

// lockPSModuleState does nothing: module management is refused before it.
func lockPSModuleState() (func(), error) { return func() {}, nil }
