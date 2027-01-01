package main_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	main "github.com/jameswlane/devex/packages/package-manager-deb"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func debReq(command string, opts map[string]any, pkgs ...string) sdk.Request {
	b := sdktest.NewRequest(command)
	for _, pkg := range pkgs {
		b.Item(sdk.PackagesItem{ID: pkg, Packages: []string{pkg}, Options: opts})
	}
	return b.Build()
}

type operationContract struct {
	command    string
	executable string
	argv       []string
	elevated   bool
}

var _ = Describe("DEB command contracts", func() {
	var plugin *main.DebInstaller
	var recorder *sdktest.Recorder
	var file, target string
	var contracts []operationContract

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "dpkg", "dpkg-deb", "dpkg-query", "apt-get")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin = main.NewDebPlugin()
		file = filepath.Join(os.Getenv("HOME"), "test package.deb")
		target = filepath.Join(os.Getenv("HOME"), "extracted files")
		Expect(os.WriteFile(file, []byte("fixture; native parsing is faked"), 0600)).To(Succeed())
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}", "git"}, sdktest.Response{Stdout: "install ok installed\n"})
		recorder.Script("dpkg-deb", []string{"-W", "--showformat=${Package}\t${Version}\n", file}, sdktest.Response{Stdout: "absent-tool\t1\n"})
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}", "absent-tool"}, sdktest.Response{ExitCode: 1})
		contracts = []operationContract{
			{sdk.CommandEnsureInstalled, "dpkg", []string{"-i", file}, true},
			{sdk.CommandInstall, "dpkg", []string{"-i", file}, true},
			{sdk.CommandUninstall, "dpkg", []string{"-r", "git"}, true},
			{sdk.CommandUpgrade, "dpkg", []string{"-i", file}, true},
			{sdk.CommandList, "dpkg-query", []string{"-W"}, false},
			{"info", "dpkg-deb", []string{"-I", file}, false},
			{"list-files", "dpkg-deb", []string{"-c", file}, false},
			{"verify", "dpkg-deb", []string{"--info", file}, false},
			{sdk.CommandIsInstalled, "dpkg-query", []string{"-W", "-f=${Status}\t${Version}", "git"}, false},
			{"extract", "dpkg-deb", []string{"-x", file, target}, false},
		}
	})

	It("exposes protocol v2 manifest, refuses mismatched api_version, and supports schema/dry_run/describe", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(Equal([]string{"deb"}))
		// Each item keeps its own install scope, so installs stay per app.
		Expect(info.Capabilities).NotTo(ContainElement(sdk.CapabilityBatchInstall))
		Expect(info.Roles).To(Equal([]string{"system-packages"}))
		Expect(info.SupportsDescribe).To(BeTrue())

		badReq := sdktest.NewRequest(sdk.CommandIsInstalled).APIVersion(sdk.APIVersion + 1).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, badReq)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("API version"))

		schemaResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandSchema).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(schemaResp.Results).NotTo(BeEmpty())
		// An item without a url installs its packages or id, which may be URLs.
		var doc map[string]any
		Expect(json.Unmarshal(schemaResp.Results[0].Data, &doc)).To(Succeed())
		item := doc["properties"].(map[string]any)["item"].(map[string]any)["properties"].(map[string]any)
		for _, field := range []string{"url", "packages", "id"} {
			Expect(item[field]).To(HaveKeyWithValue("x-devex-source", "url"), field)
		}

		dryReq := sdktest.NewRequest(sdk.CommandInstall).
			Items(
				sdk.PackagesItem{ID: file, Packages: []string{file}},
				sdk.PackagesItem{ID: "https://example.test/tool.deb", Packages: []string{"https://example.test/tool.deb"}},
			).
			DryRun(true).
			Build()
		dryResp, err := sdktest.RunProvider(context.Background(), plugin, dryReq)
		Expect(err).NotTo(HaveOccurred())
		Expect(dryResp.Results).To(HaveLen(2))
		Expect(dryResp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(dryResp.Results[1].Status).To(Equal(sdk.StatusPlanned))

		desc, err := sdktest.DescribeProvider(context.Background(), plugin, dryReq)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(2))
		Expect(desc.Downloads).To(HaveLen(1))
		Expect(recorder.Calls("dpkg")).To(BeEmpty())
	})

	urlItem := func(command, url, digest string) sdk.Request {
		return sdktest.NewRequest(command).Item(main.DebItem{
			DownloadItemBase: sdk.DownloadItemBase{ID: "tool", Packages: []string{"tool"}},
			URL:              url,
			Verification:     sdk.ArtifactVerification{SHA256: digest},
		}).Build()
	}
	serve := func(body []byte) *int {
		count := 0
		previous := http.DefaultTransport
		http.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			count++
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/vnd.debian.binary-package"}}, Body: io.NopCloser(bytes.NewReader(body))}, nil
		})
		DeferCleanup(func() { http.DefaultTransport = previous })
		return &count
	}

	It("plans a batch mixing a pinned and an unpinned package, since verification is per item", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).Items(
			main.DebItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "pinned", Packages: []string{"pinned"}},
				URL:              "https://example.test/pinned.deb",
				Verification:     sdk.ArtifactVerification{SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("x")))},
			},
			main.DebItem{
				DownloadItemBase: sdk.DownloadItemBase{ID: "unpinned", Packages: []string{"unpinned"}},
				URL:              "https://example.test/unpinned.deb",
			},
		).DryRun(true).Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
	})

	It("installs a SHA256-pinned package from the artifact cache without downloading", func() {
		content, err := os.ReadFile(file)
		Expect(err).NotTo(HaveOccurred())
		digest := fmt.Sprintf("%x", sha256.Sum256(content))
		cacheDir := GinkgoT().TempDir()
		DeferCleanup(sdk.SetArtifactDirsForTesting(cacheDir, GinkgoT().TempDir()))
		Expect(os.WriteFile(filepath.Join(cacheDir, digest), content, 0o600)).To(Succeed())
		downloads := serve(nil)

		_, err = sdktest.RunProvider(context.Background(), plugin, urlItem(sdk.CommandInstall, "https://example.test/tool.deb", digest))
		Expect(err).NotTo(HaveOccurred())
		Expect(*downloads).To(BeZero())
		Expect(recorder.Calls("dpkg")).To(HaveLen(1))
	})

	It("rejects a downloaded package whose checksum does not match before native commands", func() {
		serve([]byte("tampered"))
		_, err := sdktest.RunProvider(context.Background(), plugin, urlItem(sdk.CommandInstall, "https://example.test/tool.deb", fmt.Sprintf("%x", sha256.Sum256([]byte("expected")))))
		Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
		Expect(recorder.Calls("dpkg")).To(BeEmpty())
		Expect(recorder.Calls("dpkg-deb")).To(BeEmpty())
	})

	It("rejects a package whose signature cannot be verified", func() {
		serve([]byte("package"))
		req := sdktest.NewRequest(sdk.CommandInstall).Item(main.DebItem{
			DownloadItemBase: sdk.DownloadItemBase{ID: "tool", Packages: []string{"tool"}},
			URL:              "https://example.test/tool.deb",
			Verification:     sdk.ArtifactVerification{SignatureURL: "https://example.test/tool.deb.asc"},
		}).Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("verification failed")))
		Expect(recorder.Calls("dpkg")).To(BeEmpty())
	})

	It("refuses an offline install it cannot serve from the cache", func() {
		downloads := serve(nil)
		req := urlItem(sdk.CommandInstall, "https://example.test/tool.deb", fmt.Sprintf("%x", sha256.Sum256([]byte("x"))))
		req.Options.Offline = true
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("offline artifact cache miss")))
		Expect(*downloads).To(BeZero())
	})

	It("does not install an absent package on upgrade, even when its URL is unpinned", func() {
		downloads := serve([]byte("package"))
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}", "tool"}, sdktest.Response{ExitCode: 1, Stderr: "dpkg-query: no packages found matching tool\n"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, urlItem(sdk.CommandUpgrade, "https://example.test/latest/tool.deb", ""))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))
		Expect(*downloads).To(BeZero())
		Expect(recorder.Calls("dpkg")).To(BeEmpty())
	})

	It("upgrades a pinned package only when the catalog pin changes", func() {
		v1, v2 := []byte("package v1"), []byte("package v2")
		d1, d2 := fmt.Sprintf("%x", sha256.Sum256(v1)), fmt.Sprintf("%x", sha256.Sum256(v2))
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}", "tool"}, sdktest.Response{Stdout: "install ok installed\n"})
		recorder.Fallback("dpkg-deb", sdktest.Response{Stdout: "tool\t2\n"})
		recorder.Fallback("dpkg-query", sdktest.Response{Stdout: "install ok installed\tamd64\t1\tno\n"})

		serve(v1)
		_, err := sdktest.RunProvider(context.Background(), plugin, urlItem(sdk.CommandInstall, "https://example.test/v1/tool.deb", d1))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("dpkg")).To(HaveLen(1))

		resp, err := sdktest.RunProvider(context.Background(), plugin, urlItem(sdk.CommandUpgrade, "https://example.test/v1/tool.deb", d1))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(recorder.Calls("dpkg")).To(HaveLen(1))

		serve(v2)
		resp, err = sdktest.RunProvider(context.Background(), plugin, urlItem(sdk.CommandUpgrade, "https://example.test/v2/tool.deb", d2))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
		Expect(recorder.Calls("dpkg")).To(HaveLen(2))
	})

	It("rejects tampered packages before native inspection or install", func() {
		req := debReq(sdk.CommandInstall, map[string]any{
			"sha256": fmt.Sprintf("%x", sha256.Sum256([]byte("different"))),
		}, file)
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
		Expect(recorder.Calls("dpkg")).To(BeEmpty())
		Expect(recorder.Calls("dpkg-deb")).To(BeEmpty())
	})

	It("installs a package only after its expected digest matches", func() {
		content, err := os.ReadFile(file)
		Expect(err).NotTo(HaveOccurred())
		req := debReq(sdk.CommandInstall, map[string]any{
			"sha256": fmt.Sprintf("%x", sha256.Sum256(content)),
		}, file)
		_, err = sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("dpkg")).To(HaveLen(1))
	})

	reqFor := func(command string) sdk.Request {
		switch command {
		case sdk.CommandUninstall, sdk.CommandIsInstalled:
			return debReq(command, nil, "git")
		case sdk.CommandList:
			return sdktest.NewRequest(command).Build()
		case "extract":
			return debReq(command, nil, file, target)
		default:
			return debReq(command, nil, file)
		}
	}

	assertCalls := func(c operationContract, failed bool) {
		expected := map[string][]sdktest.Call{}
		expected[c.executable] = []sdktest.Call{{Args: c.argv, ElevationRequested: c.elevated}}
		switch c.command {
		case sdk.CommandInstall, sdk.CommandEnsureInstalled, sdk.CommandUpgrade:
			expected["dpkg-deb"] = []sdktest.Call{{Args: []string{"-f", file, "Depends"}}}
			if c.command == sdk.CommandUpgrade {
				expected["dpkg-deb"] = append([]sdktest.Call{{Args: []string{"-W", "--showformat=${Package}\t${Version}\n", file}}}, expected["dpkg-deb"]...)
				expected["dpkg-query"] = []sdktest.Call{{Args: []string{"-W", "-f=${Status}\t${Version}", "absent-tool"}}}
			}
			if failed {
				expected["apt-get"] = []sdktest.Call{{Args: []string{"install", "-f", "-y"}, ElevationRequested: true}}
			}
		case sdk.CommandUninstall:
			expected["dpkg-query"] = []sdktest.Call{{Args: []string{"-W", "-f=${Status}\t${Version}", "git"}}}
		case "verify":
			if !failed {
				expected["dpkg-deb"] = append(expected["dpkg-deb"], sdktest.Call{Args: []string{"-f", file, "Depends"}})
			}
		}
		for _, exe := range []string{"dpkg", "dpkg-deb", "dpkg-query", "apt-get"} {
			Expect(recorder.Calls(exe)).To(Equal(expected[exe]), exe)
		}
	}

	It("has a handler contract for every advertised command", func() {
		commands := plugin.Info().Commands
		names, covered := make([]string, 0, len(commands)), make([]string, 0, len(contracts))
		for _, c := range commands {
			names = append(names, c.Name)
		}
		for _, c := range contracts {
			covered = append(covered, c.command)
		}
		Expect(covered).To(ConsistOf(names))
	})

	for i, command := range []string{sdk.CommandEnsureInstalled, sdk.CommandInstall, sdk.CommandUninstall, sdk.CommandUpgrade, sdk.CommandList, "info", "list-files", "verify", sdk.CommandIsInstalled, "extract"} {
		i, command := i, command
		It("routes "+command+" with exact argv and privilege scope", func() {
			c := contracts[i]
			_, err := sdktest.RunProvider(context.Background(), plugin, reqFor(command))
			Expect(err).NotTo(HaveOccurred())
			assertCalls(c, false)
		})
		It("returns native failures from "+command, func() {
			c := contracts[i]
			recorder.Script(c.executable, c.argv, sdktest.Response{ExitCode: 42, Stderr: "native failure\n"})
			var stdout, stderr bytes.Buffer
			resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, reqFor(command), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(42))
			Expect(resp.Err()).To(MatchError(ContainSubstring("exit status 42")))
			assertCalls(c, true)
		})
		if command == sdk.CommandIsInstalled {
			DescribeTable("distinguishes an installed package from residual dpkg state", func(status string, installed bool) {
				recorder.Script("dpkg-query", contracts[i].argv, sdktest.Response{Stdout: status + "\t1.2.3\n"})
				resp, err := sdktest.RunProvider(context.Background(), plugin, reqFor(command))
				Expect(err).NotTo(HaveOccurred())
				result := resp.Results[0]
				if installed {
					Expect(result.Status).To(Equal(sdk.StatusInstalled))
					Expect(result.Version).To(Equal("1.2.3"))
				} else {
					Expect(result.Status).To(Equal(sdk.StatusNotInstalled))
					Expect(result.Version).To(BeEmpty())
					Expect(result.Data).To(MatchJSON(`{"residual":true}`))
				}
			}, Entry("held", "hold ok installed", true), Entry("residual state", "deinstall ok config-files", false), Entry("partial", "install ok half-installed", false), Entry("reinstall required", "install reinstreq installed", false))
			It("reports dpkg-query's not-found exit status 1 as not_installed with exit 0", func() {
				c := contracts[i]
				recorder.Script(c.executable, c.argv, sdktest.Response{ExitCode: 1, Stderr: "dpkg-query: no packages found matching example\n"})
				resp, err := sdktest.RunProvider(context.Background(), plugin, reqFor(command))
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.MissingItems()).To(Equal([]string{"git"}))
			})
			It("doesn't report a missing .deb file name as not installed", func() {
				recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}", "tool.deb"}, sdktest.Response{ExitCode: 1, Stderr: "dpkg-query: no packages found matching tool.deb\n"})
				_, err := sdktest.RunProvider(context.Background(), plugin, debReq(command, nil, "tool.deb"))
				Expect(err).To(MatchError(ContainSubstring("cannot confirm whether tool.deb is installed")))
			})
		}
		if command != sdk.CommandList {
			It("rejects missing arguments for "+command, func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(command).Build())
				Expect(err).To(HaveOccurred())
				for _, exe := range []string{"dpkg", "dpkg-deb", "dpkg-query", "apt-get"} {
					Expect(recorder.Calls(exe)).To(BeEmpty())
				}
			})
		}
	}

	for _, command := range []string{"info", "list-files"} {
		command := command
		It("queries installed packages with "+command, func() {
			flag := "-s"
			if command == "list-files" {
				flag = "-L"
			}
			_, err := sdktest.RunProvider(context.Background(), plugin, debReq(command, nil, "git"))
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("dpkg")).To(Equal([]sdktest.Call{{Args: []string{flag, "git"}}}))
			Expect(recorder.Calls("dpkg-deb")).To(BeEmpty())
		})
	}

	Describe("dependency and operand regressions", func() {
		DescribeTable("rejects unexpected names before invoking dpkg", func(ctx SpecContext, command string, dryRun bool) {
			req := debReq(command, nil, file)
			message := "list takes no arguments"
			if command == "extract" {
				req = debReq(command, nil, file, target, "extra")
				message = "extract takes a package file and an optional target directory"
			}
			req.Options.DryRun = dryRun
			_, err := sdktest.RunProvider(ctx, plugin, req)
			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(recorder.Calls("dpkg-query")).To(BeEmpty())
			Expect(recorder.Calls("dpkg-deb")).To(BeEmpty())
			Expect(target).NotTo(BeADirectory())
		},
			Entry("list", sdk.CommandList, false),
			Entry("list dry run", sdk.CommandList, true),
			Entry("extract", "extract", false),
			Entry("extract dry run", "extract", true),
		)

		DescribeTable("rejects multiple extraction targets", func(ctx SpecContext, grouped bool, message string) {
			req := sdktest.NewRequest("extract").Item(sdk.PackagesItem{ID: file, Packages: []string{file, target, "extra"}})
			if !grouped {
				req = sdktest.NewRequest("extract").Item(sdk.PackagesItem{ID: file}).Item(sdk.PackagesItem{ID: "extra"}).Settings(main.DebSettings{TargetDir: target})
			}
			for _, dryRun := range []bool{false, true} {
				_, err := sdktest.RunProvider(ctx, plugin, req.DryRun(dryRun).Build())
				Expect(err).To(MatchError(ContainSubstring(message)))
				Expect(recorder.Calls("dpkg-deb")).To(BeEmpty())
				Expect(target).NotTo(BeADirectory())
			}
		},
			Entry("three arguments in one item", true, "extract takes a package file and an optional target directory"),
			Entry("positional and configured directory", false, "extract got a target directory as an argument and another from --target-dir or your config"),
		)

		It("extracts a single archive to the current directory", func(ctx SpecContext) {
			GinkgoT().Chdir(GinkgoT().TempDir())
			cwd, err := os.Getwd()
			Expect(err).NotTo(HaveOccurred())
			resp, err := sdktest.RunProvider(ctx, plugin, debReq("extract", nil, file))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: file, Status: sdk.StatusInstalled}}))
			Expect(recorder.Calls("dpkg-deb")).To(Equal([]sdktest.Call{{Args: []string{"-x", file, cwd}}}))
		})

		It("returns the archive and target IDs", func() {
			resp, err := sdktest.RunProvider(context.Background(), plugin, debReq("extract", nil, file, target))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(ConsistOf(HaveField("Item", file), HaveField("Item", target)))
		})
		It("satisfies missing dependencies without refreshing offline", func() {
			recorder.Script("dpkg-deb", []string{"-f", file, "Depends"}, sdktest.Response{Stdout: "libfoo"})
			recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
			req := debReq("install", nil, file)
			req.Options.Offline = true
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{{Args: []string{"satisfy", "-y", "--no-remove", "libfoo"}, ElevationRequested: true}}))
		})
		DescribeTable("checks installed instances locally", func(spec, instances string, compare int, missing bool) {
			recorder.Script("dpkg-deb", []string{"-f", file, "Depends"}, sdktest.Response{Stdout: spec})
			recorder.Script("dpkg-deb", []string{"-f", file, "Architecture"}, sdktest.Response{Stdout: "all\n"})
			recorder.Script("dpkg", []string{"--print-architecture"}, sdktest.Response{Stdout: "amd64\n"})
			recorder.Fallback("dpkg-query", sdktest.Response{Stdout: instances})
			recorder.Script("dpkg", []string{"--compare-versions", "1", "ge", "2"}, sdktest.Response{ExitCode: compare})
			_, err := sdktest.RunProvider(context.Background(), plugin, debReq("install", nil, file))
			Expect(err).NotTo(HaveOccurred())
			if missing {
				Expect(recorder.Calls("apt-get")).To(ContainElement(HaveField("Args", Equal([]string{"satisfy", "-y", "--no-remove", spec}))))
			} else {
				Expect(recorder.Calls("apt-get")).To(BeEmpty())
				Expect(recorder.Calls("dpkg")).To(ContainElement(HaveField("Args", Equal([]string{"--compare-versions", "3", "ge", "2"}))))
			}
		}, Entry("too old", "libfoo (>= 2)", "install ok installed\tamd64\t1\tsame\n", 1, true),
			Entry("wrong architecture", "libfoo", "install ok installed\tarm64\t3\tsame\n", 0, true),
			Entry("second matching instance", "libfoo (>= 2)", "install ok installed\tarm64\t1\tsame\ninstall ok installed\tamd64\t3\tsame\n", 1, false),
			Entry("foreign", "libfoo (>= 2)", "install ok installed\tarm64\t3\tforeign\n", 0, false),
			Entry("any allowed", "libfoo:any (>= 2)", "install ok installed\tarm64\t3\tallowed\n", 0, false),
			Entry("any not allowed", "libfoo:any", "install ok installed\tamd64\t3\tno\n", 0, true),
			Entry("all counts as native", "libfoo:amd64 (>= 2)", "install ok installed\tall\t3\tno\n", 0, false),
			Entry("all is not foreign", "libfoo:i386", "install ok installed\tall\t3\tno\n", 0, true),
			Entry("explicit mismatch", "libfoo:arm64", "install ok installed\tamd64\t3\tforeign\n", 0, true))
		DescribeTable("reports the whole missing spec", func(command, message string) {
			recorder.Script("dpkg-deb", []string{"-f", file, "Depends"}, sdktest.Response{Stdout: "libfoo (>= 2) | libbar"})
			recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, debReq(command, nil, file))
				Expect(err).NotTo(HaveOccurred())
			})
			Expect(output).To(ContainSubstring(message + "libfoo (>= 2) | libbar"))
		}, Entry("verification", "verify", "Missing dependencies: "), Entry("installation", "install", "Installing missing dependencies: ["))
		It("reports comparison failures during verification", func() {
			recorder.Script("dpkg-deb", []string{"-f", file, "Depends"}, sdktest.Response{Stdout: "libfoo (>= 2)"})
			recorder.Fallback("dpkg-query", sdktest.Response{Stdout: "install ok installed\tall\t1\tno\n"})
			recorder.Script("dpkg", []string{"--compare-versions", "1", "ge", "2"}, sdktest.Response{ExitCode: 2})
			resp, _ := sdktest.RunProvider(context.Background(), plugin, debReq("verify", nil, file))
			Expect(resp.Err()).To(MatchError(ContainSubstring("exit status 2")))
			Expect(recorder.Calls("apt-get")).To(BeEmpty())
		})
	})
	It("resolves missing dependency groups with non-interactive elevated apt-get satisfy", func() {
		recorder.Script("dpkg-deb", []string{"-f", file, "Depends"}, sdktest.Response{Stdout: "libexample (>= 1)\n"})
		_, err := sdktest.RunProvider(context.Background(), plugin, debReq(sdk.CommandInstall, nil, file))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("dpkg-query")).To(Equal([]sdktest.Call{{Args: []string{"-W", "-f=${Status}\t${Architecture}\t${Version}\t${Multi-Arch}\n", "libexample:*"}}}))
		Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
			{Args: []string{"update"}, ElevationRequested: true},
			{Args: []string{"satisfy", "-y", "--no-remove", "libexample (>= 1)"}, ElevationRequested: true},
		}))
		Expect(recorder.Calls("dpkg")).To(Equal([]sdktest.Call{{Args: []string{"-i", file}, ElevationRequested: true}}))
	})

	It("falls back to installing first alternatives by name when apt-get satisfy fails", func() {
		recorder.Script("dpkg-deb", []string{"-f", file, "Depends"}, sdktest.Response{Stdout: "libexample (>= 1) | libother, libexample (>= 2)\n"})
		recorder.Script("apt-get", []string{"satisfy", "-y", "--no-remove", "libexample (>= 1) | libother", "libexample (>= 2)"}, sdktest.Response{ExitCode: 100})
		recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
		_, err := sdktest.RunProvider(context.Background(), plugin, debReq(sdk.CommandInstall, nil, file))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
			{Args: []string{"update"}, ElevationRequested: true},
			{Args: []string{"satisfy", "-y", "--no-remove", "libexample (>= 1) | libother", "libexample (>= 2)"}, ElevationRequested: true},
			{Args: []string{"install", "-y", "--no-remove", "libexample"}, ElevationRequested: true},
		}))
	})

	It("satisfies plain groups and installs only the others by name", func() {
		recorder.Script("dpkg-deb", []string{"-f", file, "Depends"}, sdktest.Response{Stdout: "libexample [amd64], libgood\n"})
		recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
		_, err := sdktest.RunProvider(context.Background(), plugin, debReq(sdk.CommandInstall, nil, file))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
			{Args: []string{"update"}, ElevationRequested: true},
			{Args: []string{"satisfy", "-y", "--no-remove", "libgood"}, ElevationRequested: true},
			{Args: []string{"install", "-y", "--no-remove", "libexample"}, ElevationRequested: true},
		}))
	})

	Context("dependency alternatives", func() {
		DescribeTable("checks normalized alternatives and installs only missing groups",
			func(depends string, installed, queried, missing []string) {
				recorder.Script("dpkg-deb", []string{"-f", file, "Depends"}, sdktest.Response{Stdout: depends})
				recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
				for _, name := range installed {
					recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Architecture}\t${Version}\t${Multi-Arch}\n", name + ":*"}, sdktest.Response{Stdout: "install ok installed\tall\t2\tforeign\n"})
				}

				_, err := sdktest.RunProvider(context.Background(), plugin, debReq(sdk.CommandInstall, nil, file))
				Expect(err).NotTo(HaveOccurred())

				queries := slices.Grow([]sdktest.Call(nil), len(queried))
				for _, name := range queried {
					queries = append(queries, sdktest.Call{Args: []string{"-W", "-f=${Status}\t${Architecture}\t${Version}\t${Multi-Arch}\n", name + ":*"}})
				}
				Expect(recorder.Calls("dpkg-query")).To(Equal(queries))
				installs := recorder.Calls("apt-get")
				if len(missing) > 0 {
					Expect(installs).To(HaveLen(2))
					Expect(installs[0]).To(Equal(sdktest.Call{Args: []string{"update"}, ElevationRequested: true}))
					Expect(installs[1].ElevationRequested).To(BeTrue())
					Expect(installs[1].Args).To(HaveLen(3 + len(missing)))
					Expect(installs[1].Args[:3]).To(Equal([]string{"satisfy", "-y", "--no-remove"}))
					Expect(installs[1].Args[3:]).To(Equal(missing))
				} else {
					Expect(installs).To(BeEmpty())
				}
				Expect(recorder.Calls("dpkg-deb")).To(Equal([]sdktest.Call{{Args: []string{"-f", file, "Depends"}}}))
				expected := []sdktest.Call{{Args: []string{"-i", file}, ElevationRequested: true}}
				if depends == "a (>= 1) | b (<< 3)" {
					expected = append([]sdktest.Call{{Args: []string{"--compare-versions", "2", "lt", "3"}}}, expected...)
				}
				Expect(recorder.Calls("dpkg")).To(Equal(expected))
			},
			Entry("uses an installed second alternative", "a | b", []string{"b"}, []string{"a", "b"}, nil),
			Entry("hands apt the whole group when no alternative is installed", "a (>= 1) | b", nil, []string{"a", "b"}, []string{"a (>= 1) | b"}),
			Entry("normalizes version constraints on later alternatives", "a (>= 1) | b (<< 3)", []string{"b"}, []string{"a", "b"}, nil),
			Entry("stops at the first installed alternative", "a | b | c", []string{"a"}, []string{"a"}, nil),
			Entry("checks every alternative before selecting the first", "a|b|c", []string{"c"}, []string{"a", "b", "c"}, nil),
			Entry("checks comma-separated groups independently and trims whitespace", " a\t(>= 1) | b , c | d , e \n", []string{"b"}, []string{"a", "b", "c", "d", "e"}, []string{"c | d", "e"}),
			Entry("rewrites the obsolete < and > operators as Debian Policy defines them", "a (> 1.0), b (< 2)", nil, []string{"a", "b"}, []string{"a (>= 1.0)", "b (<= 2)"}),
			Entry("strips :any before querying and keeps it for apt", "python3:any", nil, []string{"python3"}, []string{"python3:any"}),
			Entry("does not accept Multi-Arch: foreign for :any", "python3:any", []string{"python3"}, []string{"python3"}, []string{"python3:any"}),
			Entry("strips :native and explicit architecture qualifiers before querying", "python3:native (>= 3) | python3:amd64", nil, []string{"python3", "python3"}, []string{"python3:native (>= 3) | python3:amd64"}),
			Entry("skips empty fields without issuing empty queries", " , | , \n", nil, nil, nil),
		)

		It("returns a failed alternative query instead of treating it as absence", func() {
			recorder.Script("dpkg-deb", []string{"-f", file, "Depends"}, sdktest.Response{Stdout: "a (>= 1) | b | c"})
			recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Architecture}\t${Version}\t${Multi-Arch}\n", "a:*"}, sdktest.Response{ExitCode: 1})
			recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Architecture}\t${Version}\t${Multi-Arch}\n", "b:*"}, sdktest.Response{ExitCode: 42})
			var stdout, stderr bytes.Buffer
			resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, debReq("verify", nil, file), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(42))
			Expect(resp.Err()).To(MatchError(ContainSubstring("failed to check dependencies for " + file + ": dpkg-query failed for b: exit status 42")))
			Expect(recorder.Calls("dpkg-query")).To(Equal([]sdktest.Call{
				{Args: []string{"-W", "-f=${Status}\t${Architecture}\t${Version}\t${Multi-Arch}\n", "a:*"}},
				{Args: []string{"-W", "-f=${Status}\t${Architecture}\t${Version}\t${Multi-Arch}\n", "b:*"}},
			}))
			Expect(recorder.Calls("apt-get")).To(BeEmpty())
			Expect(recorder.Calls("dpkg")).To(BeEmpty())
		})
	})

	queryGit := []string{"-W", "-f=${Status}\t${Version}", "git"}
	queryVim := []string{"-W", "-f=${Status}\t${Version}", "vim"}

	It("propagates installed-query failures instead of reporting absence", func() {
		recorder.Script("dpkg-query", queryGit, sdktest.Response{ExitCode: 42})
		var stdout, stderr bytes.Buffer
		resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, debReq(sdk.CommandIsInstalled, nil, "git"), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(exitCode).To(Equal(42))
		Expect(resp.Err()).To(MatchError(ContainSubstring("failed to check installation status of git: dpkg-query failed for git: exit status 42")))
	})

	It("propagates a later query failure after an earlier package is confirmed absent", func() {
		recorder.Script("dpkg-query", queryGit, sdktest.Response{ExitCode: 1})
		recorder.Script("dpkg-query", queryVim, sdktest.Response{ExitCode: 42})
		var stdout, stderr bytes.Buffer
		_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, debReq(sdk.CommandIsInstalled, nil, "git", "vim"), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(exitCode).To(Equal(42))
		Expect(recorder.Calls("dpkg-query")).To(Equal([]sdktest.Call{{Args: queryGit}, {Args: queryVim}}))
	})

	It("reports every confirmed-absent package as not_installed with exit 0", func() {
		recorder.Script("dpkg-query", queryGit, sdktest.Response{ExitCode: 1})
		recorder.Script("dpkg-query", queryVim, sdktest.Response{ExitCode: 1})
		resp, err := sdktest.RunProvider(context.Background(), plugin, debReq(sdk.CommandIsInstalled, nil, "git", "vim"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.MissingItems()).To(Equal([]string{"git", "vim"}))
	})

	It("does not skip removal as absent when the installed query fails", func() {
		recorder.Script("dpkg-query", queryGit, sdktest.Response{ExitCode: 42})
		var stdout, stderr bytes.Buffer
		resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, debReq(sdk.CommandUninstall, nil, "git"), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(exitCode).To(Equal(42))
		Expect(resp.Err()).To(MatchError(ContainSubstring("failed to check installation status of git: dpkg-query failed for git: exit status 42")))
		Expect(recorder.Calls("dpkg")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("stops at a later uninstall query failure after removing earlier packages", func() {
		recorder.Script("dpkg-query", queryVim, sdktest.Response{ExitCode: 42})
		var stdout, stderr bytes.Buffer
		resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, debReq(sdk.CommandUninstall, nil, "git", "vim"), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(exitCode).To(Equal(42))
		Expect(resp.Err()).To(MatchError(ContainSubstring("installation status of vim")))
		Expect(recorder.Calls("dpkg")).To(Equal([]sdktest.Call{{Args: []string{"-r", "git"}, ElevationRequested: true}}))
	})

	It("propagates a later dpkg -r failure with its exit status", func() {
		recorder.Script("dpkg-query", queryVim, sdktest.Response{Stdout: "install ok installed\n"})
		recorder.Script("dpkg", []string{"-r", "vim"}, sdktest.Response{ExitCode: 42})
		var stdout, stderr bytes.Buffer
		resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, debReq(sdk.CommandUninstall, nil, "git", "vim"), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(exitCode).To(Equal(42))
		Expect(resp.Err()).To(MatchError(ContainSubstring("failed to remove package vim: exit status 42")))
		Expect(recorder.Calls("dpkg")).To(Equal([]sdktest.Call{{Args: []string{"-r", "git"}, ElevationRequested: true}, {Args: []string{"-r", "vim"}, ElevationRequested: true}}))
	})

	It("validates every package name before removing any", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, debReq(sdk.CommandUninstall, nil, "git", "bad;name"))
		Expect(err).To(MatchError(ContainSubstring("invalid package name 'bad;name'")))
		for _, exe := range []string{"dpkg", "dpkg-query", "sudo"} {
			Expect(recorder.Calls(exe)).To(BeEmpty(), exe)
		}
	})

	for _, query := range []struct{ command, flag string }{{"info", "-s"}, {"list-files", "-L"}} {
		query := query
		It("distinguishes an absent installed package from a failed query for "+query.command, func() {
			recorder.Script("dpkg", []string{query.flag, "git"}, sdktest.Response{ExitCode: 1})
			var stdout, stderr bytes.Buffer
			resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, debReq(query.command, nil, "git"), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(1))
			Expect(resp.Err()).To(MatchError(ContainSubstring("package git not found (neither as file nor installed package): exit status 1")))

			recorder.Reset()
			recorder.Script("dpkg", []string{query.flag, "git"}, sdktest.Response{ExitCode: 42})
			resp, exitCode, err = sdktest.RunProviderWithIO(context.Background(), plugin, debReq(query.command, nil, "git"), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(42))
			Expect(resp.Err()).To(MatchError(ContainSubstring("failed to query installed package git: exit status 42")))
		})
	}

	Context("installation recovery policy", func() {
		depends := func() []string { return []string{"-f", file, "Depends"} }
		queryLib := []string{"-W", "-f=${Status}\t${Architecture}\t${Version}\t${Multi-Arch}\n", "libexample:*"}

		It("warns about a failed dependency query and lets dpkg -i decide", func() {
			recorder.Script("dpkg-deb", depends(), sdktest.Response{Stdout: "libexample (>= 1)\n"})
			recorder.Script("dpkg-query", queryLib, sdktest.Response{ExitCode: 42})
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, debReq(sdk.CommandInstall, nil, file))
				Expect(err).NotTo(HaveOccurred())
			})
			Expect(output).To(ContainSubstring("Failed to check dependencies for " + file + ": dpkg-query failed for libexample: exit status 42"))
			Expect(recorder.Calls("apt-get")).To(BeEmpty())
			Expect(recorder.Calls("dpkg")).To(Equal([]sdktest.Call{{Args: []string{"-i", file}, ElevationRequested: true}}))
		})

		It("returns the unrecovered dpkg -i failure after a failed dependency query", func() {
			recorder.Script("dpkg-deb", depends(), sdktest.Response{Stdout: "libexample\n"})
			recorder.Script("dpkg-query", queryLib, sdktest.Response{ExitCode: 42})
			recorder.Script("dpkg", []string{"-i", file}, sdktest.Response{ExitCode: 1})
			var stdout, stderr bytes.Buffer
			resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, debReq(sdk.CommandInstall, nil, file), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(1))
			Expect(resp.Err()).To(MatchError(ContainSubstring("failed to install " + file + ": exit status 1")))
			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{{Args: []string{"install", "-f", "-y"}, ElevationRequested: true}}))
		})

		It("continues after failed dependency installation and succeeds when dpkg -i does", func() {
			recorder.Script("dpkg-deb", depends(), sdktest.Response{Stdout: "libexample\n"})
			recorder.Script("dpkg-query", queryLib, sdktest.Response{ExitCode: 1})
			recorder.Script("apt-get", []string{"update"}, sdktest.Response{ExitCode: 100})
			recorder.Script("apt-get", []string{"satisfy", "-y", "--no-remove", "libexample"}, sdktest.Response{ExitCode: 100})
			recorder.Script("apt-get", []string{"install", "-y", "--no-remove", "libexample"}, sdktest.Response{ExitCode: 100})
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, debReq(sdk.CommandInstall, nil, file))
				Expect(err).NotTo(HaveOccurred())
			})
			Expect(output).To(ContainSubstring("Failed to update package lists: exit status 100"))
			Expect(output).To(ContainSubstring("Failed to install some dependencies (continuing; dpkg -i reports any that remain unmet): failed to install dependencies: exit status 100"))
			Expect(recorder.Calls("dpkg")).To(Equal([]sdktest.Call{{Args: []string{"-i", file}, ElevationRequested: true}}))
		})

		It("returns dpkg -i failure after failed dependency installation", func() {
			recorder.Script("dpkg-deb", depends(), sdktest.Response{Stdout: "libexample\n"})
			recorder.Script("dpkg-query", queryLib, sdktest.Response{ExitCode: 1})
			recorder.Script("apt-get", []string{"satisfy", "-y", "--no-remove", "libexample"}, sdktest.Response{ExitCode: 100})
			recorder.Script("apt-get", []string{"install", "-y", "--no-remove", "libexample"}, sdktest.Response{ExitCode: 100})
			recorder.Script("dpkg", []string{"-i", file}, sdktest.Response{ExitCode: 1})
			_, err := sdktest.RunProvider(context.Background(), plugin, debReq(sdk.CommandInstall, nil, file))
			Expect(err).To(MatchError(ContainSubstring("failed to install " + file + ": exit status 1")))
			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
				{Args: []string{"update"}, ElevationRequested: true},
				{Args: []string{"satisfy", "-y", "--no-remove", "libexample"}, ElevationRequested: true},
				{Args: []string{"install", "-y", "--no-remove", "libexample"}, ElevationRequested: true},
				{Args: []string{"install", "-f", "-y"}, ElevationRequested: true},
			}))
		})

		It("returns the dpkg -i failure even when the apt-get -f repair succeeds", func() {
			recorder.Script("dpkg", []string{"-i", file}, sdktest.Response{ExitCode: 1})
			_, err := sdktest.RunProvider(context.Background(), plugin, debReq(sdk.CommandInstall, nil, file))
			Expect(err).To(MatchError(ContainSubstring("failed to install " + file + ": exit status 1")))
			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{{Args: []string{"install", "-f", "-y"}, ElevationRequested: true}}))
		})

		It("returns both the install and repair failures when the repair also fails", func() {
			recorder.Script("dpkg", []string{"-i", file}, sdktest.Response{ExitCode: 1})
			recorder.Script("apt-get", []string{"install", "-f", "-y"}, sdktest.Response{ExitCode: 100})
			var stdout, stderr bytes.Buffer
			resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, debReq(sdk.CommandInstall, nil, file), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(1))
			Expect(resp.Err()).To(MatchError(ContainSubstring("failed to install " + file + ": exit status 1\ndependency repair with apt-get install -f failed: exit status 100")))
		})

		It("stops at a later package failure without reporting success", func() {
			second := filepath.Join(os.Getenv("HOME"), "second.deb")
			Expect(os.WriteFile(second, []byte("fixture"), 0600)).To(Succeed())
			recorder.Script("dpkg", []string{"-i", second}, sdktest.Response{ExitCode: 1})
			_, err := sdktest.RunProvider(context.Background(), plugin, debReq(sdk.CommandInstall, nil, file, second))
			Expect(err).To(MatchError(ContainSubstring("failed to install " + second + ": exit status 1")))
			Expect(recorder.Calls("dpkg")).To(Equal([]sdktest.Call{{Args: []string{"-i", file}, ElevationRequested: true}, {Args: []string{"-i", second}, ElevationRequested: true}}))
		})

		It("removes a downloaded package when installation fails", func() {
			tmp := GinkgoT().TempDir()
			GinkgoT().Setenv("TMPDIR", tmp)
			GinkgoT().Setenv("TMP", tmp) // Windows
			previous := http.DefaultTransport
			http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{}, Body: io.NopCloser(strings.NewReader("deb fixture")), Request: req}, nil
			})
			DeferCleanup(func() { http.DefaultTransport = previous })
			recorder.Fallback("dpkg", sdktest.Response{ExitCode: 1})
			_, err := plugin.ExecuteRequest(context.Background(), debReq(sdk.CommandInstall, nil, "https://example.test/tool.deb"), nil)
			Expect(err).To(MatchError(ContainSubstring("exit status 1")))
			calls := recorder.Calls("dpkg")
			Expect(calls).To(HaveLen(1))
			Expect(filepath.Dir(calls[0].Args[1])).To(Equal(tmp))
			entries, readErr := os.ReadDir(tmp)
			Expect(readErr).NotTo(HaveOccurred())
			Expect(entries).To(BeEmpty())
		})
	})

	It("fails verification when the dependency query fails", func() {
		recorder.Script("dpkg-deb", []string{"-f", file, "Depends"}, sdktest.Response{Stdout: "libexample\n"})
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Architecture}\t${Version}\t${Multi-Arch}\n", "libexample:*"}, sdktest.Response{ExitCode: 42})
		var stdout, stderr bytes.Buffer
		resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, debReq("verify", nil, file), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(exitCode).To(Equal(42))
		Expect(resp.Err()).To(MatchError(ContainSubstring("failed to check dependencies for " + file + ": dpkg-query failed for libexample: exit status 42")))
	})

	It("fails verification when the Depends field cannot be read", func() {
		recorder.Script("dpkg-deb", []string{"-f", file, "Depends"}, sdktest.Response{ExitCode: 2})
		var stdout, stderr bytes.Buffer
		resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, debReq("verify", nil, file), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(exitCode).To(Equal(2))
		Expect(resp.Err()).To(MatchError(ContainSubstring("failed to check dependencies for " + file + ": read Depends field: exit status 2")))
	})

	It("reports missing dependencies during verification without failing it", func() {
		recorder.Script("dpkg-deb", []string{"-f", file, "Depends"}, sdktest.Response{Stdout: "libexample\n"})
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Architecture}\t${Version}\t${Multi-Arch}\n", "libexample:*"}, sdktest.Response{ExitCode: 1})
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, debReq("verify", nil, file))
			Expect(err).NotTo(HaveOccurred())
		})
		Expect(output).To(ContainSubstring("Missing dependencies: libexample"))
	})

	It("removes a partial download and keeps the download error", func() {
		tmp := GinkgoT().TempDir()
		GinkgoT().Setenv("TMPDIR", tmp)
		GinkgoT().Setenv("TMP", tmp) // Windows
		cause := errors.New("fixture network failure")
		previous := http.DefaultTransport
		DeferCleanup(func() { http.DefaultTransport = previous })
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			entries, err := os.ReadDir(tmp)
			Expect(err).NotTo(HaveOccurred())
			Expect(entries).To(HaveLen(1))
			return nil, cause
		})
		_, err := plugin.ExecuteRequest(context.Background(), debReq(sdk.CommandInstall, nil, "https://example.test/tool.deb"), nil)
		Expect(errors.Is(err, cause)).To(BeTrue())
		Expect(os.ReadDir(tmp)).To(BeEmpty())
	})

	It("skips absent packages without requesting elevation", func() {
		recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}", "git"}, sdktest.Response{ExitCode: 1})
		resp, err := sdktest.RunProvider(context.Background(), plugin, debReq(sdk.CommandUninstall, nil, "git"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "git", Status: sdk.StatusNotInstalled}}))
		Expect(recorder.Calls("dpkg")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("rejects unknown commands without native calls", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("unknown").Build())
		Expect(err).To(MatchError(ContainSubstring("unknown command")))
		for _, exe := range []string{"dpkg", "dpkg-deb", "dpkg-query", "apt-get"} {
			Expect(recorder.Calls(exe)).To(BeEmpty(), fmt.Sprint(exe))
		}
	})

	It("keeps accepting .deb URLs that redirect to opaque octet-stream storage URLs (GitHub releases)", func() {
		previous := http.DefaultTransport
		DeferCleanup(func() { http.DefaultTransport = previous })
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, ".deb") {
				return &http.Response{
					StatusCode: http.StatusFound,
					Status:     "302 Found",
					Header:     http.Header{"Location": {"https://release-assets.githubusercontent.com/github-production-release-asset/1/abc?sp=r"}},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    req,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Header:     http.Header{"Content-Type": {"application/octet-stream"}},
				Body:       io.NopCloser(strings.NewReader("deb fixture")),
				Request:    req,
			}, nil
		})

		_, err := sdktest.RunProvider(context.Background(), plugin, debReq(sdk.CommandInstall, nil, "https://github.com/fastfetch-cli/fastfetch/releases/latest/download/fastfetch-linux-amd64.deb"))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("dpkg")).To(HaveLen(1))
	})

	It("accepts redirecting ?format=deb download URLs that resolve to a .deb file", func() {
		previous := http.DefaultTransport
		DeferCleanup(func() { http.DefaultTransport = previous })
		var requested []string
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			requested = append(requested, req.URL.String())
			if req.URL.Path == "/download/latest/linux/x64" {
				return &http.Response{
					StatusCode: http.StatusFound,
					Status:     "302 Found",
					Header:     http.Header{"Location": {"https://installers.lmstudio.ai/linux/x64/0.4.29-2/LM-Studio-0.4.29-2-x64.deb"}},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    req,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Header:     http.Header{"Content-Type": {"application/vnd.debian.binary-package"}},
				Body:       io.NopCloser(strings.NewReader("deb fixture")),
				Request:    req,
			}, nil
		})

		_, err := sdktest.RunProvider(context.Background(), plugin, debReq(sdk.CommandInstall, nil, "https://lmstudio.ai/download/latest/linux/x64?format=deb"))
		Expect(err).NotTo(HaveOccurred())
		Expect(requested).To(Equal([]string{
			"https://lmstudio.ai/download/latest/linux/x64?format=deb",
			"https://installers.lmstudio.ai/linux/x64/0.4.29-2/LM-Studio-0.4.29-2-x64.deb",
		}))
		Expect(recorder.Calls("dpkg")).To(HaveLen(1))
	})

	It("rejects redirecting ?format=deb URLs that redirect to localhost", func() {
		previous := http.DefaultTransport
		DeferCleanup(func() { http.DefaultTransport = previous })
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Status:     "302 Found",
				Header:     http.Header{"Location": {"https://127.0.0.1/evil.deb"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		})

		_, err := sdktest.RunProvider(context.Background(), plugin, debReq(sdk.CommandInstall, nil, "https://lmstudio.ai/download/latest/linux/x64?format=deb"))
		Expect(err).To(MatchError(ContainSubstring("localhost")))
		Expect(recorder.Calls("dpkg")).To(BeEmpty())
	})

	It("rejects redirecting ?format=deb URLs that downgrade from https to http", func() {
		previous := http.DefaultTransport
		DeferCleanup(func() { http.DefaultTransport = previous })
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Status:     "302 Found",
				Header:     http.Header{"Location": {"http://installers.lmstudio.ai/linux/x64/lm-studio.deb"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		})

		_, err := sdktest.RunProvider(context.Background(), plugin, debReq(sdk.CommandInstall, nil, "https://lmstudio.ai/download/latest/linux/x64?format=deb"))
		Expect(err).To(MatchError(ContainSubstring("downgrade")))
		Expect(recorder.Calls("dpkg")).To(BeEmpty())
	})

	It("rejects redirecting ?format=deb URLs that redirect to link-local metadata IPs", func() {
		previous := http.DefaultTransport
		DeferCleanup(func() { http.DefaultTransport = previous })
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Status:     "302 Found",
				Header:     http.Header{"Location": {"https://169.254.169.254/latest/meta-data/evil.deb"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		})

		_, err := sdktest.RunProvider(context.Background(), plugin, debReq(sdk.CommandInstall, nil, "https://lmstudio.ai/download/latest/linux/x64?format=deb"))
		Expect(err).To(MatchError(ContainSubstring("private IP")))
		Expect(recorder.Calls("dpkg")).To(BeEmpty())
	})

	It("rejects redirecting ?format=deb URLs that resolve to a non-.deb artifact", func() {
		previous := http.DefaultTransport
		DeferCleanup(func() { http.DefaultTransport = previous })
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/download/latest/linux/x64" {
				return &http.Response{
					StatusCode: http.StatusFound,
					Status:     "302 Found",
					Header:     http.Header{"Location": {"https://installers.lmstudio.ai/linux/x64/not-a-package.bin"}},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    req,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Header:     http.Header{"Content-Type": {"application/octet-stream"}},
				Body:       io.NopCloser(strings.NewReader("not a deb")),
				Request:    req,
			}, nil
		})

		_, err := sdktest.RunProvider(context.Background(), plugin, debReq(sdk.CommandInstall, nil, "https://lmstudio.ai/download/latest/linux/x64?format=deb"))
		Expect(err).To(MatchError(ContainSubstring("does not point to a .deb package")))
		Expect(recorder.Calls("dpkg")).To(BeEmpty())
	})
})

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
