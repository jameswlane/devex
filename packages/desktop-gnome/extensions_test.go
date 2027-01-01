package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Declared extensions", func() {
	var recorder *sdktest.Recorder
	var plugin *GNOMEPlugin
	var declaration, archive string
	var bundle []byte
	makeZip := func(metadata string, extra string) []byte {
		var buffer bytes.Buffer
		writer := zip.NewWriter(&buffer)
		file, err := writer.Create("metadata.json")
		Expect(err).NotTo(HaveOccurred())
		_, err = file.Write([]byte(metadata))
		Expect(err).NotTo(HaveOccurred())
		if extra != "" {
			_, err = writer.Create(extra)
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(writer.Close()).To(Succeed())
		return buffer.Bytes()
	}
	// The user cache directory differs per platform, e.g. ~/Library/Caches on macOS.
	extensionCache := func() string {
		cache, err := os.UserCacheDir()
		Expect(err).NotTo(HaveOccurred())
		return filepath.Join(cache, "devex", "gnome-extensions")
	}
	write := func(local bool) {
		spec := extensionSpec{UUID: "test@example.org", Settings: []extensionSetting{{Schema: "org.example.test", Key: "enabled", Value: "true"}}}
		if local {
			spec.Archive = "extension.zip"
		}
		data, err := json.Marshal(extensionDeclaration{ShellVersion: "48.2", Extensions: []extensionSpec{spec}})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(declaration, data, 0o600)).To(Succeed())
		Expect(os.WriteFile(archive, bundle, 0o600)).To(Succeed())
	}
	preview := func() string {
		req := sdktest.NewRequest("describe").
			Item(GNOMEItem{ID: "install-extensions"}).
			Settings(map[string]any{"extensions": declaration}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		return fmt.Sprintf("%x", sha256.Sum256(resp.Results[0].Data))
	}
	run := func(hash string) error {
		req := sdktest.NewRequest("install-extensions").
			Settings(map[string]any{"extensions": declaration, "expected_plan": hash}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		return err
	}
	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "gdbus", "gnome-extensions", "gsettings")
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "GNOME")
		GinkgoT().Setenv("XDG_CACHE_HOME", GinkgoT().TempDir())
		declaration = filepath.Join(GinkgoT().TempDir(), "extensions.json")
		archive = filepath.Join(filepath.Dir(declaration), "extension.zip")
		bundle = makeZip(`{"uuid":"test@example.org","shell-version":["48"]}`, "")
		plugin = NewGNOMEPlugin()
		plugin.extensions.Fetch = func(context.Context, string) ([]byte, error) { Fail("unexpected network access"); return nil, nil }
		recorder.Script("gdbus", []string{"call", "--session", "--dest", "org.gnome.Shell", "--object-path", "/org/gnome/Shell", "--method", "org.freedesktop.DBus.Properties.Get", "org.gnome.Shell", "ShellVersion"}, sdktest.Response{Stdout: "(<'48.2'>,)\n"})
		write(true)
	})
	It("serves the hashable plan when devex plugin run names install-extensions as the describe target", func() {
		req := sdktest.NewRequest("describe").
			TargetCommand("install-extensions").
			Settings(map[string]any{"extensions": declaration}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		var commands [][]string
		Expect(json.Unmarshal(resp.Results[0].Data, &commands)).To(Succeed())
		Expect(run(fmt.Sprintf("%x", sha256.Sum256(resp.Results[0].Data)))).To(Succeed())
	})
	It("keeps the structured preview for a dry-run describe of install-extensions", func() {
		req := sdktest.NewRequest("describe").
			TargetCommand("install-extensions").
			Settings(map[string]any{"extensions": declaration}).
			Build()
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Command).To(Equal("install-extensions"))
		Expect(desc.Actions).NotTo(BeEmpty())
	})
	DescribeTable("says what a request downloads without downloading it (#1540)", func(local bool, req func() *sdktest.RequestBuilder) {
		write(local)
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, req().Settings(map[string]any{"extensions": declaration}).Build())
		Expect(err).NotTo(HaveOccurred())
		if local {
			Expect(desc.Downloads).To(BeEmpty())
			return
		}
		Expect(desc.Downloads).To(Equal([]sdk.PlannedDownload{
			{URL: "https://extensions.gnome.org/extension-info/?shell_version=48.2&uuid=test%40example.org"},
			{URL: "https://extensions.gnome.org/download-extension/test@example.org.shell-extension.zip"},
		}))
	},
		Entry("installing from the site", false, func() *sdktest.RequestBuilder { return sdktest.NewRequest("install-extensions") }),
		Entry("installing a local archive", true, func() *sdktest.RequestBuilder { return sdktest.NewRequest("install-extensions") }),
		Entry("the raw plan of a site extension", false, func() *sdktest.RequestBuilder {
			return sdktest.NewRequest("describe").TargetCommand("describe").Item(GNOMEItem{ID: "install-extensions"})
		}),
		Entry("the raw plan of a local archive", true, func() *sdktest.RequestBuilder {
			return sdktest.NewRequest("describe").TargetCommand("describe").Item(GNOMEItem{ID: "install-extensions"})
		}),
	)
	It("lists the commands whose downloads only describe can tell", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandSchema).Build())
		Expect(err).NotTo(HaveOccurred())
		var doc sdk.ConfigSchema
		Expect(json.Unmarshal(resp.Results[0].Data, &doc)).To(Succeed())
		Expect(doc.Properties.Item).To(HaveKeyWithValue(sdk.AnnotationDescribedSources, ConsistOf("install-extensions", "describe")))

		// setup asks for the plan of configure, which downloads nothing.
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest("describe").TargetCommand("describe").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.AlreadySatisfied).To(BeTrue())
	})
	It("previews without tools, session, cache writes, or network and executes exactly the native argv", func() {
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "")
		req := sdktest.NewRequest("describe").
			Item(GNOMEItem{ID: "install-extensions"}).
			Settings(map[string]any{"extensions": declaration}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("gdbus")).To(BeEmpty())
		Expect(recorder.Calls("gnome-extensions")).To(BeEmpty())
		Expect(recorder.Calls("gsettings")).To(BeEmpty())
		Expect(extensionCache()).NotTo(BeAnExistingFile())
		var commands [][]string
		Expect(json.Unmarshal(resp.Results[0].Data, &commands)).To(Succeed())
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "GNOME")
		Expect(run(preview())).To(Succeed())
		Expect(recorder.Calls("gnome-extensions")).To(Equal([]sdktest.Call{{Args: commands[1][1:]}, {Args: commands[2][1:]}}))
		Expect(recorder.Calls("gsettings")).To(Equal([]sdktest.Call{{Args: commands[3][1:]}}))
		installed, err := os.ReadFile(commands[1][3])
		Expect(err).NotTo(HaveOccurred())
		Expect(installed).To(Equal(bundle))
	})
	Describe("names (#846)", func() {
		const label = "Test Extension (test@example.org)"
		declare := func(name string, local bool) {
			write(local)
			data, err := os.ReadFile(declaration)
			Expect(err).NotTo(HaveOccurred())
			quoted, err := json.Marshal(name)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.WriteFile(declaration, bytes.Replace(data, []byte(`{"uuid":`), fmt.Appendf(nil, `{"name":%s,"uuid":`, quoted), 1), 0o600)).To(Succeed())
		}
		rawPlan := func() [][]string {
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("describe").TargetCommand("install-extensions").Settings(map[string]any{"extensions": declaration}).Build())
			Expect(err).NotTo(HaveOccurred())
			var commands [][]string
			Expect(json.Unmarshal(resp.Results[0].Data, &commands)).To(Succeed())
			return commands
		}
		install := func(hash string, dryRun bool) (sdk.Response, string, error) {
			var stderr bytes.Buffer
			req := sdktest.NewRequest("install-extensions").Settings(map[string]any{"extensions": declaration, "expected_plan": hash}).DryRun(dryRun).Build()
			resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, req, nil, &stderr)
			Expect(err).NotTo(HaveOccurred())
			if code != 0 {
				return resp, stderr.String(), fmt.Errorf("exit %d", code)
			}
			return resp, stderr.String(), nil
		}

		It("shows name (UUID) in the plan and runs the same commands", func() {
			unnamed := rawPlan()
			Expect(unnamed[0][1]).To(Equal("test@example.org"))
			declare("Test Extension", true)
			named := rawPlan()
			Expect(named[0][:2]).To(Equal([]string{"extension-bundle", label}))
			Expect(named[1:]).To(Equal(unnamed[1:]))
			Expect(run(preview())).To(Succeed())
			Expect(recorder.Calls("gnome-extensions")).To(HaveLen(2))
			Expect(recorder.Calls("gnome-extensions")[1].Args).To(Equal([]string{"enable", "test@example.org"}))
		})

		DescribeTable("shows name (UUID) for each action of the structured preview", func(name string, local bool, bundleTarget, detail string) {
			declare(name, local)
			desc, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest("install-extensions").Settings(map[string]any{"extensions": declaration}).Build())
			Expect(err).NotTo(HaveOccurred())
			actions := desc.Actions
			if local {
				Expect(actions[0].Target).To(HavePrefix(bundleTarget))
				actions = actions[1:]
			}
			Expect(actions).To(HaveLen(3))
			Expect(actions).To(HaveEach(HaveField("Detail", detail)))
		},
			Entry("from the site", "Test Extension", false, "", label),
			Entry("from a local archive", "Test Extension", true, "extension-bundle "+label+" ", label),
			Entry("as before without a name", "", true, "extension-bundle test@example.org ", ""),
		)

		DescribeTable("shows each extension in the progress and the status", func(name, shown string, detail map[string]any) {
			declare(name, true)
			resp, stderr, err := install(preview(), false)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Progress).To(Equal([]sdk.ProgressEvent{
				{Message: "Installing extension " + shown},
				{Message: "Installed extension " + shown, Percent: 100},
			}))
			Expect(stderr).To(ContainSubstring("Installed extension " + shown + "\n"))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(resp.Results[0].Changes).To(Equal([]sdk.Change{{Kind: "extension", Action: "install", Name: "test@example.org", Detail: detail}}))
		},
			Entry("with a name", "Test Extension", label, map[string]any{"name": "Test Extension"}),
			Entry("without a name", "", "test@example.org", nil),
		)

		It("names the extension whose installation fails, and does not report it as installed", func() {
			declare("Test Extension", true)
			hash := preview()
			recorder.Script("gnome-extensions", []string{"enable", "test@example.org"}, sdktest.Response{ExitCode: 42, Stderr: "native failure"})
			_, stderr, err := install(hash, false)
			Expect(err).To(HaveOccurred())
			Expect(stderr).To(ContainSubstring("[gnome-extensions enable test@example.org] for " + label + " failed"))
			Expect(stderr).NotTo(ContainSubstring("Installed extension"))
		})

		It("names an extension that has no compatible release", func() {
			declare("Test Extension", false)
			plugin.extensions.Fetch = func(context.Context, string) ([]byte, error) { return []byte(`{"uuid":"test@example.org"}`), nil }
			Expect(run("any")).To(MatchError(ContainSubstring("no compatible release for " + label + " on Shell 48")))
		})

		It("needs a new preview after the name changed", func() {
			hash := preview()
			declare("Test Extension", true)
			Expect(run(hash)).To(MatchError(ContainSubstring("plan changed")))
			Expect(recorder.Calls("gnome-extensions")).To(BeEmpty())
		})

		DescribeTable("accepts names people use", func(name string) {
			declare(name, true)
			Expect(rawPlan()[0][1]).To(Equal(name + " (test@example.org)"))
		}, Entry("accents", "Café Größe"), Entry("another script", "拡張機能"), Entry("punctuation", "Net Speed & Stats (v2)"))

		DescribeTable("refuses a name that could garble the plan", func(name string) {
			declare(name, true)
			err := run("any")
			Expect(err).To(MatchError(ContainSubstring("test@example.org has the invalid name")))
			Expect(err.Error()).NotTo(ContainSubstring(name))
		},
			Entry("line break", "Test\nExtension"),
			Entry("terminal escape", "Test\x1b[2J"),
			Entry("text direction override", "Test\u202eExtension"),
		)
		It("refuses a blank name", func() {
			declare("  ", true)
			Expect(run("any")).To(MatchError(ContainSubstring("invalid name")))
		})

		It("lists in a dry run everything an installation does, and changes nothing", func() {
			declare("Test Extension", true)
			commands := rawPlan()
			resp, stderr, err := install("", true)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
			Expect(resp.Results[0].Changes).To(HaveLen(1))
			source, saved := archive, commands[1][3]
			if runtime.GOOS == "windows" {
				// A backslash makes DevEx quote the path.
				source, saved = strconv.QuoteToGraphic(source), strconv.QuoteToGraphic(saved)
			}
			Expect(strings.Split(strings.TrimSpace(stderr), "\n")).To(Equal([]string{
				"Would save extension " + label + " from " + source + " to " + saved,
				"Would run gnome-extensions install --force " + saved + " for " + label,
				"Would run gnome-extensions enable test@example.org for " + label,
				"Would run gsettings set org.example.test enabled true for " + label,
			}))
			Expect(extensionCache()).NotTo(BeAnExistingFile())
			Expect(recorder.Calls("gnome-extensions")).To(BeEmpty())
			Expect(recorder.Calls("gsettings")).To(BeEmpty())
		})

		DescribeTable("shows each argument of a dry run as one", func(value, shown string) {
			data, err := os.ReadFile(declaration)
			Expect(err).NotTo(HaveOccurred())
			quoted, err := json.Marshal(value)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.WriteFile(declaration, bytes.Replace(data, []byte(`"value":"true"`), append([]byte(`"value":`), quoted...), 1), 0o600)).To(Succeed())
			_, stderr, err := install("", true)
			Expect(err).NotTo(HaveOccurred())
			Expect(stderr).To(HaveSuffix("Would run gsettings set org.example.test enabled " + shown + "\n"))
		},
			Entry("plain", "uint32 5", `"uint32 5"`),
			Entry("quotes", `'BOTTOM'`, `"'BOTTOM'"`),
			Entry("empty", "", `""`),
			Entry("terminal escape and line break", "a\x1b[2J\nWould run nothing", `"a\x1b[2J\nWould run nothing"`),
		)

		It("refuses in a dry run the accepted plan that an installation refuses", func() {
			_, _, err := install(preview(), true)
			Expect(err).NotTo(HaveOccurred())
			_, stderr, err := install("stale", true)
			Expect(err).To(HaveOccurred())
			Expect(stderr).To(ContainSubstring("plan changed"))
		})
	})
	It("requires consent and rejects stale settings, archives, and plans before native calls", func() {
		req := sdktest.NewRequest("install-extensions").
			Settings(map[string]any{"extensions": declaration}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("requires accepted")))
		Expect(run("stale")).To(MatchError(ContainSubstring("plan changed")))
		hash := preview()
		bundle = makeZip(`{"uuid":"test@example.org","shell-version":["48"],"version":2}`, "")
		write(true)
		Expect(run(hash)).To(MatchError(ContainSubstring("plan changed")))
		Expect(recorder.Calls("gdbus")).To(BeEmpty())
		Expect(recorder.Calls("gnome-extensions")).To(BeEmpty())
	})
	It("resolves a UUID by Shell version through injected network and validates downloaded metadata", func() {
		write(false)
		var addresses []string
		plugin.extensions.Fetch = func(_ context.Context, address string) ([]byte, error) {
			addresses = append(addresses, address)
			if strings.Contains(address, "extension-info") {
				return []byte(`{"uuid":"test@example.org","download_url":"/download-extension/test.zip?version_tag=42"}`), nil
			}
			return bundle, nil
		}
		Expect(run(preview())).To(Succeed())
		Expect(addresses).To(HaveLen(4))
		Expect(addresses[0]).To(ContainSubstring("shell_version=48.2"))
		Expect(addresses[0]).To(ContainSubstring("uuid=test%40example.org"))
		Expect(addresses[1]).To(Equal("https://extensions.gnome.org/download-extension/test.zip?version_tag=42"))
	})
	It("reports unsupported releases, untrusted sources, and network errors without installing", func() {
		write(false)
		for _, response := range []string{`{"uuid":"test@example.org"}`, `{"uuid":"other","download_url":"/x"}`, `{"uuid":"test@example.org","download_url":"https://evil.example/x"}`, `invalid`} {
			plugin.extensions.Fetch = func(context.Context, string) ([]byte, error) { return []byte(response), nil }
			Expect(run("any")).NotTo(Succeed())
		}
		plugin.extensions.Fetch = func(context.Context, string) ([]byte, error) { return nil, fmt.Errorf("offline") }
		Expect(run("any")).To(MatchError(ContainSubstring("offline")))
		Expect(recorder.Calls("gnome-extensions")).To(BeEmpty())
	})
	DescribeTable("rejects invalid bundles", func(metadata, extra, message string) {
		bundle = makeZip(metadata, extra)
		write(true)
		Expect(run("any")).To(MatchError(ContainSubstring(message)))
		Expect(recorder.Calls("gnome-extensions")).To(BeEmpty())
	}, Entry("UUID mismatch", `{"uuid":"wrong","shell-version":["48"]}`, "", "UUID mismatch"), Entry("incompatible", `{"uuid":"test@example.org","shell-version":["47"]}`, "", "incompatible"), Entry("traversal", `{"uuid":"test@example.org","shell-version":["48"]}`, "../bad", "unsafe"), Entry("bad metadata", `no`, "", "invalid character"))
	It("rejects a different running Shell version before installation", func() {
		hash := preview()
		recorder.Script("gdbus", []string{"call", "--session", "--dest", "org.gnome.Shell", "--object-path", "/org/gnome/Shell", "--method", "org.freedesktop.DBus.Properties.Get", "org.gnome.Shell", "ShellVersion"}, sdktest.Response{Stdout: "(<'49.1'>,)\n"})
		Expect(run(hash)).To(MatchError(ContainSubstring("differs from accepted")))
		Expect(recorder.Calls("gnome-extensions")).To(BeEmpty())
	})
	DescribeTable("propagates failures and stops following mutations", func(tool string, args []string, writes int) {
		hash := preview()
		if tool == "install" {
			tool = "gnome-extensions"
			args = []string{"install", "--force", filepath.Join(extensionCache(), fmt.Sprintf("%x.zip", sha256.Sum256(bundle)))}
		}
		recorder.Script(tool, args, sdktest.Response{ExitCode: 42, Stderr: "native failure"})
		err := run(hash)
		Expect(err).To(MatchError(ContainSubstring("exit status 42")))
		Expect(err).To(MatchError(ContainSubstring("earlier changes remain")))
		Expect(recorder.Calls("gnome-extensions")).To(HaveLen(writes))
	}, Entry("install", "install", nil, 1), Entry("enable", "gnome-extensions", []string{"enable", "test@example.org"}, 2), Entry("settings", "gsettings", []string{"set", "org.example.test", "enabled", "true"}, 2))
	It("binds settings into consent and supports bundled compiled schemas", func() {
		hash := preview()
		data, err := os.ReadFile(declaration)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(declaration, bytes.ReplaceAll(data, []byte(`"value":"true"`), []byte(`"value":"false"`)), 0o600)).To(Succeed())
		Expect(run(hash)).To(MatchError(ContainSubstring("plan changed")))
		Expect(recorder.Calls("gdbus")).To(BeEmpty())
		bundle = makeZip(`{"uuid":"test@example.org","shell-version":["48"]}`, "schemas/gschemas.compiled")
		write(true)
		GinkgoT().Setenv("XDG_DATA_HOME", GinkgoT().TempDir())
		Expect(run(preview())).To(Succeed())
		Expect(recorder.Calls("gsettings")).To(Equal([]sdktest.Call{{Args: []string{"--schemadir", filepath.Join(os.Getenv("XDG_DATA_HOME"), "gnome-shell", "extensions", "test@example.org", "schemas"), "set", "org.example.test", "enabled", "true"}}}))
	})
	DescribeTable("uses GNOME version compatibility rules", func(version, expected string) {
		actual, err := shellCompatibility(version)
		Expect(err).NotTo(HaveOccurred())
		Expect(actual).To(Equal(expected))
	}, Entry("modern patch", "48.2.1", "48"), Entry("future major", "100.1", "100"), Entry("legacy", "3.38.4", "3.38"))
	DescribeTable("rejects unknown or malformed declarations before native commands", func(content string) {
		Expect(os.WriteFile(declaration, []byte(content), 0o600)).To(Succeed())
		Expect(run("any")).NotTo(Succeed())
		Expect(recorder.Calls("gdbus")).To(BeEmpty())
		Expect(recorder.Calls("gnome-extensions")).To(BeEmpty())
	}, Entry("unknown field", `{"shell_version":"48","extensions":[],"surprise":true}`), Entry("empty", `{"shell_version":"48","extensions":[]}`), Entry("development version", `{"shell_version":"49.beta","extensions":[]}`), Entry("trailing content", `{} {}`), Entry("invalid UUID", `{"shell_version":"48","extensions":[{"uuid":"../evil"}]}`), Entry("duplicate UUID", `{"shell_version":"48","extensions":[{"uuid":"test@example.org","archive":"extension.zip"},{"uuid":"test@example.org","archive":"extension.zip"}]}`))
	It("reports missing session D-Bus without writing cache or installing", func() {
		hash := preview()
		recorder.Fallback("gdbus", sdktest.Response{ExitCode: 42})
		recorder.Script("gdbus", []string{"call", "--session", "--dest", "org.gnome.Shell", "--object-path", "/org/gnome/Shell", "--method", "org.freedesktop.DBus.Properties.Get", "org.gnome.Shell", "ShellVersion"}, sdktest.Response{ExitCode: 42})
		Expect(run(hash)).To(MatchError(ContainSubstring("session D-Bus")))
		Expect(recorder.Calls("gnome-extensions")).To(BeEmpty())
		Expect(extensionCache()).NotTo(BeAnExistingFile())
	})

	It("bounds HTTP downloads, propagates statuses, and honors cancellation using only a local server", func() {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/ok":
				_, _ = w.Write([]byte("archive"))
			case "/large":
				_, _ = w.Write(bytes.Repeat([]byte("x"), extensionLimit+1))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		DeferCleanup(server.Close)
		data, err := fetchExtension(context.Background(), server.URL+"/ok")
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("archive"))
		_, err = fetchExtension(context.Background(), server.URL+"/missing")
		Expect(err).To(MatchError(ContainSubstring("HTTP 404")))
		_, err = fetchExtension(context.Background(), server.URL+"/large")
		Expect(err).To(MatchError(ContainSubstring("exceeds 32 MiB")))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = fetchExtension(ctx, server.URL+"/ok")
		Expect(err).To(HaveOccurred())
	})

})
