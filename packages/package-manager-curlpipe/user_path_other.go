//go:build !windows

package main

func savedUserPath() (string, error) { return "", nil }
