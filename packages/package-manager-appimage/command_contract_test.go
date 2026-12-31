package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func appimageInstallReq(url, name string, opts map[string]any) sdk.Request {
	return sdktest.NewRequest(sdk.CommandInstall).
		Item(AppimageItem{PackagesItem: sdk.PackagesItem{ID: name, Options: opts}, URL: url, InstalledBinary: name}).
		Build()
}

func appimageSimpleReq(command string, names ...string) sdk.Request {
	b := sdktest.NewRequest(command)
	for _, n := range names {
		b.Item(sdk.PackagesItem{ID: n, Packages: []string{n}})
	}
	return b.Build()
}

type recordingLogger struct {
	sdk.Logger
	output bytes.Buffer
}

func (l *recordingLogger) Printf(format string, args ...any) { fmt.Fprintf(&l.output, format, args...) }

func (l *recordingLogger) Success(format string, args ...any) {
	fmt.Fprintf(&l.output, "Success: "+format+"\n", args...)
}

func (l *recordingLogger) Warning(format string, args ...any) {
	fmt.Fprintf(&l.output, "Warning: "+format+"\n", args...)
}

type recordingTransport struct {
	calls     []string
	body      string
	status    int
	getStatus int
	byURL     map[string]int
}

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.calls = append(r.calls, req.Method+" "+req.URL.String())
	status := r.status
	if override, ok := r.byURL[req.URL.String()]; ok {
		status = override
	}
	if req.Method == http.MethodGet && r.getStatus != 0 {
		status = r.getStatus
	}
	body := r.body
	if body == "" {
		body = "AppImage fixture"
	}
	return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d fixture", status), Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

var _ = Describe("AppImage operation contracts", func() {
	const url = "https://example.test/tool.AppImage"
	var plugin *AppimagePlugin
	var recorder *sdktest.Recorder
	var transport *recordingTransport
	var home string
	var logger *recordingLogger

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "AppImage")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin = NewAppimagePlugin()
		logger = &recordingLogger{Logger: sdk.NewDefaultLogger(true)}
		plugin.logger = logger
		home = os.Getenv("HOME")
		transport = &recordingTransport{status: http.StatusOK}
		previous := http.DefaultTransport
		http.DefaultTransport = transport
		DeferCleanup(func() { http.DefaultTransport = previous })
	})

	DescribeTable("rejects names before listing", func(ctx SpecContext, dryRun bool) {
		req := sdktest.NewRequest(sdk.CommandList).Item(sdk.PackagesItem{ID: "tool"}).DryRun(dryRun).Build()
		_, err := sdktest.RunProvider(ctx, plugin, req)
		Expect(err).To(MatchError(ContainSubstring("list takes no arguments")))
		Expect(recorder.Calls("AppImage")).To(BeEmpty())
		Expect(logger.output.String()).To(BeEmpty())
	}, Entry("execute", false), Entry("dry run", true))

	AfterEach(func() {
		Expect(recorder.Calls("AppImage")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	writeBinary := func(dir, name string, mode os.FileMode) string {
		path := filepath.Join(home, dir, name)
		Expect(os.MkdirAll(filepath.Dir(path), 0700)).To(Succeed())
		Expect(os.WriteFile(path, []byte("fixture"), mode)).To(Succeed())
		return path
	}

	// writeEntry writes the menu entry name.desktop for the AppImage program.
	writeEntry := func(name, program string) string {
		path := writeBinary(filepath.Join(".local", "share", "applications"), name+".desktop", 0644)
		content := "[Desktop Entry]\nExec=" + filepath.Join(home, "Applications", program) + " %U\n"
		Expect(os.WriteFile(path, []byte(content), 0600)).To(Succeed())
		return path
	}

	readFile := func(path string) string {
		GinkgoHelper()
		content, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
		Expect(err).NotTo(HaveOccurred())
		return string(content)
	}

	It("exposes protocol v2 manifest, refuses mismatched api_version, and supports schema/dry_run/describe/batch", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(Equal([]string{"appimage"}))
		// Each item keeps its own install scope, so installs stay per app.
		Expect(info.Capabilities).NotTo(ContainElement(sdk.CapabilityBatchInstall))
		Expect(info.Capabilities).To(ContainElement(sdk.CapabilityDownloadsArtifacts))
		Expect(info.Roles).To(Equal([]string{"desktop-apps"}))
		Expect(info.SupportsDescribe).To(BeTrue())

		badReq := sdktest.NewRequest(sdk.CommandIsInstalled).APIVersion(sdk.APIVersion + 1).Item(sdk.PackagesItem{ID: "tool", Packages: []string{"tool"}}).Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, badReq)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("API version"))

		schemaResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandSchema).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(schemaResp.Results).NotTo(BeEmpty())

		batchReq := sdktest.NewRequest(sdk.CommandInstall).
			Items(
				AppimageItem{URL: "https://example.test/a.AppImage", InstalledBinary: "app-a", CLI: true},
				AppimageItem{URL: "https://example.test/b.AppImage", InstalledBinary: "app-b"},
			).
			DryRun(true).
			Build()
		dryResp, err := sdktest.RunProvider(context.Background(), plugin, batchReq)
		Expect(err).NotTo(HaveOccurred())
		Expect(dryResp.Results).To(HaveLen(2))
		Expect(dryResp.Results[0].Item).To(Equal("app-a"))
		Expect(dryResp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(dryResp.Results[1].Item).To(Equal("app-b"))
		Expect(dryResp.Results[1].Status).To(Equal(sdk.StatusPlanned))

		typedReq := sdktest.NewRequest(sdk.CommandInstall).
			Item(map[string]any{"id": "install-nvim", "url": "https://example.test/nvim.AppImage", "installed_binary": "nvim"}).
			DryRun(true).
			Build()
		typedResp, err := sdktest.RunProvider(context.Background(), plugin, typedReq)
		Expect(err).NotTo(HaveOccurred())
		Expect(typedResp.Results).To(ConsistOf(HaveField("Item", "install-nvim")))

		desc, err := sdktest.DescribeProvider(context.Background(), plugin, batchReq)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(2))
		Expect(desc.Downloads).To(HaveLen(2))
		Expect(transport.calls).To(BeEmpty())

		// Real batch install of two typed items in one call.
		realReq := batchReq
		realReq.Options.DryRun = false
		realResp, err := sdktest.RunProvider(context.Background(), plugin, realReq)
		Expect(err).NotTo(HaveOccurred())
		Expect(realResp.Results).To(HaveLen(2))
		Expect(realResp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(realResp.Results[1].Status).To(Equal(sdk.StatusInstalled))
		Expect(filepath.Join(home, ".local", "bin", "app-a")).To(BeAnExistingFile())
		Expect(filepath.Join(home, "Applications", "app-b")).To(BeAnExistingFile())
	})

	It("installs an AppImage pinned by SHA256 from the artifact cache without URL probes or downloads", func() {
		cacheDir := GinkgoT().TempDir()
		DeferCleanup(sdk.SetArtifactDirsForTesting(cacheDir, GinkgoT().TempDir()))
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte("fixture")))
		Expect(os.WriteFile(filepath.Join(cacheDir, digest), []byte("fixture"), 0600)).To(Succeed())
		req := appimageInstallReq(url, "tool", map[string]any{"cli": true, "sha256": digest})
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(transport.calls).To(BeEmpty())
		Expect(os.ReadFile(filepath.Join(home, ".local", "bin", "tool"))).To(Equal([]byte("fixture")))
	})

	It("refuses an offline install it cannot serve from the cache", func() {
		req := appimageInstallReq(url, "tool", map[string]any{"cli": true, "sha256": fmt.Sprintf("%x", sha256.Sum256([]byte("expected")))})
		req.Options.Offline = true
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("offline artifact cache miss")))
		Expect(transport.calls).To(BeEmpty())
		_, err = os.Stat(filepath.Join(home, ".local", "bin", "tool"))
		Expect(os.IsNotExist(err)).To(BeTrue())
	})

	It("does not publish an AppImage whose signature cannot be verified", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).Item(AppimageItem{
			PackagesItem:    sdk.PackagesItem{ID: "tool"},
			URL:             url,
			InstalledBinary: "tool",
			Verification:    sdk.ArtifactVerification{SignatureURL: url + ".asc"},
		}).Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("verification failed")))
		_, err = os.Stat(filepath.Join(home, "Applications", "tool"))
		Expect(os.IsNotExist(err)).To(BeTrue())
	})

	It("upgrades a pinned AppImage only when the catalog pin changes", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte("AppImage fixture")))
		upgrade := func(itemURL, sha string) sdk.Result {
			req := sdktest.NewRequest(sdk.CommandUpgrade).Item(AppimageItem{
				PackagesItem:    sdk.PackagesItem{ID: "tool"},
				URL:             itemURL,
				InstalledBinary: "tool",
				Verification:    sdk.ArtifactVerification{SHA256: sha},
			}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			return resp.Results[0]
		}
		Expect(upgrade(url, digest).Status).To(Equal(sdk.StatusNotInstalled))

		_, err := sdktest.RunProvider(context.Background(), plugin, appimageInstallReq(url, "tool", map[string]any{"sha256": digest}))
		Expect(err).NotTo(HaveOccurred())
		calls := len(transport.calls)
		Expect(upgrade(url, digest).Status).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(transport.calls).To(HaveLen(calls))

		// Same bytes under a new URL: the cache serves them, but the pin moves.
		Expect(upgrade(url+"?v=2", digest).Status).To(Equal(sdk.StatusUpgraded))
		Expect(upgrade(url+"?v=2", digest).Status).To(Equal(sdk.StatusAlreadyInstalled))
	})

	It("upgrades an unpinned AppImage only when the URL serves a different file (#914)", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		upgrade := func() (sdk.Response, error) {
			return sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUpgrade).Item(AppimageItem{
				PackagesItem: sdk.PackagesItem{ID: "tool"}, URL: url, InstalledBinary: "tool",
			}).Build())
		}
		_, err := sdktest.RunProvider(context.Background(), plugin, appimageInstallReq(url, "tool", nil))
		Expect(err).NotTo(HaveOccurred())
		path := filepath.Join(home, "Applications", "tool")
		before, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())

		resp, err := upgrade()
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
		after, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.SameFile(before, after)).To(BeTrue(), "the installed file must not be replaced")

		transport.body = "a newer AppImage"
		resp, err = upgrade()
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
		Expect(os.ReadFile(path)).To(Equal([]byte("a newer AppImage")))

		transport.body, transport.getStatus = "", http.StatusInternalServerError
		_, err = upgrade()
		Expect(err).To(HaveOccurred())
		Expect(os.ReadFile(path)).To(Equal([]byte("a newer AppImage")), "a failed upgrade keeps the old version")
		if runtime.GOOS != "windows" {
			info, err := os.Stat(path)
			Expect(err).NotTo(HaveOccurred())
			Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o755)))
		}
		Expect(filepath.Glob(filepath.Join(home, "Applications", ".devex-appimage-*"))).To(BeEmpty())
	})

	It("does not publish a tampered download or replace an existing binary", func() {
		path := writeBinary("Applications", "tool", 0755)
		req := appimageInstallReq(url, "tool", map[string]any{
			"sha256": fmt.Sprintf("%x", sha256.Sum256([]byte("different"))),
		})
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
		content, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(content)).To(Equal("fixture"))
	})

	It("publishes an artifact with a matching digest", func() {
		req := appimageInstallReq(url, "tool", map[string]any{
			"sha256": fmt.Sprintf("%x", sha256.Sum256([]byte("AppImage fixture"))),
		})
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		content, err := os.ReadFile(filepath.Join(home, "Applications", "tool"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(content)).To(Equal("AppImage fixture"))
	})

	It("has a handler contract for every advertised command", func() {
		commands := plugin.Info().Commands
		advertised := make([]string, 0, len(commands))
		for _, c := range commands {
			advertised = append(advertised, c.Name)
		}
		Expect(advertised).To(ConsistOf(
			sdk.CommandEnsureInstalled,
			sdk.CommandInstall,
			sdk.CommandUninstall,
			sdk.CommandIsInstalled,
			sdk.CommandUpgrade,
			sdk.CommandList,
			"validate-url",
		))
	})

	for _, location := range []string{"gui", "cli"} {
		location := location
		It("installs in the user "+location+" location without confirmation", func() {
			testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
			_, err := sdktest.RunProvider(context.Background(), plugin, appimageInstallReq(url, "tool", map[string]any{location: true}))
			Expect(err).NotTo(HaveOccurred())
			dir := "Applications"
			if location == "cli" {
				dir = filepath.Join(".local", "bin")
			}
			binary := filepath.Join(home, dir, "tool")
			data, err := os.ReadFile(binary)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(Equal("AppImage fixture"))
			info, err := os.Stat(binary)
			Expect(err).NotTo(HaveOccurred())
			Expect(info.Mode().Perm()).To(Equal(os.FileMode(0755)))
			desktop := filepath.Join(home, ".local", "share", "applications", "tool.desktop")
			if location == "gui" {
				data, err = os.ReadFile(desktop)
				Expect(err).NotTo(HaveOccurred())
				Expect(string(data)).To(ContainSubstring("Exec=" + binary + "\n"))
			} else {
				_, err = os.Stat(desktop)
				Expect(os.IsNotExist(err)).To(BeTrue())
			}
			Expect(transport.calls).To(Equal([]string{"HEAD " + url, "GET " + url}))
		})
	}

	It("uses the GUI location by default", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, appimageInstallReq(url, "tool", nil))
		Expect(err).NotTo(HaveOccurred())
		_, err = os.Stat(filepath.Join(home, "Applications", "tool"))
		Expect(err).NotTo(HaveOccurred())
	})

	It("skips already installed executables without HTTP requests", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		writeBinary("Applications", "tool", 0755)
		resp, err := sdktest.RunProvider(context.Background(), plugin, appimageInstallReq(url, "tool", nil))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "tool", Status: sdk.StatusAlreadyInstalled}}))
		Expect(transport.calls).To(BeEmpty())
	})

	It("propagates URL accessibility failures during install", func() {
		transport.status = http.StatusNotFound
		_, err := sdktest.RunProvider(context.Background(), plugin, appimageInstallReq(url, "tool", nil))
		Expect(err).To(MatchError(ContainSubstring("URL returned status 404")))
		Expect(transport.calls).To(Equal([]string{"HEAD " + url}))
	})

	It("propagates download failures after successful URL validation", func() {
		transport.getStatus = http.StatusInternalServerError
		_, err := sdktest.RunProvider(context.Background(), plugin, appimageInstallReq(url, "tool", nil))
		Expect(err).To(MatchError(ContainSubstring("failed to download AppImage: bad status: 500")))
		Expect(transport.calls).To(Equal([]string{"HEAD " + url, "GET " + url}))
	})

	It("propagates file creation failures during install", func() {
		writeBinary(".", "Applications", 0600)
		_, err := sdktest.RunProvider(context.Background(), plugin, appimageInstallReq(url, "tool", nil))
		Expect(err).To(MatchError(ContainSubstring("failed to create installation directory")))
	})

	It("removes both installed locations and the desktop entry", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		paths := []string{writeBinary("Applications", "tool", 0755), writeBinary(filepath.Join(".local", "bin"), "tool", 0755), writeEntry("tool", "tool")}
		_, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandUninstall, "tool"))
		Expect(err).NotTo(HaveOccurred())
		for _, path := range paths {
			_, err := os.Stat(path)
			Expect(os.IsNotExist(err)).To(BeTrue())
		}
	})

	It("lists both user directories without modifying their contents", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		gui := writeBinary("Applications", "gui-tool", 0755)
		cli := writeBinary(filepath.Join(".local", "bin"), "cli-tool", 0755)
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandList).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(logger.output.String()).To(ContainSubstring("gui-tool"))
		Expect(logger.output.String()).To(ContainSubstring("cli-tool"))
		for _, path := range []string{gui, cli} {
			_, err := os.Stat(path)
			Expect(err).NotTo(HaveOccurred())
		}
	})

	It("validates URLs with HEAD requests only", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq("validate-url", url, url+"?version=2"))
		Expect(err).NotTo(HaveOccurred())
		Expect(transport.calls).To(Equal([]string{"HEAD " + url, "HEAD " + url + "?version=2"}))
	})

	It("propagates an inaccessible URL after one HEAD request", func() {
		transport.status = http.StatusForbidden
		_, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq("validate-url", url))
		Expect(err).To(MatchError(ContainSubstring("URL validation failed for " + url + ": URL returned status 403")))
		Expect(transport.calls).To(Equal([]string{"HEAD " + url}))
		Expect(logger.output.String()).To(ContainSubstring("❌ " + url + ": URL returned status 403"))
		Expect(logger.output.String()).NotTo(ContainSubstring("URL is accessible"))
	})

	for _, order := range []struct {
		name string
		urls []string
	}{
		{"an earlier", []string{url + "?bad", url}},
		{"a later", []string{url, url + "?bad"}},
	} {
		order := order
		It("checks every URL and fails when "+order.name+" URL is inaccessible", func() {
			transport.byURL = map[string]int{url + "?bad": http.StatusNotFound}
			_, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq("validate-url", order.urls...))
			Expect(err).To(MatchError(ContainSubstring("URL validation failed for " + url + "?bad: URL returned status 404")))
			Expect(err.Error()).NotTo(ContainSubstring("for " + url + ":"))
			Expect(transport.calls).To(Equal([]string{"HEAD " + order.urls[0], "HEAD " + order.urls[1]}))
			Expect(logger.output.String()).To(ContainSubstring("✅ " + url + ": URL is accessible"))
		})
	}

	It("reports every inaccessible URL", func() {
		transport.byURL = map[string]int{url + "?a": http.StatusNotFound, url + "?b": http.StatusForbidden}
		_, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq("validate-url", url+"?a", url+"?b"))
		Expect(err).To(MatchError(And(ContainSubstring(url+"?a: URL returned status 404"), ContainSubstring(url+"?b: URL returned status 403"))))
	})

	It("propagates an unreadable GUI directory while still listing CLI tools", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		guiDir := writeBinary(".", "Applications", 0600)
		writeBinary(filepath.Join(".local", "bin"), "cli-tool", 0755)
		_, err := plugin.ExecuteRequest(context.Background(), sdktest.NewRequest(sdk.CommandList).Build(), nil)
		Expect(err).To(MatchError(ContainSubstring("failed to list AppImages in " + guiDir + ": ")))
		Expect(errors.Is(err, syscall.ENOTDIR)).To(BeTrue())
		output := logger.output.String()
		Expect(output).To(ContainSubstring("GUI Applications (~/Applications):\n  (Error reading directory: "))
		Expect(output).To(ContainSubstring("CLI Tools (~/.local/bin):\n  cli-tool ("))
		Expect(strings.Count(output, "(Error reading directory:")).To(Equal(1))
	})

	It("propagates an unreadable CLI directory after listing GUI applications", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		writeBinary("Applications", "gui-tool", 0755)
		cliDir := writeBinary(".local", "bin", 0600)
		_, err := plugin.ExecuteRequest(context.Background(), sdktest.NewRequest(sdk.CommandList).Build(), nil)
		Expect(err).To(MatchError(ContainSubstring("failed to list AppImages in " + cliDir + ": ")))
		Expect(errors.Is(err, syscall.ENOTDIR)).To(BeTrue())
		Expect(logger.output.String()).To(ContainSubstring("GUI Applications (~/Applications):\n  gui-tool ("))
	})

	It("lists missing install directories as empty, not as an error", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandList).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Count(logger.output.String(), "(No AppImages found)")).To(Equal(2))
		Expect(logger.output.String()).NotTo(ContainSubstring("Error reading directory"))
	})

	nonEmptyDir := func(path string) {
		Expect(os.MkdirAll(path, 0755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(path, "child"), []byte("fixture"), 0600)).To(Succeed())
	}

	// lockDir keeps the files in dir from being removed.
	lockDir := func(dir string) {
		if os.Geteuid() == 0 {
			Skip("root can remove files from any directory")
		}
		info, err := os.Stat(dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Chmod(dir, 0o500)).To(Succeed())
		DeferCleanup(func() { Expect(os.Chmod(dir, info.Mode())).To(Succeed()) })
	}

	It("propagates a failed removal and leaves the AppImage in place", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		path := writeBinary("Applications", "tool", 0755)
		lockDir(filepath.Dir(path))
		_, err := plugin.ExecuteRequest(context.Background(), appimageSimpleReq(sdk.CommandUninstall, "tool"), nil)
		Expect(err).To(MatchError(ContainSubstring("failed to remove AppImage tool: remove " + path + ": ")))
		var pathErr *fs.PathError
		Expect(errors.As(err, &pathErr)).To(BeTrue())
		Expect(pathErr.Path).To(Equal(path))
		Expect(errors.Is(err, fs.ErrPermission)).To(BeTrue())
		Expect(logger.output.String()).To(ContainSubstring("Warning: Failed to remove from GUI location: remove " + path + ": "))
		Expect(logger.output.String()).NotTo(ContainSubstring("removed successfully"))
		Expect(path).To(BeAnExistingFile())
	})

	It("propagates a failed desktop entry removal after removing the binary", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		binary := writeBinary("Applications", "tool", 0755)
		desktop := writeEntry("tool", "tool")
		lockDir(filepath.Dir(desktop))
		_, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandUninstall, "tool"))
		Expect(err).To(MatchError(ContainSubstring("failed to remove AppImage tool: remove " + desktop + ": ")))
		Expect(logger.output.String()).To(ContainSubstring("Warning: Failed to remove desktop entry: remove " + desktop))
		_, statErr := os.Stat(binary)
		Expect(errors.Is(statErr, fs.ErrNotExist)).To(BeTrue())
	})

	for _, order := range [][]string{{"broken", "tool"}, {"tool", "broken"}} {
		order := order
		It(fmt.Sprintf("removes every requested AppImage and still fails for a partial failure (%s)", strings.Join(order, ", ")), func() {
			testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
			broken := writeBinary("Applications", "broken", 0755)
			lockDir(filepath.Dir(broken))
			tool := writeBinary(filepath.Join(".local", "bin"), "tool", 0755)
			_, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandUninstall, order...))
			Expect(err).To(MatchError(ContainSubstring("failed to remove AppImage broken: remove " + broken + ": ")))
			Expect(err.Error()).NotTo(ContainSubstring("AppImage tool"))
			_, statErr := os.Stat(tool)
			Expect(errors.Is(statErr, fs.ErrNotExist)).To(BeTrue())
			Expect(logger.output.String()).To(ContainSubstring("Success: AppImage tool removed successfully"))
			Expect(logger.output.String()).NotTo(ContainSubstring("AppImage broken removed successfully"))
			Expect(broken).To(BeAnExistingFile())
		})
	}

	It("propagates removal failures when the installation status cannot be read", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		if os.Geteuid() == 0 {
			Skip("root can traverse any directory")
		}
		apps := filepath.Join(home, "Applications")
		writeBinary("Applications", "tool", 0755)
		Expect(os.Chmod(apps, 0)).To(Succeed())
		DeferCleanup(func() { Expect(os.Chmod(apps, 0o755)).To(Succeed()) })

		_, err := plugin.ExecuteRequest(context.Background(), appimageSimpleReq(sdk.CommandUninstall, "tool"), nil)

		Expect(err).To(MatchError(ContainSubstring("failed to remove AppImage tool: remove " + filepath.Join(apps, "tool") + ": permission denied")))
		Expect(errors.Is(err, fs.ErrPermission)).To(BeTrue())
		Expect(logger.output.String()).To(ContainSubstring("Warning: Failed to check installation status: "))
	})

	It("removes an orphan desktop entry when neither executable exists", func() {
		desktop := writeEntry("tool", "tool")
		_, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandUninstall, "tool"))
		Expect(err).NotTo(HaveOccurred())
		Expect(desktop).NotTo(BeAnExistingFile())
		Expect(logger.output.String()).To(ContainSubstring("AppImage tool removed successfully"))
	})

	It("reports an orphan desktop entry removal failure", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		desktop := writeEntry("tool", "tool")
		lockDir(filepath.Dir(desktop))
		_, err := plugin.ExecuteRequest(context.Background(), appimageSimpleReq(sdk.CommandUninstall, "tool"), nil)
		Expect(errors.Is(err, fs.ErrPermission)).To(BeTrue())
		Expect(desktop).To(BeAnExistingFile())
	})

	It("reports an AppImage that isn't there as not installed, without changes (#1559)", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandUninstall, "tool"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "tool", Status: sdk.StatusNotInstalled}}))
		Expect(logger.output.String()).To(ContainSubstring("AppImage tool is not installed, checking desktop entry"))
	})

	It("answers each name of an uninstall once (#1559)", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		writeBinary("Applications", "present", 0755)
		writeEntry("entry", "entry")
		removed := func(name string) sdk.Result {
			return sdk.Result{Item: name, Status: sdk.StatusRemoved, Changes: []sdk.Change{{Kind: "appimage", Action: "removed", Name: name}}}
		}

		resp, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandUninstall, "absent", "present", "entry"))

		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "absent", Status: sdk.StatusNotInstalled}, removed("present"), removed("entry"),
		}))
	})

	It("forgets the pin of a removed AppImage, so a file put there by hand is not taken for it", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte("AppImage fixture")))
		install := appimageInstallReq(url, "tool", map[string]any{"cli": true, "sha256": digest})
		_, err := sdktest.RunProvider(context.Background(), plugin, install)
		Expect(err).NotTo(HaveOccurred())
		_, err = sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandUninstall, "tool"))
		Expect(err).NotTo(HaveOccurred())
		path := writeBinary(filepath.Join(".local", "bin"), "tool", 0755)

		resp, err := sdktest.RunProvider(context.Background(), plugin, install)

		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(readFile(path)).To(Equal("AppImage fixture"))
	})

	It("leaves another application's menu entry with the same name alone", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		entry := writeEntry("tool", "other")
		before := readFile(entry)
		_, err := sdktest.RunProvider(context.Background(), plugin, appimageInstallReq(url, "tool", nil))
		Expect(err).NotTo(HaveOccurred())
		Expect(readFile(entry)).To(Equal(before))
		Expect(logger.output.String()).To(ContainSubstring("belongs to another application"))

		_, err = sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandUninstall, "tool"))
		Expect(err).NotTo(HaveOccurred())
		Expect(readFile(entry)).To(Equal(before))
		resp, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandUninstall, "tool"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))
	})

	It("leaves an entry alone that starts the AppImage only from an extra action", func() {
		entry := writeEntry("tool", "other")
		content := readFile(entry) + "\n[Desktop Action Open]\nName=Open\nExec=" + filepath.Join(home, "Applications", "tool") + "\n"
		Expect(os.WriteFile(entry, []byte(content), 0o600)).To(Succeed())
		resp, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandUninstall, "tool"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))
		Expect(readFile(entry)).To(Equal(content))
	})

	It("replaces a linked menu entry and leaves the file behind the link alone", func() {
		entry := writeEntry("tool", "tool")
		target := filepath.Join(GinkgoT().TempDir(), "target")
		Expect(os.Rename(entry, target)).To(Succeed())
		before := readFile(target)
		testhost.Symlink(GinkgoT(), target, entry)

		Expect(plugin.createDesktopEntry("tool", filepath.Join(home, "Applications", "tool"))).To(Succeed())

		Expect(readFile(target)).To(Equal(before))
		Expect(readFile(entry)).To(ContainSubstring("Comment=AppImage application"))
		Expect(os.ReadDir(filepath.Dir(entry))).To(HaveLen(1), "no temporary file stays behind")
	})

	It("keeps a menu entry it cannot read, and says so", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		if os.Geteuid() == 0 {
			Skip("root can read every file")
		}
		entry := writeEntry("tool", "other")
		Expect(os.Chmod(entry, 0)).To(Succeed())
		_, err := plugin.ExecuteRequest(context.Background(), appimageSimpleReq(sdk.CommandUninstall, "tool"), nil)
		Expect(errors.Is(err, fs.ErrPermission)).To(BeTrue())
		Expect(entry).To(BeAnExistingFile())
	})

	It("keeps an empty folder with the AppImage's name when it removes the AppImage", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		dir := filepath.Join(home, "Applications", "tool")
		Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
		binary := writeBinary(filepath.Join(".local", "bin"), "tool", 0755)
		_, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandUninstall, "tool"))
		Expect(err).NotTo(HaveOccurred())
		Expect(binary).NotTo(BeAnExistingFile())
		Expect(dir).To(BeADirectory())
	})

	It("does not take a folder with the AppImage's name for the AppImage", func() {
		dir := filepath.Join(home, "Applications", "tool")
		nonEmptyDir(dir)
		resp, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandIsInstalled, "tool"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "tool", Status: sdk.StatusNotInstalled}}))

		_, err = sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandUninstall, "tool"))
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Join(dir, "child")).To(BeAnExistingFile())
	})

	It("puts the menu entry in XDG_DATA_HOME and removes it from there and from the default folder", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		data := GinkgoT().TempDir()
		GinkgoT().Setenv("XDG_DATA_HOME", data)
		old := writeEntry("tool", "tool")
		_, err := sdktest.RunProvider(context.Background(), plugin, appimageInstallReq(url, "tool", nil))
		Expect(err).NotTo(HaveOccurred())
		entry := filepath.Join(data, "applications", "tool.desktop")
		Expect(entry).To(BeAnExistingFile())

		_, err = sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandUninstall, "tool"))
		Expect(err).NotTo(HaveOccurred())
		Expect(entry).NotTo(BeAnExistingFile())
		Expect(old).NotTo(BeAnExistingFile())
	})

	DescribeTable("writes a program path the menu can start", func(path, want string) {
		Expect(plugin.createDesktopEntry("tool", path)).To(Succeed())
		entry := readFile(filepath.Join(home, ".local", "share", "applications", "tool.desktop"))
		Expect(strings.Split(entry, "\n")).To(ContainElement("Exec=" + want))
	},
		Entry("plain", "/home/a/Applications/tool", "/home/a/Applications/tool"),
		Entry("space", "/home/a b/Applications/tool", `"/home/a b/Applications/tool"`),
		Entry("percent", "/home/100%/tool", "/home/100%%/tool"),
		Entry("quote, dollar and backslash", `/home/a"$\/tool`, `"/home/a\\"\\$\\\\/tool"`),
	)

	for _, fixture := range []struct {
		name      string
		dir       string
		mode      os.FileMode
		installed bool
	}{
		{"GUI executable", "Applications", 0755, true},
		{"CLI executable", filepath.Join(".local", "bin"), 0755, true},
		{"non-executable", "Applications", 0644, false},
		{"absent", "", 0, false},
	} {
		fixture := fixture
		It("returns per-item is-installed result with exit 0 for "+fixture.name, func() {
			testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
			if fixture.dir != "" {
				writeBinary(fixture.dir, "tool", fixture.mode)
			}
			resp, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandIsInstalled, "tool"))
			Expect(err).NotTo(HaveOccurred())
			if fixture.installed {
				Expect(resp.Results).To(Equal([]sdk.Result{{Item: "tool", Status: sdk.StatusInstalled}}))
			} else {
				Expect(resp.Results).To(Equal([]sdk.Result{{Item: "tool", Status: sdk.StatusNotInstalled}}))
			}
		})
	}

	It("reports mixed batch results for is-installed", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		writeBinary("Applications", "present", 0755)
		resp, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandIsInstalled, "present", "absent"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.MissingItems()).To(Equal([]string{"absent"}))
		resPresent, ok := resp.ResultFor("present")
		Expect(ok).To(BeTrue())
		Expect(resPresent.Status).To(Equal(sdk.StatusInstalled))
	})

	It("returns a failed lookup as an error, not as absence", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		if os.Geteuid() == 0 {
			Skip("root can traverse any directory")
		}
		apps := filepath.Join(home, "Applications")
		Expect(os.MkdirAll(apps, 0o755)).To(Succeed())
		Expect(os.Chmod(apps, 0)).To(Succeed())
		DeferCleanup(func() { Expect(os.Chmod(apps, 0o755)).To(Succeed()) })

		_, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandIsInstalled, "tool"))
		Expect(err).To(MatchError(ContainSubstring("permission denied")))
	})

	It("reports installed when the other location confirms it despite a lookup error", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		if os.Geteuid() == 0 {
			Skip("root can traverse any directory")
		}
		apps := filepath.Join(home, "Applications")
		Expect(os.MkdirAll(apps, 0o755)).To(Succeed())
		writeBinary(filepath.Join(".local", "bin"), "tool", 0o755)
		Expect(os.Chmod(apps, 0)).To(Succeed())
		DeferCleanup(func() { Expect(os.Chmod(apps, 0o755)).To(Succeed()) })

		resp, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandIsInstalled, "tool"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "tool", Status: sdk.StatusInstalled}}))
	})

	It("rejects unknown commands", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("unknown").Build())
		Expect(err).To(MatchError(ContainSubstring("unknown command")))
	})

	for _, command := range []string{sdk.CommandEnsureInstalled, sdk.CommandInstall, sdk.CommandUninstall, sdk.CommandIsInstalled, sdk.CommandUpgrade, "validate-url"} {
		command := command
		It("rejects missing arguments for "+command, func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(command).Build())
			Expect(err).To(HaveOccurred())
			Expect(transport.calls).To(BeEmpty())
		})
	}

	It("requires both install arguments", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, appimageSimpleReq(sdk.CommandInstall, url))
		Expect(err).To(HaveOccurred())
		Expect(transport.calls).To(BeEmpty())
	})
})
