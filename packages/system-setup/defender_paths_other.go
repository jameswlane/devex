//go:build !windows

package main

import "errors"

func finalFolder(string) (string, error) {
	return "", errors.New("only available on Windows")
}

func downloadsFolder() string { return "" }

func windowsAccounts() []windowsAccount { return nil }
