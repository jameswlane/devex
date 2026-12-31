//go:build !linux

package main

func desktopRunning() (bool, error) { return false, nil }
