package sdk_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// testOutputRedactor is a simple streaming redactor for SDK transport specs
// (packages/plugin-sdk cannot import apps/cli/internal/redact).
type testOutputRedactor struct {
	secret string
}

func (r *testOutputRedactor) Redact(text string) string {
	return strings.ReplaceAll(text, r.secret, "[REDACTED]")
}

func (r *testOutputRedactor) Writer(w io.Writer) io.WriteCloser {
	return &testRedactingWriter{secret: r.secret, dst: w}
}

type testRedactingWriter struct {
	mu     sync.Mutex
	secret string
	dst    io.Writer
	buf    []byte
	closed bool
}

func (w *testRedactingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	hold := len(w.secret) - 1
	if hold < 0 {
		hold = 0
	}
	for {
		idx := bytes.Index(w.buf, []byte(w.secret))
		if idx < 0 {
			break
		}
		if idx > 0 {
			if _, err := w.dst.Write(w.buf[:idx]); err != nil {
				return 0, err
			}
		}
		if _, err := w.dst.Write([]byte("[REDACTED]")); err != nil {
			return 0, err
		}
		w.buf = w.buf[idx+len(w.secret):]
	}
	if len(w.buf) > hold {
		flush := len(w.buf) - hold
		if _, err := w.dst.Write(w.buf[:flush]); err != nil {
			return 0, err
		}
		w.buf = append(w.buf[:0], w.buf[flush:]...)
	}
	return len(p), nil
}

func (w *testRedactingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if len(w.buf) > 0 {
		out := strings.ReplaceAll(string(w.buf), w.secret, "[REDACTED]")
		_, err := w.dst.Write([]byte(out))
		w.buf = nil
		return err
	}
	return nil
}

const transportFixtureSource = `package main

import (
	"fmt"
	"os"
	"strings"
	"time"
)

func responsePath() string {
	for i := 1; i+1 < len(os.Args); i++ {
		if os.Args[i] == "--response" {
			return os.Args[i+1]
		}
	}
	return ""
}

func writeResponse(lines string) {
	if err := os.WriteFile(responsePath(), []byte(lines), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func main() {
	mode := os.Getenv("FIXTURE_MODE")
	secret := os.Getenv("FIXTURE_SECRET")
	switch mode {
	case "split-streams":
		half := len(secret) / 2
		fmt.Fprint(os.Stdout, "out:"+secret[:half])
		time.Sleep(15 * time.Millisecond)
		fmt.Fprint(os.Stdout, secret[half:]+"-tail")
		fmt.Fprint(os.Stderr, "err:"+secret[:half])
		time.Sleep(15 * time.Millisecond)
		fmt.Fprint(os.Stderr, secret[half:]+"-tail")
		writeResponse("{\"type\":\"result\",\"item\":\"ok\",\"status\":\"installed\"}\n")
	case "tail-overflow":
		// Write >64KiB with the secret placed right across the 64KiB tail boundary
		// and also at the very end without a trailing newline.
		fmt.Fprint(os.Stderr, strings.Repeat("A", 4096))
		half := len(secret) / 2
		fmt.Fprint(os.Stderr, secret[:half])
		time.Sleep(10 * time.Millisecond)
		fmt.Fprint(os.Stderr, secret[half:])
		fmt.Fprint(os.Stderr, strings.Repeat("B", 64*1024-len(secret)-len(secret)/2))
		fmt.Fprint(os.Stderr, secret[:half])
		time.Sleep(10 * time.Millisecond)
		fmt.Fprint(os.Stderr, secret[half:])
		os.Exit(7)
	case "unsupported-preview":
 writeResponse("{\"type\":\"progress\",\"message\":\"checked\"}\n")
 os.Exit(3)
 case "refused-preview":
 writeResponse("{\"type\":\"progress\",\"message\":\"checked\"}\n{\"type\":\"result\",\"item\":\"tool\",\"status\":\"failed\",\"error\":\"refused by plugin\"}\n")
 os.Exit(1)
 case "events-and-data":
		writeResponse(fmt.Sprintf(
			"{\"type\":\"progress\",\"item\":\"item-%s\",\"message\":\"progress %s\",\"percent\":50}\n"+
				"{\"type\":\"result\",\"item\":\"item-%s\",\"status\":\"failed\",\"version\":\"1.0-%s\",\"changes\":[{\"kind\":\"file\",\"action\":\"write\",\"name\":\"cfg\",\"detail\":{\"val\":%q}}],\"data\":{\"keep\":%q},\"error\":\"failed with %s\"}\n",
			secret, secret, secret, secret, secret, secret, secret,
		))
	case "auth-error":
		fmt.Fprintf(os.Stderr, "DEVEX_AUTHORIZATION_ERROR={\"kind\":\"authorization-denied\",\"reason\":\"denied for %s\",\"native_exit_code\":23}\n", secret)
		os.Exit(23)
	case "manual-removal":
		fmt.Fprintf(os.Stderr, "DEVEX_MANUAL_REMOVAL_REQUIRED={\"applications\":[\"app-%s\"]}\n", secret)
		os.Exit(1)
	case "stdout-kind":
		info, err := os.Stdout.Stat()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		kind := "pipe"
		if info.Mode().IsRegular() {
			kind = "regular"
		}
		fmt.Fprintf(os.Stdout, "%s:%s\n", kind, secret)
		writeResponse("{\"type\":\"result\",\"item\":\"ok\",\"status\":\"installed\"}\n")
	default:
		fmt.Fprintf(os.Stderr, "unknown mode %q\n", mode)
		os.Exit(2)
	}
}
`

var (
	transportFixtureOnce sync.Once
	transportFixtureBin  string
	errTransportFixture  error
)

func buildTransportFixture() (string, error) {
	transportFixtureOnce.Do(func() {
		dir, err := os.MkdirTemp("", "devex-sdk-transport-fixture-*")
		if err != nil {
			errTransportFixture = err
			return
		}
		src := filepath.Join(dir, "main.go")
		if err := os.WriteFile(src, []byte(transportFixtureSource), 0o600); err != nil {
			errTransportFixture = err
			return
		}
		bin := filepath.Join(dir, "fixture")
		if runtime.GOOS == "windows" {
			bin += ".exe"
		}
		cmd := exec.Command("go", "build", "-o", bin, src)
		if out, err := cmd.CombinedOutput(); err != nil {
			errTransportFixture = fmt.Errorf("build transport fixture: %w: %s", err, strings.TrimSpace(string(out)))
			return
		}
		transportFixtureBin = bin
	})
	return transportFixtureBin, errTransportFixture
}

// Expire the test deadline while decoding an already exited process.
type decodingDeadline struct{ context.Context }

func (d decodingDeadline) Err() error {
	if d.Context.Err() != nil {
		return context.DeadlineExceeded
	}
	return nil
}

var _ = Describe("RunBinary output redaction boundary", func() {
	const secret = "S3cr3tToken987654"
	var bin string

	BeforeEach(func() {
		var err error
		bin, err = buildTransportFixture()
		Expect(err).NotTo(HaveOccurred())
	})

	DescribeTable("distinguishes cancellation from a deadline after describe exits (#1791)", func(mode string, deadline bool, code int) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if deadline {
			ctx = decodingDeadline{ctx}
		}
		_, err := sdk.RunBinary(ctx, bin, sdk.NewRequest(sdk.CommandDescribe), nil, sdk.PluginRunOptions{
			Env:        []string{"FIXTURE_MODE=" + mode},
			OnProgress: func(sdk.ProgressEvent) { cancel() },
		})
		Expect(ctx.Err()).To(HaveOccurred())
		if !deadline {
			Expect(err).To(MatchError(context.Canceled))
			return
		}
		var exit *exec.ExitError
		Expect(errors.As(err, &exit)).To(BeTrue())
		Expect(exit.ExitCode()).To(Equal(code))
		if code == 1 {
			Expect(err).To(MatchError(ContainSubstring("refused by plugin")))
		}
	}, Entry("cancelled", "refused-preview", false, 0), Entry("refused", "refused-preview", true, 1), Entry("unsupported", "unsupported-preview", true, 3))

	It("redacts split writes on stdout and stderr and flushes held tails on close", func() {
		var stdout, stderr bytes.Buffer
		ctx := sdk.WithOutputRedactor(context.Background(), &testOutputRedactor{secret: secret})
		_, err := sdk.RunBinary(ctx, bin, sdk.NewRequest(sdk.CommandInstall), nil, sdk.PluginRunOptions{
			IO:  sdk.OperationIO{Stdout: &stdout, Stderr: &stderr},
			Env: []string{"FIXTURE_MODE=split-streams", "FIXTURE_SECRET=" + secret},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(stdout.String()).To(Equal("out:[REDACTED]-tail"))
		Expect(stderr.String()).To(Equal("err:[REDACTED]-tail"))
	})

	It("places the diagnostic tail behind the redacting writer and preserves ErrNoPluginResults and ExitStatus", func() {
		var stderr bytes.Buffer
		ctx := sdk.WithOutputRedactor(context.Background(), &testOutputRedactor{secret: secret})
		resp, err := sdk.RunBinary(ctx, bin, sdk.NewRequest(sdk.CommandInstall), nil, sdk.PluginRunOptions{
			IO:  sdk.OperationIO{Stderr: &stderr},
			Env: []string{"FIXTURE_MODE=tail-overflow", "FIXTURE_SECRET=" + secret},
		})
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, sdk.ErrNoPluginResults)).To(BeTrue())
		Expect(sdk.ExitStatus(err)).To(Equal(7))
		var exitErr *exec.ExitError
		Expect(errors.As(err, &exitErr)).To(BeTrue())
		Expect(err.Error()).NotTo(ContainSubstring(secret))
		Expect(err.Error()).NotTo(ContainSubstring(secret[:len(secret)/2]))
		Expect(err.Error()).NotTo(ContainSubstring(secret[len(secret)/2:]))
		Expect(err.Error()).To(ContainSubstring("[REDACTED]"))
		Expect(stderr.String()).NotTo(ContainSubstring(secret))
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Error).NotTo(ContainSubstring(secret))
	})

	It("redacts progress and result messages/errors while leaving Item, Status, Version, Changes, and Data untouched", func() {
		var seenProgress []sdk.ProgressEvent
		ctx := sdk.WithOutputRedactor(context.Background(), &testOutputRedactor{secret: secret})
		resp, err := sdk.RunBinary(ctx, bin, sdk.NewRequest(sdk.CommandInstall), nil, sdk.PluginRunOptions{
			Env: []string{"FIXTURE_MODE=events-and-data", "FIXTURE_SECRET=" + secret},
			OnProgress: func(ev sdk.ProgressEvent) {
				seenProgress = append(seenProgress, ev)
			},
		})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring(secret))
		Expect(err.Error()).To(ContainSubstring("[REDACTED]"))

		Expect(seenProgress).To(HaveLen(1))
		Expect(seenProgress[0].Message).To(Equal("progress [REDACTED]"))
		Expect(seenProgress[0].Item).To(Equal("item-" + secret))

		Expect(resp.Progress).To(HaveLen(1))
		Expect(resp.Progress[0].Message).To(Equal("progress [REDACTED]"))

		Expect(resp.Events).To(HaveLen(2))
		Expect(resp.Events[0].Message).To(Equal("progress [REDACTED]"))
		Expect(resp.Events[1].Error).To(Equal("failed with [REDACTED]"))

		Expect(resp.Results).To(HaveLen(1))
		res := resp.Results[0]
		Expect(res.Error).To(Equal("failed with [REDACTED]"))
		Expect(res.Item).To(Equal("item-" + secret))
		Expect(res.Status).To(Equal(sdk.StatusFailed))
		Expect(res.Version).To(Equal("1.0-" + secret))
		Expect(res.Changes).To(HaveLen(1))
		Expect(res.Changes[0].Detail["val"]).To(Equal(secret))
		var data map[string]string
		Expect(json.Unmarshal(res.Data, &data)).To(Succeed())
		Expect(data["keep"]).To(Equal(secret))
	})

	It("redacts AuthorizationError text while keeping errors.As and ExitStatus working", func() {
		ctx := sdk.WithOutputRedactor(context.Background(), &testOutputRedactor{secret: secret})
		_, err := sdk.RunBinary(ctx, bin, sdk.NewRequest(sdk.CommandInstall), nil, sdk.PluginRunOptions{
			Env: []string{"FIXTURE_MODE=auth-error", "FIXTURE_SECRET=" + secret},
		})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring(secret))
		Expect(err.Error()).To(ContainSubstring("[REDACTED]"))
		var authErr *sdk.AuthorizationError
		Expect(errors.As(err, &authErr)).To(BeTrue())
		Expect(authErr.Reason).To(Equal("denied for [REDACTED]"))
		Expect(sdk.ExitStatus(err)).To(Equal(23))
	})

	It("redacts ManualRemovalRequiredError text while keeping errors.As working", func() {
		ctx := sdk.WithOutputRedactor(context.Background(), &testOutputRedactor{secret: secret})
		_, err := sdk.RunBinary(ctx, bin, sdk.NewRequest(sdk.CommandUninstall), nil, sdk.PluginRunOptions{
			Env: []string{"FIXTURE_MODE=manual-removal", "FIXTURE_SECRET=" + secret},
		})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring(secret))
		Expect(err.Error()).To(ContainSubstring("[REDACTED]"))
		var manualErr *sdk.ManualRemovalRequiredError
		Expect(errors.As(err, &manualErr)).To(BeTrue())
		Expect(manualErr.Applications).To(Equal([]string{"app-[REDACTED]"}))
	})

	It("leaves Stdout as the caller's *os.File and changes nothing without a redactor", func() {
		outFile, err := os.CreateTemp(GinkgoT().TempDir(), "stdout-*")
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = outFile.Close() }()

		_, err = sdk.RunBinary(context.Background(), bin, sdk.NewRequest(sdk.CommandInstall), nil, sdk.PluginRunOptions{
			IO:  sdk.OperationIO{Stdout: outFile},
			Env: []string{"FIXTURE_MODE=stdout-kind", "FIXTURE_SECRET=" + secret},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(outFile.Close()).To(Succeed())

		raw, err := os.ReadFile(outFile.Name())
		Expect(err).NotTo(HaveOccurred())
		Expect(string(raw)).To(Equal("regular:" + secret + "\n"))
	})
})
