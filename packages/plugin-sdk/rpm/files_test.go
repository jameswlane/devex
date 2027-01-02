package rpm_test

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/rpm"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type rpmResponse struct{ *http.Response }

func (r rpmResponse) RoundTrip(*http.Request) (*http.Response, error) { return r.Response, nil }

var _ = Describe("RPM file checks", func() {
	const source = "https://vendor.test/self.rpm"
	const body = "\xed\xab\xee\xdbfixture"
	var recorder *sdktest.Recorder
	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "rpmkeys")
		sdktest.Artifacts{source: body}.Serve(GinkgoT())
	})
	prepare := func() error {
		GinkgoHelper()
		files := rpm.Files{}
		defer files.Close()
		Expect(files.Add([]string{source}, sdk.ArtifactVerification{}, nil)).To(Succeed())
		return files.Prepare(context.Background(), sdk.ArtifactFetchOptions{})
	}
	// Diagnostic lines from rpmkeys -Kv on the same noarch fixture. The
	// payload was changed by one byte without touching the signed header.
	const legacy = "    Header V4 RSA/SHA256 Signature, key ID e6420c42: "
	const modern = "    Header OpenPGP V4 RSA/SHA256 signature, key fingerprint: 74b1751d7b2382d117da01d62fe7d0e4e6420c42: OK"
	const missing = "    Header OpenPGP V4 RSA/SHA256 signature, key ID 2fe7d0e4e6420c42: NOKEY"
	const absent = "    Header OpenPGP RSA signature: NOTFOUND"
	const badPayload = "    Payload SHA256 digest: BAD (Expected e5d406db1f5b9d0452dbbaaf830791f81e2ea22f94c6b52ceb0456a378158390 != 70040798b226cba1fccb1a709b2a48c30f835eb0cab8d18b9cbb24ca60142acc)"
	for _, fixture := range []struct {
		version, signed, unknown, key, digests, changed string
		unsignedExit                                    int
	}{
		{"centos7", legacy + "OK", legacy + "NOKEY", "e6420c42", "    Header SHA1 digest: OK (2af33f8afee517c11e89519370c709f6aae70bd2)\n    MD5 digest: OK (b29c16492e4afeb72cb088f6ddcd1141)", "    MD5 digest: BAD Expected(b29c16492e4afeb72cb088f6ddcd1141) != (23b67d08b1c47dc30a7e8b8c7ea69e32)", 0},
		{"centos-stream-9", legacy + "OK", legacy + "NOKEY", "e6420c42", "    Header SHA256 digest: OK\n    Header SHA1 digest: OK\n    Payload SHA256 digest: OK\n    MD5 digest: OK", badPayload, 0},
		{"fedora-44", modern, missing, "2fe7d0e4e6420c42", "    Header SHA256 digest: OK\n    Payload SHA256 digest: OK", badPayload, 0},
		{"fedora-45", modern, absent + "\n" + missing, "2fe7d0e4e6420c42", "    Header OpenPGP DSA signature: NOTFOUND\n    Header OpenPGP RSA signature: NOTFOUND\n    Header OpenPGP signature: NOTFOUND\n    Header SHA256 digest: OK\n    Payload SHA256 digest: OK\n    Legacy OpenPGP DSA signature: NOTFOUND\n    Legacy OpenPGP RSA signature: NOTFOUND", badPayload, 1},
	} {
		Context(fixture.version, func() {
			It("accepts a trusted signer", func() {
				recorder.Fallback("rpmkeys", sdktest.Response{Stdout: fixture.signed + "\n"})
				Expect(prepare()).To(Succeed())
			})
			It("names the missing key and how to establish trust", func() {
				recorder.Fallback("rpmkeys", sdktest.Response{ExitCode: 1, Stdout: fixture.unknown})
				Expect(prepare()).To(MatchError(And(ContainSubstring(fixture.key), ContainSubstring("fingerprint"), ContainSubstring("sudo rpmkeys --import <file>"))))
			})
			It("explains that unsigned files cannot be installed", func() {
				recorder.Fallback("rpmkeys", sdktest.Response{ExitCode: fixture.unsignedExit, Stdout: fixture.digests})
				Expect(prepare()).To(MatchError(ContainSubstring("unsigned RPM")))
			})
			It("rejects a changed payload despite a signed header", func() {
				recorder.Fallback("rpmkeys", sdktest.Response{ExitCode: 1, Stdout: fixture.signed + "\n" + fixture.changed})
				Expect(prepare()).To(MatchError(ContainSubstring("do not install")))
			})
		})
	}
	DescribeTable("never accepts a partial success", func(line string, exit int) {
		recorder.Fallback("rpmkeys", sdktest.Response{ExitCode: exit, Stdout: modern + "\n" + line})
		Expect(prepare()).To(MatchError(ContainSubstring("do not install")))
	}, Entry("nonzero exit", "", 1), Entry("missing signature record", absent, 0), Entry("bad signature", legacy+"BAD", 0), Entry("untrusted key", legacy+"NOTTRUSTED", 0))
	It("isolates system trust and passes an absolute file name", func() {
		GinkgoT().Chdir(GinkgoT().TempDir())
		Expect(os.Mkdir("-temp", 0o700)).To(Succeed())
		GinkgoT().Setenv("TMPDIR", "-temp")
		GinkgoT().Setenv("RPM_CONFIGDIR", "custom-config")
		original := sdk.NewCommandContext
		var cmd *exec.Cmd
		sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			cmd = original(ctx, name, args...)
			return cmd
		}
		DeferCleanup(func() { sdk.NewCommandContext = original })
		recorder.Fallback("rpmkeys", sdktest.Response{Stdout: modern})
		err := prepare()
		Expect(cmd.Env).NotTo(ContainElement("HOME=" + os.Getenv("HOME")))
		Expect(cmd.Env).NotTo(ContainElement("RPM_CONFIGDIR=custom-config"))
		Expect(cmd.Env).NotTo(ContainElement("XDG_CONFIG_HOME=" + os.Getenv("XDG_CONFIG_HOME")))
		Expect(cmd.Args).To(ContainElement("-v"))
		Expect(filepath.IsAbs(cmd.Args[len(cmd.Args)-1])).To(BeTrue())
		Expect(err).NotTo(HaveOccurred())
	})
	It("does not expose an invalid redirect address", func() {
		http.DefaultTransport = rpmResponse{&http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://vendor.test/%zz?token=private"}}, Body: http.NoBody}}
		Expect(prepare()).To(MatchError(And(ContainSubstring("invalid redirect"), Not(ContainSubstring("private")))))
	})
	It("refuses downloads above 4 GiB before reading them", func() {
		http.DefaultTransport = rpmResponse{&http.Response{StatusCode: 200, ContentLength: 4<<30 + 1, Body: io.NopCloser(strings.NewReader(body))}}
		Expect(prepare()).To(MatchError(ContainSubstring("4 GiB")))
		Expect(recorder.Calls("rpmkeys")).To(BeEmpty())
	})
})
