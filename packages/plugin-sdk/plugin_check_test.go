package sdk

import (
	"context"
	"os"
	"runtime"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Checking a plugin that was just downloaded (#1570)", func() {
	var writer *os.File

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("runs a shell script")
		}
		var err error
		writer, err = os.CreateTemp(GinkgoT().TempDir(), "devex-plugin-example-")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = writer.Close() })
		_, err = writer.WriteString("#!/bin/sh\necho checked\n")
		Expect(err).NotTo(HaveOccurred())
		Expect(writer.Chmod(0o700)).To(Succeed())
	})

	// Another plugin's process can hold the file open for a moment.
	It("waits until nothing has the file open for writing", func() {
		time.AfterFunc(50*time.Millisecond, func() { _ = writer.Close() })
		output, err := downloadedPluginInfo(context.Background(), writer.Name())
		Expect(err).NotTo(HaveOccurred())
		Expect(string(output)).To(Equal("checked\n"))
	})

	It("stops waiting when it is cancelled", func() {
		if runtime.GOOS != "linux" {
			Skip("other systems may run a file that is open for writing")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		_, err := downloadedPluginInfo(ctx, writer.Name())
		Expect(err).To(MatchError(context.DeadlineExceeded))
	})
})
