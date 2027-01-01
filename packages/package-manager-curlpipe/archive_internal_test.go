package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// buildArchive writes a gzipped tarball of files (member name -> content)
// and returns its path and SHA256. A content of "->target" makes a symlink.
func buildArchive(files map[string]string) (string, string) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		content := files[name]
		if strings.HasPrefix(content, "->") {
			Expect(tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeSymlink, Linkname: content[2:], Mode: 0o777})).To(Succeed())
			continue
		}
		Expect(tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(content))})).To(Succeed())
		_, err := tw.Write([]byte(content))
		Expect(err).NotTo(HaveOccurred())
	}
	Expect(tw.Close()).To(Succeed())
	Expect(gz.Close()).To(Succeed())
	archive := filepath.Join(GinkgoT().TempDir(), "tool.tar.gz")
	Expect(os.WriteFile(archive, buf.Bytes(), 0o600)).To(Succeed())
	sum := sha256.Sum256(buf.Bytes())
	return archive, hex.EncodeToString(sum[:])
}

// checksumServer answers every request with the text body returns.
type checksumServer func() string

func (body checksumServer) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body())), Request: r}, nil
}

var _ = Describe("curlpipe release archives", func() {
	var (
		downloads   []string
		fixtures    map[string]string
		destination string
		plugin      *CurlpipePlugin
	)

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("release archives are installed with tar and install(1)")
		}
		testhost.SetHome(GinkgoT(), GinkgoT().TempDir())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		DeferCleanup(sdk.SetArtifactDirsForTesting(GinkgoT().TempDir(), GinkgoT().TempDir()))
		downloads = nil
		fixtures = map[string]string{}
		destination = filepath.Join(GinkgoT().TempDir(), "bin")
		plugin = NewCurlpipePlugin()

		oldDownload, oldInstall := downloadArtifact, runInstallCommand
		DeferCleanup(func() { downloadArtifact, runInstallCommand = oldDownload, oldInstall })
		downloadArtifact = func(_ context.Context, source, dest string) error {
			downloads = append(downloads, source)
			data, err := os.ReadFile(fixtures[source])
			if err != nil {
				return err
			}
			return os.WriteFile(dest, data, 0o600)
		}
		// Run install steps unprivileged in the test's temp destination.
		runInstallCommand = func(ctx context.Context, _ bool, name string, args ...string) error {
			out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
			if err != nil {
				return fmt.Errorf("%w: %s", err, out)
			}
			return nil
		}
	})

	item := func(url, digest string) CurlpipeItem {
		return CurlpipeItem{
			DownloadItemBase: sdk.DownloadItemBase{ID: "fixture-tool"},
			URL:              url,
			Verification:     sdk.ArtifactVerification{SHA256: digest},
			InstalledBinary:  "devex-fixture-tool",
			Destination:      destination,
		}
	}
	run := func(command string, items ...CurlpipeItem) (sdk.Response, error) {
		builder := sdktest.NewRequest(command)
		for _, it := range items {
			builder = builder.Item(it)
		}
		return sdktest.RunProvider(context.Background(), plugin, builder.Build())
	}

	It("installs only the declared binary from a pinned archive and reports it installed", func() {
		archive, digest := buildArchive(map[string]string{"devex-fixture-tool": "#!/bin/sh\necho v1\n", "README.md": "docs"})
		url := "https://github.com/example/tool/releases/download/v1/tool.tar.gz"
		fixtures[url] = archive

		_, err := run(sdk.CommandInstall, item(url, digest))
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Join(destination, "devex-fixture-tool")).To(BeAnExistingFile())
		Expect(filepath.Join(destination, "README.md")).NotTo(BeAnExistingFile())

		resp, err := run(sdk.CommandIsInstalled, item(url, digest))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.MissingItems()).To(BeEmpty())
	})

	It("refuses an archive whose checksum does not match and installs nothing", func() {
		archive, _ := buildArchive(map[string]string{"devex-fixture-tool": "x"})
		url := "https://github.com/example/tool/releases/download/v1/tool.tar.gz"
		fixtures[url] = archive

		_, err := run(sdk.CommandInstall, item(url, hex.EncodeToString(make([]byte, 32))))
		Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
		Expect(destination).NotTo(BeADirectory())
	})

	Context("with a checksum file (#852)", func() {
		const url = "https://github.com/example/tool/releases/latest/download/tool.tar.gz"
		const sums = "https://github.com/example/tool/releases/latest/download/SHA256SUMS"
		var served string

		BeforeEach(func() {
			previous := http.DefaultTransport
			DeferCleanup(func() { http.DefaultTransport = previous })
			http.DefaultTransport = checksumServer(func() string { return served })
		})
		checked := func() CurlpipeItem {
			it := item(url, "")
			it.Verification = sdk.ArtifactVerification{Policy: "required", ChecksumURL: sums}
			return it
		}

		It("installs an archive that matches", func() {
			archive, digest := buildArchive(map[string]string{"devex-fixture-tool": "x"})
			fixtures[url], served = archive, digest+"  tool.tar.gz\n"
			_, err := run(sdk.CommandInstall, checked())
			Expect(err).NotTo(HaveOccurred())
			Expect(filepath.Join(destination, "devex-fixture-tool")).To(BeAnExistingFile())
		})

		DescribeTable("installs nothing when the check fails", func(name, message string) {
			archive, _ := buildArchive(map[string]string{"devex-fixture-tool": "x"})
			fixtures[url], served = archive, strings.Repeat("0", 64)+"  "+name+"\n"
			_, err := run(sdk.CommandInstall, checked())
			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(destination).NotTo(BeADirectory())
		},
			Entry("missing entry", "other.tar.gz", "has no entry"),
			Entry("mismatch", "tool.tar.gz", "checksum mismatch"),
		)

		It("names the checksum file in the plan", func() {
			plan, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Item(checked()).DryRun(true).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.Downloads[0].Verification.ChecksumURL).To(Equal(sums))
			Expect(downloads).To(BeEmpty())
		})
	})

	It("refuses an archive whose signature cannot be verified", func() {
		archive, _ := buildArchive(map[string]string{"devex-fixture-tool": "x"})
		url := "https://github.com/example/tool/releases/download/v1/tool.tar.gz"
		fixtures[url] = archive
		it := item(url, "")
		it.Verification = sdk.ArtifactVerification{SignatureURL: url + ".asc"}

		_, err := run(sdk.CommandInstall, it)
		Expect(err).To(MatchError(ContainSubstring("download integrity verification failed")))
		Expect(destination).NotTo(BeADirectory())
	})

	It("refuses unpinned archives, untrusted hosts and relative destinations before downloading", func() {
		url := "https://github.com/example/tool/releases/download/v1/tool.tar.gz"
		_, err := run(sdk.CommandInstall, item(url, ""))
		Expect(err).To(MatchError(ContainSubstring("needs verification.sha256, verification.checksum_url or verification.signature_url")))

		_, err = run(sdk.CommandInstall, item("https://example.com/tool.tar.gz", hex.EncodeToString(make([]byte, 32))))
		Expect(err).To(MatchError(ContainSubstring("is not trusted")))

		relative := item(url, hex.EncodeToString(make([]byte, 32)))
		relative.Destination = "bin"
		_, err = run(sdk.CommandInstall, relative)
		Expect(err).To(MatchError(ContainSubstring("absolute destination")))

		nested := item(url, hex.EncodeToString(make([]byte, 32)))
		nested.InstalledBinary = "bin/tool"
		_, err = run(sdk.CommandInstall, nested)
		Expect(err).To(MatchError(ContainSubstring("must be a file name or an absolute path inside")))

		outside := item(url, hex.EncodeToString(make([]byte, 32)))
		outside.InstalledBinary = "/usr/bin/tool"
		_, err = run(sdk.CommandInstall, outside)
		Expect(err).To(MatchError(ContainSubstring("must be a file name or an absolute path inside")))
		Expect(downloads).To(BeEmpty())
	})

	It("refuses link members and paths outside the archive", func() {
		url := "https://github.com/example/tool/releases/download/v1/tool.tar.gz"
		archive, digest := buildArchive(map[string]string{"devex-fixture-tool": "x", "evil": "->/etc/passwd"})
		fixtures[url] = archive
		_, err := run(sdk.CommandInstall, item(url, digest))
		Expect(err).To(MatchError(ContainSubstring("link member")))

		escaping, escDigest := buildArchive(map[string]string{"../devex-fixture-tool": "x"})
		fixtures[url] = escaping
		_, err = run(sdk.CommandInstall, item(url, escDigest))
		Expect(err).To(MatchError(ContainSubstring("unsafe path")))
	})

	It("extracts the extract_path directory into destination when the binary is not at its top", func() {
		archive, digest := buildArchive(map[string]string{
			"tool-1.0/bin/devex-fixture-tool": "#!/bin/sh\n",
			"tool-1.0/lib/runtime.so":         "lib",
			"other/ignored":                   "x",
		})
		url := "https://github.com/example/tool/releases/download/v1/tool.tar.gz"
		fixtures[url] = archive
		it := item(url, digest)
		it.ExtractPath = "tool-1.0"

		_, err := run(sdk.CommandInstall, it)
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Join(destination, "bin", "devex-fixture-tool")).To(BeAnExistingFile())
		Expect(filepath.Join(destination, "lib", "runtime.so")).To(BeAnExistingFile())
		Expect(filepath.Join(destination, "other")).NotTo(BeAnExistingFile())
	})

	It("finds a nested archive's executable by its installed_binary path when it is not on PATH", func() {
		archive, digest := buildArchive(map[string]string{
			"tool-linux-x86_64/bin/devex-fixture-tool": "#!/bin/sh\n",
			"tool-linux-x86_64/lib/runtime.so":         "lib",
		})
		url := "https://github.com/example/tool/releases/download/v1/tool.tar.gz"
		fixtures[url] = archive
		it := item(url, digest)
		it.InstalledBinary = filepath.Join(destination, "tool-linux-x86_64", "bin", "devex-fixture-tool")

		_, err := run(sdk.CommandInstall, it)
		Expect(err).NotTo(HaveOccurred())
		Expect(it.InstalledBinary).To(BeAnExistingFile())
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		resp, err := run(sdk.CommandIsInstalled, it)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.MissingItems()).To(BeEmpty())
	})

	It("upgrades only when the catalog pin changes", func() {
		v1, d1 := buildArchive(map[string]string{"devex-fixture-tool": "#!/bin/sh\necho v1\n"})
		v2, d2 := buildArchive(map[string]string{"devex-fixture-tool": "#!/bin/sh\necho v2\n"})
		url1 := "https://github.com/example/tool/releases/download/v1/tool.tar.gz"
		url2 := "https://github.com/example/tool/releases/download/v2/tool.tar.gz"
		fixtures[url1], fixtures[url2] = v1, v2

		resp, err := run(sdk.CommandUpgrade, item(url1, d1))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))

		_, err = run(sdk.CommandInstall, item(url1, d1))
		Expect(err).NotTo(HaveOccurred())
		downloads = nil

		resp, err = run(sdk.CommandUpgrade, item(url1, d1))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(downloads).To(BeEmpty())

		resp, err = run(sdk.CommandUpgrade, item(url2, d2))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
		Expect(os.ReadFile(filepath.Join(destination, "devex-fixture-tool"))).To(ContainSubstring("v2"))

		_, err = run(sdk.CommandUpgrade, item(url2, hex.EncodeToString(make([]byte, 32))))
		Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
		Expect(os.ReadFile(filepath.Join(destination, "devex-fixture-tool"))).To(ContainSubstring("v2"))
	})

	Context("when an upgrade fails partway", func() {
		const url1 = "https://github.com/example/tool/releases/download/v1/tool.tar.gz"
		const url2 = "https://github.com/example/tool/releases/download/v2/tool.tar.gz"

		// stub puts a command ahead of the real one on PATH.
		stub := func(name, script string) {
			dir := GinkgoT().TempDir()
			Expect(os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o755)).To(Succeed())
			GinkgoT().Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		}
		output := func(path string) string {
			out, err := exec.CommandContext(context.Background(), path).CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), string(out))
			return strings.TrimSpace(string(out))
		}
		leftovers := func() []string {
			found, err := filepath.Glob(filepath.Join(destination, ".devex-*"))
			Expect(err).NotTo(HaveOccurred())
			return found
		}

		It("keeps the old binary working when writing the new one fails", func() {
			v1, d1 := buildArchive(map[string]string{"devex-fixture-tool": "#!/bin/sh\necho v1\n"})
			v2, d2 := buildArchive(map[string]string{"devex-fixture-tool": "#!/bin/sh\necho v2\n"})
			fixtures[url1], fixtures[url2] = v1, v2
			_, err := run(sdk.CommandInstall, item(url1, d1))
			Expect(err).NotTo(HaveOccurred())

			// A full disk: install(1) replaces its target and then fails.
			stub("install", "for target; do :; done\nrm -f \"$target\"\nprintf partial > \"$target\"\nexit 1\n")
			_, err = run(sdk.CommandUpgrade, item(url2, d2))
			Expect(err).To(HaveOccurred())
			Expect(output(filepath.Join(destination, "devex-fixture-tool"))).To(Equal("v1"))
			Expect(leftovers()).To(BeEmpty())
		})

		tree := func(version string) map[string]string {
			return map[string]string{
				"tool/bin/devex-fixture-tool": "#!/bin/sh\n. \"$(dirname \"$0\")/../lib/version\"\necho " + version + "/$lib\n",
				"tool/lib/version":            "lib=" + version + "\n",
				"tool/share/doc":              version,
			}
		}
		treeItem := func(url, digest string) CurlpipeItem {
			it := item(url, digest)
			it.ExtractPath = "tool"
			it.InstalledBinary = filepath.Join(destination, "bin", "devex-fixture-tool")
			return it
		}

		It("puts every replaced file back when a later file cannot be placed", func() {
			v1, d1 := buildArchive(tree("v1"))
			files := tree("v2")
			files["tool/added/new-in-v2"] = "x"
			v2, d2 := buildArchive(files)
			fixtures[url1], fixtures[url2] = v1, v2
			_, err := run(sdk.CommandInstall, treeItem(url1, d1))
			Expect(err).NotTo(HaveOccurred())
			binary := filepath.Join(destination, "bin", "devex-fixture-tool")
			Expect(output(binary)).To(Equal("v1/v1"))
			// The destination may be shared, like /usr/local.
			own := filepath.Join(destination, "share", "users-own-file")
			Expect(os.WriteFile(own, []byte("mine"), 0o600)).To(Succeed())

			stub("mv", "case \"$*\" in *\"/new/./share/doc \"*) exit 1;; esac\nexec /bin/mv \"$@\"\n")
			_, err = run(sdk.CommandUpgrade, treeItem(url2, d2))
			Expect(err).To(HaveOccurred())
			Expect(output(binary)).To(Equal("v1/v1"))
			Expect(os.ReadFile(filepath.Join(destination, "share", "doc"))).To(Equal([]byte("v1")))
			Expect(filepath.Join(destination, "added")).NotTo(BeADirectory())
			Expect(os.ReadFile(own)).To(Equal([]byte("mine")))
			Expect(leftovers()).To(BeEmpty())

			// The failed upgrade did not record the new pin, so the next one retries.
			stub("mv", "exec /bin/mv \"$@\"\n")
			resp, err := run(sdk.CommandUpgrade, treeItem(url2, d2))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
			Expect(output(binary)).To(Equal("v2/v2"))
			Expect(filepath.Join(destination, "added", "new-in-v2")).To(BeAnExistingFile())
			Expect(os.ReadFile(own)).To(Equal([]byte("mine")))
			Expect(leftovers()).To(BeEmpty())
		})

		It("changes nothing when a new file's name is taken by a directory", func() {
			v1, d1 := buildArchive(tree("v1"))
			files := tree("v2")
			files["tool/share/extra"] = "x"
			v2, d2 := buildArchive(files)
			fixtures[url1], fixtures[url2] = v1, v2
			_, err := run(sdk.CommandInstall, treeItem(url1, d1))
			Expect(err).NotTo(HaveOccurred())
			taken := filepath.Join(destination, "share", "extra", "file")
			Expect(os.MkdirAll(filepath.Dir(taken), 0o755)).To(Succeed())
			Expect(os.WriteFile(taken, []byte("mine"), 0o600)).To(Succeed())

			_, err = run(sdk.CommandUpgrade, treeItem(url2, d2))
			Expect(err).To(MatchError(ContainSubstring("is a directory")))
			Expect(output(filepath.Join(destination, "bin", "devex-fixture-tool"))).To(Equal("v1/v1"))
			Expect(taken).To(BeAnExistingFile())
			Expect(leftovers()).To(BeEmpty())
		})
	})

	It("reinstalls once an install that has no recorded pin", func() {
		archive, digest := buildArchive(map[string]string{"devex-fixture-tool": "#!/bin/sh\n"})
		url := "https://github.com/example/tool/releases/download/v1/tool.tar.gz"
		fixtures[url] = archive
		Expect(os.MkdirAll(destination, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(destination, "devex-fixture-tool"), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())

		resp, err := run(sdk.CommandUpgrade, item(url, digest))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
		resp, err = run(sdk.CommandUpgrade, item(url, digest))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
	})

	It("skips items already present on ensure-installed", func() {
		Expect(os.MkdirAll(destination, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(destination, "devex-fixture-tool"), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
		resp, err := run(sdk.CommandEnsureInstalled, item("https://github.com/example/tool/releases/download/v1/tool.tar.gz", hex.EncodeToString(make([]byte, 32))))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(downloads).To(BeEmpty())
	})
})
