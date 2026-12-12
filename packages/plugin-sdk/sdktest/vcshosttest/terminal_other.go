//go:build !linux

package vcshosttest

import "github.com/onsi/ginkgo/v2"

func terminal() { ginkgo.Skip("Linux pseudo-terminal fixture") }
