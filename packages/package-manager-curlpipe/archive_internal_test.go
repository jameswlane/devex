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
	"io/fs"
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
// and returns its path and SHA256. A content of "->target" makes a symlink,
// "=>target" a hard link and "|" a pipe.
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
		special := map[string]byte{"->": tar.TypeSymlink, "=>": tar.TypeLink, "|": tar.TypeFifo}
		mark := content[:min(2, len(content))]
		if kind, ok := special[mark]; ok {
			Expect(tw.WriteHeader(&tar.Header{Name: name, Typeflag: kind, Linkname: content[len(mark):], Mode: 0o777})).To(Succeed())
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

		It("reuses a cached archive matching the release checksum", func() {
			archive, digest := buildArchive(map[string]string{"devex-fixture-tool": "binary"})
			sdk.KeepArtifact(archive, digest)
			served = digest + "  tool.tar.gz\n"
			_, err := run(sdk.CommandInstall, checked())
			Expect(err).NotTo(HaveOccurred())
			Expect(downloads).To(BeEmpty())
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

		It("upgrades only when the checksum file lists another checksum", func() {
			v1, d1 := buildArchive(map[string]string{"devex-fixture-tool": "#!/bin/sh\necho v1\n"})
			v2, d2 := buildArchive(map[string]string{"devex-fixture-tool": "#!/bin/sh\necho v2\n"})
			fixtures[url], served = v1, d1+"  tool.tar.gz\n"
			resp, err := run(sdk.CommandUpgrade, checked())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))

			resp, err = run(sdk.CommandInstall, checked())
			Expect(err).NotTo(HaveOccurred())
			Expect(sdk.InstalledChecksum(resp.Results[0])).To(Equal("sha256:" + d1))
			downloads = nil
			resp, err = run(sdk.CommandUpgrade, checked())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(downloads).To(BeEmpty())

			fixtures[url], served = v2, d2+"  tool.tar.gz\n"
			resp, err = run(sdk.CommandUpgrade, checked())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
			Expect(sdk.InstalledChecksum(resp.Results[0])).To(Equal("sha256:" + d2))
			Expect(os.ReadFile(filepath.Join(destination, "devex-fixture-tool"))).To(ContainSubstring("v2"))

			served = "gone"
			_, err = run(sdk.CommandUpgrade, checked())
			Expect(err).To(MatchError(ContainSubstring("failed to check fixture-tool for an upgrade")))
		})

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

	It("refuses unpinned archives, plain HTTP and relative destinations before downloading", func() {
		url := "https://github.com/example/tool/releases/download/v1/tool.tar.gz"
		_, err := run(sdk.CommandInstall, item(url, ""))
		Expect(err).To(MatchError(ContainSubstring("needs verification.sha256, verification.checksum_url or verification.signature_url")))

		_, err = run(sdk.CommandInstall, item("https://example.com/tool.tar.gz", ""))
		Expect(err).To(MatchError(ContainSubstring("needs verification.sha256")), "another host needs verification too")

		_, err = run(sdk.CommandInstall, item("http://example.com/tool.tar.gz", hex.EncodeToString(make([]byte, 32))))
		Expect(err).To(HaveOccurred())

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

	It("installs a verified archive from any HTTPS host (#852)", func() {
		archive, digest := buildArchive(map[string]string{"devex-fixture-tool": "x"})
		url := "https://download.vendor.test/tool.tar.gz"
		fixtures[url] = archive
		_, err := run(sdk.CommandInstall, item(url, digest))
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Join(destination, "devex-fixture-tool")).To(BeAnExistingFile())
	})

	It("refuses a path outside the archive", func() {
		url := "https://github.com/example/tool/releases/download/v1/tool.tar.gz"
		escaping, digest := buildArchive(map[string]string{"../devex-fixture-tool": "x"})
		fixtures[url] = escaping
		_, err := run(sdk.CommandInstall, item(url, digest))
		Expect(err).To(MatchError(ContainSubstring("unsafe path")))
	})

	Context("with limits on the size", func() {
		const url = "https://github.com/example/tool/releases/download/v1/tool.tar.gz"
		var size int64

		BeforeEach(func() {
			download, unpacked := maxDownloadSize, maxUnpackedSize
			DeferCleanup(func() { maxDownloadSize, maxUnpackedSize = download, unpacked })
			archive, _ := buildArchive(map[string]string{"devex-fixture-tool": strings.Repeat("x", 600), "doc": strings.Repeat("y", 400)})
			fixtures[url] = archive
			info, err := os.Stat(archive)
			Expect(err).NotTo(HaveOccurred())
			size = info.Size()
		})
		install := func() error {
			data, err := os.ReadFile(fixtures[url])
			Expect(err).NotTo(HaveOccurred())
			_, err = run(sdk.CommandInstall, item(url, fmt.Sprintf("%x", sha256.Sum256(data))))
			return err
		}

		It("accepts an archive of exactly the largest size", func() {
			maxDownloadSize, maxUnpackedSize = size, 1000
			Expect(install()).To(Succeed())
		})

		It("refuses a larger download", func() {
			maxDownloadSize = size - 1
			Expect(install()).To(MatchError(ContainSubstring("is larger than")))
			Expect(destination).NotTo(BeADirectory())
		})

		It("refuses an archive that unpacks to more", func() {
			maxUnpackedSize = 999
			Expect(install()).To(MatchError(ContainSubstring("unpacks to more than")))
			Expect(destination).NotTo(BeADirectory())
		})
	})

	Context("with links in the archive", func() {
		const url1 = "https://github.com/example/tool/releases/download/v1/tool.tar.gz"
		const url2 = "https://github.com/example/tool/releases/download/v2/tool.tar.gz"

		install := func(command, url string, files map[string]string) error {
			archive, digest := buildArchive(files)
			fixtures[url] = archive
			it := item(url, digest)
			it.ExtractPath = "tool"
			it.InstalledBinary = filepath.Join(destination, "bin", "devex-fixture-tool")
			_, err := run(command, it)
			return err
		}
		tree := func(version string) map[string]string {
			return map[string]string{
				"tool/bin/devex-fixture-tool": version,
				"tool/bin/alias":              "->devex-fixture-tool",
				"tool/lib/" + version + "/x":  version,
				"tool/lib/current":            "->" + version,
				"tool/legal":                  "->lib/current/../" + version,
			}
		}
		read := func(name string) string {
			data, err := os.ReadFile(filepath.Join(destination, name))
			Expect(err).NotTo(HaveOccurred())
			return string(data)
		}
		entries := func() []string {
			var found []string
			Expect(filepath.Walk(destination, func(path string, _ os.FileInfo, err error) error {
				found = append(found, path)
				return err
			})).To(Succeed())
			return found
		}

		It("installs and upgrades links that stay inside, also those to folders", func() {
			Expect(install(sdk.CommandInstall, url1, tree("v1"))).To(Succeed())
			Expect(read("bin/alias")).To(Equal("v1"))
			Expect(read("lib/current/x")).To(Equal("v1"))
			Expect(read("legal/x")).To(Equal("v1"))

			Expect(install(sdk.CommandUpgrade, url2, tree("v2"))).To(Succeed())
			Expect(read("bin/alias")).To(Equal("v2"))
			Expect(os.Readlink(filepath.Join(destination, "lib", "current"))).To(Equal("v2"))
			Expect(read("legal/x")).To(Equal("v2"))
			Expect(filepath.Join(destination, "lib", "v1", "v2")).NotTo(BeAnExistingFile(), "the link replaces the old one, not a file in its folder")
		})

		DescribeTable("puts the old links back when the upgrade fails at", func(failing string) {
			Expect(install(sdk.CommandInstall, url1, tree("v1"))).To(Succeed())
			before := entries()
			dir := GinkgoT().TempDir()
			Expect(os.WriteFile(filepath.Join(dir, "mv"), []byte("#!/bin/sh\ncase \"$*\" in *\"/new/./"+failing+" \"*) exit 1;; esac\nexec /bin/mv \"$@\"\n"), 0o755)).To(Succeed())
			GinkgoT().Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

			Expect(install(sdk.CommandUpgrade, url2, tree("v2"))).NotTo(Succeed())
			Expect(read("bin/alias")).To(Equal("v1"))
			Expect(read("lib/current/x")).To(Equal("v1"))
			Expect(read("legal/x")).To(Equal("v1"))
			Expect(entries()).To(Equal(before))
		},
			Entry("a link to a file", "bin/alias"),
			Entry("a link to a folder", "lib/current"),
			Entry("a link to a folder at the top", "legal"),
			Entry("a file", "bin/devex-fixture-tool"),
			Entry("a new folder", "lib/v2"),
		)

		It("keeps a folder of the user whose name a link takes", func() {
			own := filepath.Join(destination, "legal", "mine")
			Expect(os.MkdirAll(filepath.Dir(own), 0o755)).To(Succeed())
			Expect(os.WriteFile(own, nil, 0o600)).To(Succeed())
			Expect(install(sdk.CommandInstall, url1, tree("v1"))).To(MatchError(ContainSubstring("is a directory")))
			Expect(own).To(BeAnExistingFile())
			Expect(filepath.Join(destination, "bin")).NotTo(BeADirectory())
		})

		It("refuses a link whose target only the destination has", func() {
			outside := GinkgoT().TempDir()
			Expect(os.MkdirAll(destination, 0o755)).To(Succeed())
			Expect(os.Symlink(outside, filepath.Join(destination, "data"))).To(Succeed())
			files := tree("v1")
			files["tool/evil"] = "->data"
			Expect(install(sdk.CommandInstall, url1, files)).To(MatchError(ContainSubstring("does not point to")))
			Expect(os.ReadDir(destination)).To(HaveLen(1))
		})

		It("installs a single binary without the links beside it", func() {
			archive, digest := buildArchive(map[string]string{"devex-fixture-tool": "x", "passwd": "->/etc/passwd"})
			fixtures[url1] = archive
			_, err := run(sdk.CommandInstall, item(url1, digest))
			Expect(err).NotTo(HaveOccurred())
			Expect(os.ReadDir(destination)).To(HaveLen(1))
		})

		DescribeTable("refuses links that could reach outside", func(name, content, message string) {
			files := tree("v1")
			files[name] = content
			Expect(install(sdk.CommandInstall, url1, files)).To(MatchError(ContainSubstring(message)))
			if left, err := os.ReadDir(destination); err == nil {
				Expect(left).To(BeEmpty())
			}
		},
			Entry("absolute", "tool/evil", "->/etc/passwd", "does not point to"),
			Entry("above the archive", "tool/evil", "->../../../etc", "does not point to"),
			Entry("above extract_path", "tool/evil", "->../other", "does not point to"),
			Entry("above by way of a folder that isn't there", "tool/evil", "->missing/../../../etc", "does not point to"),
			Entry("above by way of another link", "tool/a/evil", "->../lib/current/../../..", "does not point to"),
			Entry("to itself", "tool/evil", "->evil", "does not point to"),
			Entry("member below a link", "tool/legal/evil", "x", "below the link member"),
			Entry("hard link", "tool/evil", "=>tool/bin/devex-fixture-tool", "hard link"),
			Entry("pipe", "tool/evil", "|", "hard link or device"),
		)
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

	It("upgrades an installed archive that sets latest on every upgrade", func() {
		archive, _ := buildArchive(map[string]string{"devex-fixture-tool": "#!/bin/sh\necho v1\n"})
		data, err := fs.ReadFile(os.DirFS(filepath.Dir(archive)), filepath.Base(archive))
		Expect(err).NotTo(HaveOccurred())
		signer, keyPath, fingerprint := newTestSigner("archive-signer")
		const sigPath = "/example/tool/releases/latest/download/tool.tar.gz.sig"
		server := serveSignaturePath(sigPath, signOpenPGPMessage(signer, data))

		const archiveURL = "https://github.com/example/tool/releases/latest/download/tool.tar.gz"
		fixtures[archiveURL] = archive
		it := item(archiveURL, "")
		it.Latest = true
		it.Verification = sdk.ArtifactVerification{
			Policy:        "required",
			SignatureURL:  server.URL + sigPath,
			PublicKeyPath: keyPath,
			Fingerprint:   fingerprint,
		}

		resp, err := run(sdk.CommandUpgrade, it)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))
		Expect(downloads).To(BeEmpty())

		_, err = run(sdk.CommandInstall, it)
		Expect(err).NotTo(HaveOccurred())
		downloads = nil

		resp, err = run(sdk.CommandUpgrade, it)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
		Expect(downloads).To(Equal([]string{archiveURL}))
	})
})
