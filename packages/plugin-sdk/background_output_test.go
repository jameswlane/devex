package sdk_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Plugins that leave a background process running (#770)", func() {
	run := func(script string) (string, error) {
		if runtime.GOOS == "windows" {
			Skip("POSIX executable fixtures")
		}
		plugin := filepath.Join(GinkgoT().TempDir(), "plugin")
		Expect(os.WriteFile(plugin, []byte("#!/bin/sh\n"+script+"\n"), 0o700)).To(Succeed())
		var stdout, stderr bytes.Buffer
		_, err := sdk.RunBinary(context.Background(), plugin, sdk.NewRequest(sdk.CommandEnsureInstalled), nil, sdk.PluginRunOptions{IO: sdk.OperationIO{Stdout: &stdout, Stderr: &stderr}})
		return stdout.String(), err
	}

	It("succeeds when the plugin does, although the process still holds its output", func() {
		stdout, err := run("sleep 5 & echo installed")
		Expect(err).NotTo(HaveOccurred())
		Expect(stdout).To(Equal("installed\n"))
	})

	It("still reports the plugin's own failure", func() {
		_, err := run("sleep 5 & exit 3")
		Expect(err).To(HaveOccurred())
		Expect(sdk.ExitStatus(err)).To(Equal(3))
	})
})
