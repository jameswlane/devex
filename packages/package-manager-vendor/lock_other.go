//go:build !windows

package main

import "io"

func lockFile(string) (io.Closer, error) { return io.NopCloser(nil), nil }
