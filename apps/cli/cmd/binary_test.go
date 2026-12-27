package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sync"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
)

var cliBuildDir string

var buildCLI = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "devex-cli-build-*")
	if err != nil {
		return "", err
	}
	cliBuildDir = dir
	binary := testhelper.Executable(dir, "devex")
	// Inherit the suite profile. On Windows the Go telemetry uploader can
	// keep changing APPDATA after the build, even during a spec's snapshot.
	build := exec.CommandContext(context.Background(), "go", "build", "-o", binary, ".")
	if output, err := build.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build CLI: %w\n%s", err, output)
	}
	return binary, nil
})

// CLIBinary returns the read-only shared executable for this test process.
func CLIBinary() string {
	ginkgo.GinkgoHelper()
	binary, err := buildCLI()
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	return binary
}

var _ = ginkgo.AfterSuite(func() {
	// Windows may still have devex.exe open. Never fail a spec over cleanup.
	if cliBuildDir != "" {
		_ = os.RemoveAll(cliBuildDir)
	}
})
