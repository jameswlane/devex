package gitsettings_test

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestGitSettings(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "GitSettings Suite")
}
