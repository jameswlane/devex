package main_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	main "github.com/jameswlane/devex/packages/package-manager-deb"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("DEB packages with a checksum file (#852)", func() {
	const url = "https://vendor.test/client/latest/tool.deb"
	const body = "package"
	var (
		recorder *sdktest.Recorder
		files    map[string]string
	)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "dpkg", "dpkg-deb", "dpkg-query", "apt-get")
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		DeferCleanup(sdk.SetArtifactDirsForTesting(GinkgoT().TempDir(), GinkgoT().TempDir()))
		files = map[string]string{url: body}
		previous := http.DefaultTransport
		DeferCleanup(func() { http.DefaultTransport = previous })
		http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			content, ok := files[r.URL.String()]
			response := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/octet-stream"}}, Body: io.NopCloser(strings.NewReader(content)), Request: r}
			if !ok {
				response.StatusCode = http.StatusNotFound
			}
			return response, nil
		})
	})

	request := func(verification sdk.ArtifactVerification) *sdktest.RequestBuilder {
		return sdktest.NewRequest(sdk.CommandInstall).Item(main.DebItem{
			DownloadItemBase: sdk.DownloadItemBase{ID: "tool", Packages: []string{"tool"}}, URL: url, Verification: verification,
		})
	}

	DescribeTable("installs the package when it matches", func(name, content string) {
		files["https://vendor.test/"+name] = content
		_, err := sdktest.RunProvider(context.Background(), main.NewDebPlugin(), request(sdk.ArtifactVerification{Policy: "required", ChecksumURL: "https://vendor.test/" + name}).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("dpkg")).To(HaveLen(1))
	},
		Entry("sidecar", "client/latest/tool.deb.sha256", digest+"  tool.deb\n"),
		Entry("list", "SHA256SUMS", strings.Repeat("0", 64)+"  other.deb\n"+digest+"  tool.deb\n"),
	)

	It("installs a cached deb listed in the current checksum file", func() {
		const sums = "https://vendor.test/SHA256SUMS"
		files[sums] = digest
		for range 2 {
			_, err := sdktest.RunProvider(context.Background(), main.NewDebPlugin(), request(sdk.ArtifactVerification{ChecksumURL: sums}).Build())
			Expect(err).NotTo(HaveOccurred())
			delete(files, url)
		}
		Expect(recorder.Calls("dpkg")).To(HaveLen(2))
	})

	DescribeTable("runs no package command when the check fails", func(content, message string) {
		files["https://vendor.test/SHA256SUMS"] = content
		_, err := sdktest.RunProvider(context.Background(), main.NewDebPlugin(), request(sdk.ArtifactVerification{ChecksumURL: "https://vendor.test/SHA256SUMS"}).Build())
		Expect(err).To(MatchError(ContainSubstring(message)))
		for _, command := range []string{"dpkg", "dpkg-deb", "apt-get"} {
			Expect(recorder.Calls(command)).To(BeEmpty(), command)
		}
	},
		Entry("missing entry", digest+"  other.deb\n", "has no entry"),
		Entry("mismatch", strings.Repeat("0", 64)+"  tool.deb\n", "checksum mismatch"),
	)

	It("names the checksum file in the plan and marks it as a source for organization policy", func() {
		const sums = "https://vendor.test/SHA256SUMS"
		plan, err := sdktest.DescribeProvider(context.Background(), main.NewDebPlugin(), request(sdk.ArtifactVerification{ChecksumURL: sums}).DryRun(true).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Downloads[0].Verification.ChecksumURL).To(Equal(sums))

		schema, err := json.Marshal(main.NewDebPlugin().Schema())
		Expect(err).NotTo(HaveOccurred())
		Expect(string(schema)).To(MatchRegexp(`"checksum_url":\{[^}]*"x-devex-source":"url"`))
	})
})
