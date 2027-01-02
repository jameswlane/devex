package sdk

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type checksumTransport func(*http.Request) (*http.Response, error)

func (f checksumTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

var _ = Describe("Checksum files", func() {
	const (
		source = "https://vendor.test/latest/tool.deb"
		sums   = "https://vendor.test/latest/SHA256SUMS"
	)
	var (
		payload     = []byte("artifact bytes")
		digest      = fmt.Sprintf("%x", sha256.Sum256(payload))
		other       = fmt.Sprintf("%x", sha256.Sum256([]byte("other")))
		sum512      = sha512.Sum512(payload)
		encoded     = base64.StdEncoding.EncodeToString(sum512[:])
		files       map[string]string
		redirects   map[string]string
		requests    []string
		destination string
		downloads   int
	)

	download := func(_ context.Context, _, dest string) error {
		downloads++
		return os.WriteFile(dest, payload, 0o600)
	}
	fetchFrom := func(source string, metadata ArtifactVerification) (VerificationResult, error) {
		return FetchArtifact(context.Background(), source, destination, metadata, ArtifactFetchOptions{}, download)
	}
	fetch := func(metadata ArtifactVerification) (VerificationResult, error) { return fetchFrom(source, metadata) }

	BeforeEach(func() {
		DeferCleanup(SetArtifactDirsForTesting(GinkgoT().TempDir(), GinkgoT().TempDir()))
		destination = filepath.Join(GinkgoT().TempDir(), "devex-123.deb")
		Expect(os.WriteFile(destination, nil, 0o600)).To(Succeed())
		files, redirects, requests, downloads = map[string]string{}, map[string]string{}, nil, 0
		previous := http.DefaultTransport
		DeferCleanup(func() { http.DefaultTransport = previous })
		http.DefaultTransport = checksumTransport(func(r *http.Request) (*http.Response, error) {
			address := r.URL.String()
			requests = append(requests, address)
			response := &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: http.NoBody, Request: r}
			if target, ok := redirects[address]; ok {
				response.StatusCode = http.StatusFound
				response.Header.Set("Location", target)
			} else if body, ok := files[address]; ok {
				response.StatusCode = http.StatusOK
				response.Body = io.NopCloser(strings.NewReader(body))
			}
			return response, nil
		})
	})

	DescribeTable("accepts the formats vendors publish", func(body string) {
		files[sums] = body
		result, err := fetch(ArtifactVerification{Policy: "required", ChecksumURL: sums})
		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(VerificationResult{ChecksumVerified: true, Checksum: "sha256:" + digest}))
		Expect(os.ReadFile(destination)).To(Equal(payload))
	},
		Entry("digest alone", digest+"\n"),
		Entry("digest alone in capitals", strings.ToUpper(digest)),
		Entry("text mode", digest+"  tool.deb\n"),
		Entry("binary mode", digest+" *tool.deb"),
		Entry("current folder", digest+"  ./tool.deb\n"),
		Entry("Windows line ends", other+"  a.deb\r\n"+digest+"  tool.deb\r\n"),
		Entry("names that contain the file name", other+"  tool.deb.sig\n"+other+"  my-tool.deb\n"+other+"  old/tool.deb\n"+digest+"  tool.deb\n"),
	)

	It("matches the decoded file name of the URL, without its query", func() {
		files[sums] = other + "  my%20tool.deb\n" + digest + "  my tool.deb\n"
		_, err := fetchFrom("https://vendor.test/my%20tool.deb?arch=amd64", ArtifactVerification{ChecksumURL: sums})
		Expect(err).NotTo(HaveOccurred())
	})

	DescribeTable("stops before the download", func(body, message string) {
		files[sums] = body
		_, err := fetch(ArtifactVerification{ChecksumURL: sums})
		Expect(err).To(MatchError(ContainSubstring(message)))
		Expect(downloads).To(BeZero())
	},
		Entry("missing entry", digest+"  other.deb\n", `has no entry for "tool.deb"`),
		Entry("only longer names", digest+"  tool.deb.sig\n"+digest+"  my-tool.deb\n", "has no entry"),
		Entry("other letter case", digest+"  Tool.deb\n", "has no entry"),
		Entry("empty file", "", "has no entry"),
		Entry("web page", "<html><body>Sign in</body></html>", "has no entry"),
		Entry("two entries", digest+"  tool.deb\n"+other+"  tool.deb\n", "has 2 entries"),
		Entry("two equal entries", digest+"  tool.deb\n"+digest+" *tool.deb\n", "has 2 entries"),
		Entry("digest of the wrong length", digest[:62]+"  tool.deb\n", "invalid SHA256 digest"),
		Entry("digest that isn't hexadecimal", strings.Repeat("z", 64)+"  tool.deb\n", "invalid SHA256 digest"),
		Entry("one word that is no digest", "unavailable", "invalid SHA256 digest"),
		Entry("too large", strings.Repeat("#", maxChecksumFile)+"\n"+digest+"  tool.deb\n", "is larger than"),
	)

	It("accepts a file of exactly the largest size", func() {
		line := "\n" + digest + "  tool.deb\n"
		files[sums] = strings.Repeat("#", maxChecksumFile-len(line)) + line
		_, err := fetch(ArtifactVerification{ChecksumURL: sums})
		Expect(err).NotTo(HaveOccurred())
	})

	It("refuses an artifact that doesn't match, and caches nothing", func() {
		files[sums] = other + "  tool.deb\n"
		_, err := fetch(ArtifactVerification{ChecksumURL: sums})
		Expect(err).To(MatchError(ContainSubstring("checksum mismatch with checksum file " + sums)))
	})

	It("stops when the checksum file is unavailable", func() {
		_, err := fetch(ArtifactVerification{ChecksumURL: sums})
		Expect(err).To(MatchError(ContainSubstring("unavailable: HTTP 404")))
		Expect(downloads).To(BeZero())
	})

	Describe("latest-linux.yml of electron-builder", func() {
		const info = "https://vendor.test/latest-linux.yml"
		const app = "https://vendor.test/App.AppImage"
		update := func(files, rest string) string { return "version: 1.2.3\nfiles:\n" + files + rest }
		entry := func(name, sum string) string { return "  - url: " + name + "\n    sha512: " + sum + "\n    size: 5\n" }

		It("reads the base64 SHA-512 of the file, which path and sha512 repeat", func() {
			files[info] = update(entry("App.deb", "bad")+entry("App.AppImage", encoded), "path: App.AppImage\nsha512: "+encoded+"\nreleaseDate: '2026-11-02'\n")
			result, err := fetchFrom(app, ArtifactVerification{Policy: "required", ChecksumURL: info})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.ChecksumVerified).To(BeTrue())
			_, err = fetchFrom(app, ArtifactVerification{ChecksumURL: info})
			Expect(err).NotTo(HaveOccurred())
			Expect(downloads).To(Equal(2), "SHA512 alone is not a cache key")
		})

		It("reads a file from before files were listed", func() {
			files[info] = "version: 1.2.3\npath: App.AppImage\nsha512: " + encoded + "\n"
			_, err := fetchFrom(app, ArtifactVerification{ChecksumURL: info})
			Expect(err).NotTo(HaveOccurred())
		})

		DescribeTable("stops before the download", func(body, message string) {
			files[info] = body
			_, err := fetchFrom(app, ArtifactVerification{ChecksumURL: info})
			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(downloads).To(BeZero())
		},
			Entry("missing entry", update(entry("App-1.2.3.AppImage", encoded), ""), `has no entry for "App.AppImage"`),
			Entry("two entries", update(entry("App.AppImage", encoded)+entry("App.AppImage", encoded), ""), "has 2 entries"),
			Entry("path with another checksum", update(entry("App.AppImage", encoded), "path: App.AppImage\nsha512: AAAA\n"), "has 2 entries"),
			Entry("checksum that isn't base64", update(entry("App.AppImage", "'?'"), ""), "invalid SHA512 digest"),
			Entry("checksum of the wrong length", update(entry("App.AppImage", "AAAA"), ""), "invalid SHA512 digest"),
			Entry("no YAML", "\tfiles", "invalid YAML"),
		)

		It("refuses an artifact that doesn't match", func() {
			wrong := sha512.Sum512([]byte("other"))
			files[info] = update(entry("App.AppImage", base64.StdEncoding.EncodeToString(wrong[:])), "")
			_, err := fetchFrom(app, ArtifactVerification{ChecksumURL: info})
			Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
		})
	})

	Describe("published SHA256 cache", func() {
		metadata := ArtifactVerification{ChecksumURL: sums}
		BeforeEach(func() {
			files[sums] = digest + "  tool.deb\n"
			_, err := fetch(metadata)
			Expect(err).NotTo(HaveOccurred())
			Expect(ArtifactAvailableOffline(context.Background(), ArtifactVerification{SHA256: digest})).To(BeTrue())
		})

		It("checks the current release once per install, even on a hit", func() {
			Expect(os.WriteFile(destination, nil, 0o600)).To(Succeed())
			result, err := fetch(metadata)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(VerificationResult{ChecksumVerified: true, Checksum: "sha256:" + digest}))
			Expect(downloads).To(Equal(1))

			files[sums] = other
			_, err = fetch(metadata)
			Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
			Expect(downloads).To(Equal(2))
			Expect(requests).To(Equal([]string{sums, sums, sums}))
		})

		It("replaces damaged bytes before using them", func() {
			dir, err := artifactCacheDir()
			Expect(err).NotTo(HaveOccurred())
			Expect(os.WriteFile(filepath.Join(dir, digest), []byte("damaged"), 0o600)).To(Succeed())
			_, err = fetch(metadata)
			Expect(err).NotTo(HaveOccurred())
			Expect(downloads).To(Equal(2))
			Expect(requests).To(Equal([]string{sums, sums}))
			Expect(ArtifactAvailableOffline(context.Background(), ArtifactVerification{SHA256: digest})).To(BeTrue())
		})

		It("still requires the detached signature for cached bytes", func() {
			signed := MiseInstallVerification()
			signed.ChecksumURL = sums
			_, err := FetchArtifact(context.Background(), source, destination, signed, ArtifactFetchOptions{}, func(ctx context.Context, src, dest string) error {
				Expect(requests).To(Equal([]string{sums, sums, signed.SignatureURL}), "check the cached copy before retrying")
				return download(ctx, src, dest)
			})
			Expect(err).To(MatchError(ContainSubstring("signature unavailable")))
		})

		It("bypasses a hit on request and refuses to guess the release offline", func() {
			_, err := FetchArtifact(context.Background(), source, destination, metadata, ArtifactFetchOptions{NoCache: true}, download)
			Expect(err).NotTo(HaveOccurred())
			Expect(downloads).To(Equal(2))
			Expect(ArtifactAvailableOffline(context.Background(), metadata)).To(BeFalse())
			_, err = FetchArtifact(context.Background(), source, destination, metadata, ArtifactFetchOptions{Offline: true}, download)
			Expect(err).To(MatchError(ContainSubstring("checksum_url cannot be fetched offline")))
			Expect(requests).To(Equal([]string{sums, sums}))
		})
	})

	Describe("with sha256", func() {
		It("needs both to match", func() {
			files[sums] = digest + "  tool.deb\n"
			_, err := fetch(ArtifactVerification{SHA256: digest, ChecksumURL: sums})
			Expect(err).NotTo(HaveOccurred())

			_, err = fetch(ArtifactVerification{SHA256: other, ChecksumURL: sums})
			Expect(err).To(MatchError(ContainSubstring("does not list the configured sha256")))
			files[sums] = other + "  tool.deb\n"
			_, err = fetch(ArtifactVerification{SHA256: digest, ChecksumURL: sums})
			Expect(err).To(MatchError(ContainSubstring("does not list the configured sha256")))
		})

		It("needs both to match when the checksum file has a SHA-512", func() {
			const info = "https://vendor.test/latest-linux.yml"
			files[info] = "path: tool.deb\nsha512: " + encoded + "\n"
			_, err := fetch(ArtifactVerification{SHA256: digest, ChecksumURL: info})
			Expect(err).NotTo(HaveOccurred())
			_, err = fetch(ArtifactVerification{SHA256: other, ChecksumURL: info})
			Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
		})

		It("keeps a good cached artifact when only the checksum file differs", func() {
			const info = "https://vendor.test/latest-linux.yml"
			_, err := fetch(ArtifactVerification{SHA256: digest})
			Expect(err).NotTo(HaveOccurred())
			files[info] = "path: tool.deb\nsha512: " + base64.StdEncoding.EncodeToString(make([]byte, 64)) + "\n"
			_, err = fetch(ArtifactVerification{SHA256: digest, ChecksumURL: info})
			Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
			Expect(ArtifactAvailableOffline(context.Background(), ArtifactVerification{SHA256: digest})).To(BeTrue())
		})

		It("asks the checksum file even when the artifact is cached", func() {
			files[sums] = digest + "  tool.deb\n"
			metadata := ArtifactVerification{SHA256: digest, ChecksumURL: sums}
			_, err := fetch(metadata)
			Expect(err).NotTo(HaveOccurred())
			_, err = fetch(metadata)
			Expect(err).NotTo(HaveOccurred())
			Expect(downloads).To(Equal(1))
			Expect(requests).To(Equal([]string{sums, sums}))

			Expect(ArtifactAvailableOffline(context.Background(), metadata)).To(BeFalse())
			_, err = FetchArtifact(context.Background(), source, destination, metadata, ArtifactFetchOptions{Offline: true}, download)
			Expect(err).To(MatchError(ContainSubstring("cannot be fetched offline")))
		})
	})

	Describe("upgrades", func() {
		const signature = "https://vendor.test/latest/tool.deb.asc"
		latest := func(metadata ArtifactVerification) ArtifactPin {
			pin, err := LatestPin(context.Background(), source, metadata, ArtifactFetchOptions{})
			Expect(err).NotTo(HaveOccurred())
			return pin
		}
		decide := func(metadata ArtifactVerification) UpgradeDecision {
			decision, err := DecideArtifactUpgrade("p", "tool", latest(metadata), true)
			Expect(err).NotTo(HaveOccurred())
			return decision
		}

		DescribeTable("reinstalls when the checksum file lists another checksum", func(metadata ArtifactVerification) {
			files[sums] = digest + "  tool.deb\n"
			pin := InstalledPin(source, metadata, VerificationResult{Checksum: "sha256:" + digest})
			Expect(latest(metadata)).To(Equal(pin))
			pin.SHA256 = other // the file's own digest, as deb keeps it
			Expect(RecordArtifactPin("p", "tool", pin)).To(Succeed())
			Expect(decide(metadata)).To(Equal(UpgradeSkip))

			files[sums] = other + "  tool.deb\n"
			Expect(decide(metadata)).To(Equal(UpgradeReinstall))
			Expect(downloads).To(BeZero())
		},
			Entry("alone", ArtifactVerification{ChecksumURL: sums}),
			Entry("with a signature", ArtifactVerification{ChecksumURL: sums, SignatureURL: signature}),
		)

		It("keeps an install when the catalog drops checksum_url", func() {
			Expect(RecordArtifactPin("p", "tool", ArtifactPin{URL: source, SignatureURL: signature, Checksum: "sha256:" + digest})).To(Succeed())
			Expect(decide(ArtifactVerification{SignatureURL: signature})).To(Equal(UpgradeSkip))
			Expect(decide(ArtifactVerification{SHA256: digest})).To(Equal(UpgradeReinstall))
		})

		It("leaves the checksum file alone when sha256 already fixes the artifact", func() {
			metadata := ArtifactVerification{SHA256: digest, ChecksumURL: sums}
			Expect(latest(metadata)).To(Equal(ArtifactPin{URL: source, SHA256: digest}))
			Expect(InstalledPin(source, metadata, VerificationResult{Checksum: "sha256:" + digest})).To(Equal(latest(metadata)))
			Expect(requests).To(BeEmpty())
		})

		It("says why it can't tell", func() {
			_, err := LatestPin(context.Background(), source, ArtifactVerification{ChecksumURL: sums}, ArtifactFetchOptions{})
			Expect(err).To(MatchError(ContainSubstring("unavailable")))
			_, err = LatestPin(context.Background(), source, ArtifactVerification{ChecksumURL: sums}, ArtifactFetchOptions{Offline: true})
			Expect(err).To(MatchError(ContainSubstring("cannot be fetched offline")))
		})

		It("reports the checksum with the result", func() {
			result := Result{Changes: []Change{{Kind: "package"}, {Kind: "package", Detail: VerificationResult{Checksum: "sha256:" + digest}.Detail()}}}
			Expect(InstalledChecksum(result)).To(Equal("sha256:" + digest))
			Expect(InstalledChecksum(Result{})).To(BeEmpty())
			Expect(VerificationResult{}.Detail()).To(BeNil())
		})
	})

	Describe("addresses", func() {
		const mirror = "https://cdn.test/tool.sha256"

		It("follows a redirect to another HTTPS host", func() {
			redirects[sums], files[mirror] = mirror, digest
			_, err := fetch(ArtifactVerification{ChecksumURL: sums})
			Expect(err).NotTo(HaveOccurred())
			Expect(requests).To(Equal([]string{sums, mirror}))
		})

		DescribeTable("refuses a redirect", func(target, message string) {
			redirects[sums] = target
			redirects["https://cdn.test/hop"] = "http://cdn.test/tool.sha256"
			files["http://cdn.test/tool.sha256"] = digest
			_, err := fetch(ArtifactVerification{ChecksumURL: sums})
			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(downloads).To(BeZero())
			Expect(requests).NotTo(ContainElement(HavePrefix("http://")))
		},
			Entry("to HTTP", "http://cdn.test/tool.sha256", "must use https"),
			Entry("to HTTP by way of HTTPS", "https://cdn.test/hop", "must use https"),
			Entry("to a private address", "https://192.168.1.1/tool.sha256", "private address"),
			Entry("to itself", sums, "stopped after 10 redirects"),
		)

		DescribeTable("refuses an address in the configuration", func(address, message string) {
			_, err := VerificationFromOptions(ArtifactVerification{ChecksumURL: address}, nil)
			Expect(err).To(MatchError(ContainSubstring(message)))
			_, err = fetch(ArtifactVerification{ChecksumURL: address})
			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(requests).To(BeEmpty())
		},
			Entry("HTTP", "http://vendor.test/SHA256SUMS", "must use https"),
			Entry("no scheme", "SHA256SUMS", "must use https"),
			Entry("no host", "https:///SHA256SUMS", "has no host"),
			Entry("localhost", "https://localhost/SHA256SUMS", "private address"),
			Entry("loopback", "https://127.0.0.1/SHA256SUMS", "private address"),
			Entry("broken", "https://vendor.test/%zz", "invalid checksum_url"),
		)

		DescribeTable("keeps user, query and fragment out of messages", func(address, message string) {
			_, err := fetch(ArtifactVerification{ChecksumURL: address})
			Expect(err).To(MatchError(And(ContainSubstring(message), Not(ContainSubstring("hunter2")))))
		},
			Entry("no such file", "https://hunter2:hunter2@vendor.test/SHA256SUMS?token=hunter2#hunter2", "checksum file https://vendor.test/SHA256SUMS unavailable"),
			Entry("refused address", "http://vendor.test/SHA256SUMS?token=hunter2", "must use https"),
			Entry("broken address", "https://vendor.test/%zz?token=hunter2", "invalid checksum_url"),
		)

		It("keeps them out of the message of a refused redirect", func() {
			redirects[sums] = "http://cdn.test/tool.sha256?token=hunter2"
			_, err := fetch(ArtifactVerification{ChecksumURL: sums})
			Expect(err).To(MatchError(And(ContainSubstring("must use https"), Not(ContainSubstring("hunter2")))))
		})

		It("doesn't connect to a private address that a public name resolves to", func() {
			server := httptest.NewTLSServer(http.NotFoundHandler())
			DeferCleanup(server.Close)
			http.DefaultTransport = server.Client().Transport
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
			Expect(err).NotTo(HaveOccurred())
			response, err := (&http.Client{Transport: ArtifactTransport{}}).Do(req)
			if response != nil {
				_ = response.Body.Close()
			}
			Expect(err).To(MatchError(ContainSubstring("private IP address")))
		})
	})

	It("checks a local file under its own name", func() {
		files[sums] = digest + "  tool.deb\n"
		local := filepath.Join(GinkgoT().TempDir(), "tool.deb")
		Expect(os.WriteFile(local, payload, 0o600)).To(Succeed())
		result, err := VerifyArtifact(context.Background(), local, ArtifactVerification{ChecksumURL: sums})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.ChecksumVerified).To(BeTrue())
		Expect(os.WriteFile(local, bytes.ToUpper(payload), 0o600)).To(Succeed())
		_, err = VerifyArtifact(context.Background(), local, ArtifactVerification{ChecksumURL: sums})
		Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
	})
})
