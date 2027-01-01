//go:build !windows

package main

import "io"

func lockScriptFile(string) (io.Closer, error) { return nil, nil }
