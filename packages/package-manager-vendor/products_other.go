//go:build !windows

package main

import "errors"

func systemDirectory() string { return `C:\Windows\System32` }

func installedProducts() ([]product, error) {
	return nil, errors.New("only Windows has this list")
}
