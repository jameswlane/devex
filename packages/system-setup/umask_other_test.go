//go:build !unix

package main

func setProcessUmask(int) func() {
	return func() {}
}
