package main_test

import (
	"fmt"
	"os"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "--request" {
		fmt.Fprintln(os.Stderr, "unexpected re-execution of test binary with --request")
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func TestToolGit(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "ToolGit Suite")
}
