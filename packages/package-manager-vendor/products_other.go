//go:build !windows

package main

import "errors"

func installedProducts() ([]product, error) {
	return nil, errors.New("only Windows has this list")
}
