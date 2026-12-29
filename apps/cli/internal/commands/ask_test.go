package commands

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Reading answers", func() {
	It("leaves the rest of the input for the next question", func() {
		in := strings.NewReader("first\r\nsecond\nlast")
		for _, want := range []string{"first", "second", "last"} {
			Expect(readLine(context.Background(), in)).To(Equal(want))
		}
		_, err := readLine(context.Background(), in)
		Expect(err).To(MatchError(io.EOF))
	})

	It("stops waiting when the command is cancelled", func() {
		in, open := io.Pipe()
		DeferCleanup(open.Close)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			_, err := readLine(ctx, in)
			done <- err
		}()
		Consistently(done, 50*time.Millisecond).ShouldNot(Receive())
		cancel()
		Eventually(done).Should(Receive(MatchError(context.Canceled)))
	})

	// fmt.Scan* waits for stdin in every mode and ignores cancellation (#1404).
	It("goes through askToConfirm or readLine in every command", func() {
		files, err := filepath.Glob("*.go")
		Expect(err).NotTo(HaveOccurred())
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			source, err := os.ReadFile(file)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(source)).NotTo(ContainSubstring("fmt.Scan"), file)
		}
	})
})
