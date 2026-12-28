package bootstrap_test

import (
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
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Plugin dry-run previews", func() {
	var home, dir, checksum string
	var requests []string
	var stdout, stderr bytes.Buffer
	var execute func(context.Context, ...string) error

	BeforeEach(func() {
		for _, key := range []string{
			"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME",
			"DEVEX_CONFIG_DIR", "DEVEX_DATA_DIR", "DEVEX_STATE_DIR", "DEVEX_CACHE_DIR",
		} {
			GinkgoT().Setenv(key, "")
		}
		home = testhost.TempDir(GinkgoT())
		testhelper.SetProfileEnv(GinkgoT(), home)
		original := sdk.NewPrivilegeResolver
		resolver := original()
		resolver.Elevated = false
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver { return resolver }
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		viper.Reset()
		DeferCleanup(viper.Reset)

		dir = sdk.PathsForHome(home).Plugins()
		Expect(os.MkdirAll(dir, 0o750)).To(Succeed())

		payload := []byte("preview-payload")
		checksum = fmt.Sprintf("%x", sha256.Sum256(payload))
		requests = nil
		var registry *httptest.Server
		registry = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests = append(requests, r.URL.Path)
			metadata := sdk.PluginMetadata{
				PluginInfo: sdk.PluginInfo{Name: "recorder", Version: "2.0.0", Description: "recorder plugin"},
				Binaries: map[string]sdk.PlatformBinary{
					runtime.GOOS + "-" + runtime.GOARCH: {URL: registry.URL + "/binary", Checksum: checksum, Size: int64(len(payload))},
				},
			}
			switch r.URL.Path {
			case "/api/v1/plugins/recorder":
				_ = json.NewEncoder(w).Encode(metadata)
			case "/binary", "/api/v1/plugins/recorder/download/" + runtime.GOOS + "-" + runtime.GOARCH:
				_, _ = w.Write(payload)
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(registry.Close)
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", registry.URL)

		execute = func(ctx context.Context, args ...string) error {
			stdout.Reset()
			stderr.Reset()
			root := commands.NewRootCmd("test", nil, config.CrossPlatformSettings{})
			root.SetOut(&stdout)
			root.SetErr(&stderr)
			root.SetArgs(append([]string{"plugin"}, args...))
			return root.ExecuteContext(ctx)
		}
	})

	It("previews install with the platform executable path and downloads nothing", func() {
		target := testhelper.Executable(dir, "devex-plugin-recorder")
		Expect(execute(context.Background(), "--dry-run", "install", "recorder")).To(Succeed())
		lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
		Expect(lines).To(ContainElement("Path: " + target))
		Expect(requests).NotTo(ContainElement(ContainSubstring("/binary")))
		Expect(requests).NotTo(ContainElement(ContainSubstring("/download/")))
		Expect(target).NotTo(BeAnExistingFile())
	})

	It("omits the install record line in remove preview when no record exists", func() {
		binaryPath := testhelper.Executable(dir, "devex-plugin-recorder")
		Expect(os.WriteFile(binaryPath, []byte("placeholder"), 0o700)).To(Succeed())
		Expect(execute(context.Background(), "--dry-run", "remove", "recorder")).To(Succeed())
		Expect(stdout.String()).NotTo(ContainSubstring("Install record"))
		lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
		Expect(lines).To(ContainElement("Binary: " + binaryPath))
		Expect(binaryPath).To(BeAnExistingFile())
	})

	It("lists the install record in remove preview when the record file exists", func() {
		Expect(os.WriteFile(testhelper.Executable(dir, "devex-plugin-recorder"), []byte("placeholder"), 0o700)).To(Succeed())
		recordPath := filepath.Join(dir, ".devex-plugin-recorder.install.json")
		Expect(os.WriteFile(recordPath, []byte("{}"), 0o600)).To(Succeed())
		Expect(execute(context.Background(), "--dry-run", "remove", "recorder")).To(Succeed())
		lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
		Expect(lines).To(ContainElement("Install record: " + recordPath))
		Expect(recordPath).To(BeAnExistingFile())
	})
})
