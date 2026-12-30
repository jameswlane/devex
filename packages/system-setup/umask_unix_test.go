//go:build unix

package main

import "syscall"

func setProcessUmask(mask int) func() {
	old := syscall.Umask(mask)
	return func() {
		syscall.Umask(old)
	}
}
