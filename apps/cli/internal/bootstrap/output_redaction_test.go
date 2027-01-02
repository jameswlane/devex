package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/jameswlane/devex/apps/cli/internal/redact"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

type secretEchoConfig struct {
	Name            string `json:"name"`
	RequestDumpPath string `json:"request_dump_path,omitempty"`
	FailSchema      bool   `json:"fail_schema,omitempty"`
}

const secretEchoPluginSource = `package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type cfgFile struct {
	Name            string ` + "`json:\"name\"`" + `
	RequestDumpPath string ` + "`json:\"request_dump_path,omitempty\"`" + `
	FailSchema      bool   ` + "`json:\"fail_schema,omitempty\"`" + `
}

type reqFile struct {
	Command       string            ` + "`json:\"command\"`" + `
	TargetCommand string            ` + "`json:\"target_command\"`" + `
	Items         []json.RawMessage ` + "`json:\"items\"`" + `
	Settings      json.RawMessage   ` + "`json:\"settings\"`" + `
}

func flagArg(name string) string {
	for i := 1; i+1 < len(os.Args); i++ {
		if os.Args[i] == name {
			return os.Args[i+1]
		}
	}
	return ""
}

func main() {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	base := strings.TrimSuffix(filepath.Base(exe), ".exe")
	rawCfg, err := os.ReadFile(filepath.Join(filepath.Dir(exe), ".secret-echo-"+base+".json"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var cfg cfgFile
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if len(os.Args) > 1 && os.Args[1] == "--plugin-info" {
		fmt.Printf("{\"api_version\":2,\"name\":%q,\"version\":\"1.0.0\",\"supports_describe\":true,\"commands\":[{\"name\":\"install\"},{\"name\":\"schema\"},{\"name\":\"describe\"}]}\n", cfg.Name)
		os.Exit(0)
	}

	reqPath := flagArg("--request")
	respPath := flagArg("--response")
	rawReq, err := os.ReadFile(reqPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var req reqFile
	if err := json.Unmarshal(rawReq, &req); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if req.Command == "schema" {
		if cfg.FailSchema {
			fmt.Fprintln(os.Stderr, "schema not supported")
			os.Exit(1)
		}
		schema := map[string]any{
			"$schema": "https://json-schema.org/draft/2020-12/schema",
			"title":   cfg.Name,
			"version": "1.0.0",
			"type":    "object",
			"properties": map[string]any{
				"item": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id":       map[string]any{"type": "string"},
						"item_key": map[string]any{"type": "string", "x-devex-secret": true},
					},
				},
				"settings": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"custom_key": map[string]any{"type": "string", "x-devex-secret": true},
						"pin":        map[string]any{"type": "integer", "x-devex-secret": true},
					},
				},
			},
		}
		data, _ := json.Marshal(schema)
		ev, _ := json.Marshal(map[string]any{"type": "result", "item": "schema", "status": "planned", "data": json.RawMessage(data)})
		_ = os.WriteFile(respPath, append(ev, '\n'), 0o600)
		return
	}

	if cfg.RequestDumpPath != "" {
		_ = os.WriteFile(cfg.RequestDumpPath, rawReq, 0o600)
	}

	var settings map[string]any
	if len(req.Settings) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(req.Settings)))
		dec.UseNumber()
		_ = dec.Decode(&settings)
	}
	secret, _ := settings["custom_key"].(string)
	if secret == "" {
		secret, _ = settings["api_token"].(string)
	}
	var pinVal any = settings["pin"]
	itemSecret := ""
	if len(req.Items) > 0 {
		var item map[string]any
		_ = json.Unmarshal(req.Items[0], &item)
		itemSecret, _ = item["item_key"].(string)
	}
	ctxSecret := os.Getenv("TEST_CTX_SECRET")

	if req.Command == "describe" {
		target := req.TargetCommand
		if target == "" {
			target = "install"
		}
		desc := map[string]any{
			"schema_version":    1,
			"plugin":            cfg.Name,
			"command":           target,
			"args":              []string{"--k=" + secret, "--c=" + ctxSecret},
			"already_satisfied": false,
			"actions": []map[string]any{{
				"kind":   "file",
				"target": "/tmp/" + secret,
				"scope":  "user",
				"detail": "apply " + ctxSecret,
			}},
			"downloads": []map[string]any{{
				"url":          "https://" + secret + ".example.com/pkg.tar.gz",
				"verification": map[string]any{"strategy": "none"},
			}},
			"notes": []string{"note " + secret + " " + ctxSecret},
		}
		if pinVal != nil {
			desc["pin_echo"] = pinVal
		}
		data, _ := json.Marshal(desc)
		ev, _ := json.Marshal(map[string]any{"type": "result", "item": target, "status": "planned", "data": json.RawMessage(data)})
		_ = os.WriteFile(respPath, append(ev, '\n'), 0o600)
		return
	}

	// Echo secret and ctxSecret on stderr in two writes with a pause.
	half := len(secret) / 2
	fmt.Fprint(os.Stderr, "stderr-secret:"+secret[:half])
	time.Sleep(20 * time.Millisecond)
	fmt.Fprintf(os.Stderr, "%s ctx:%s\n", secret[half:], ctxSecret)

	// Echo on stdout.
	fmt.Fprintf(os.Stdout, "stdout-secret:%s ctx:%s\n", secret, ctxSecret)

	// Progress and failed result events containing secrets.
	prog, _ := json.Marshal(map[string]any{
		"type":    "progress",
		"item":    "pkg",
		"message": "working with " + secret + " and " + ctxSecret,
		"percent": 50,
	})
	res, _ := json.Marshal(map[string]any{
		"type":   "result",
		"item":   "pkg",
		"status": "failed",
		"error":  fmt.Sprintf("boom custom=%s item=%s ctx=%s", secret, itemSecret, ctxSecret),
	})
	out := append(prog, '\n')
	out = append(out, res...)
	out = append(out, '\n')
	_ = os.WriteFile(respPath, out, 0o600)
	os.Exit(1)
}
`

var (
	secretEchoOnce sync.Once
	secretEchoBin  string
	errSecretEcho  error
)

func ensureSecretEchoBinary() (string, error) {
	secretEchoOnce.Do(func() {
		dir, err := os.MkdirTemp(fakePluginHostTempDir, "devex-bootstrap-secret-echo-*")
		if err != nil {
			errSecretEcho = err
			return
		}
		src := filepath.Join(dir, "main.go")
		if err := os.WriteFile(src, []byte(secretEchoPluginSource), 0o600); err != nil {
			errSecretEcho = err
			return
		}
		bin := testhelper.Executable(dir, "secret-echo")
		goBin := fakePluginHostGoBin
		if goBin == "" {
			goBin = "go"
		}
		cmd := exec.Command(goBin, "build", "-o", bin, src)
		cmd.Env = fakePluginHostEnv
		if out, err := cmd.CombinedOutput(); err != nil {
			errSecretEcho = fmt.Errorf("build secret-echo plugin: %w: %s", err, strings.TrimSpace(string(out)))
			return
		}
		secretEchoBin = bin
	})
	return secretEchoBin, errSecretEcho
}

func writeSecretEchoPlugin(dir string, cfg secretEchoConfig) {
	bin, err := ensureSecretEchoBinary()
	Expect(err).NotTo(HaveOccurred())
	raw, err := os.ReadFile(bin)
	Expect(err).NotTo(HaveOccurred())

	base := "devex-plugin-" + cfg.Name
	target := testhelper.Executable(dir, base)
	Expect(os.WriteFile(target, raw, 0o700)).To(Succeed())

	cfgBytes, err := json.Marshal(cfg)
	Expect(err).NotTo(HaveOccurred())
	cfgPath := filepath.Join(dir, ".secret-echo-"+base+".json")
	Expect(os.WriteFile(cfgPath, cfgBytes, 0o600)).To(Succeed())
}

var _ = Describe("Plugin output redaction", func() {
	const (
		configuredSecret = "cfgSecret987654"
		itemSecret       = "itemSecret54321"
		ctxSecret        = "tmplAnswer112233"
		pinSecret        = 8675309
	)

	var (
		home        string
		pluginDir   string
		dumpPath    string
		b           *PluginBootstrap
		baseEnv     []string
		itemPayload json.RawMessage
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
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

		pluginDir = sdk.PathsForHome(home).Plugins()
		Expect(os.MkdirAll(pluginDir, 0o750)).To(Succeed())
		dumpPath = filepath.Join(home, "request-dump.json")
		writeSecretEchoPlugin(pluginDir, secretEchoConfig{
			Name:            "secret-echo",
			RequestDumpPath: dumpPath,
		})

		b = &PluginBootstrap{
			homeDir: home,
			manager: sdk.NewExecutableManager(pluginDir),
			pluginSettings: map[string]map[string]any{
				"secret-echo": {
					"custom_key": configuredSecret,
					"pin":        pinSecret,
				},
			},
		}
		Expect(b.manager.DiscoverPluginsWithContext(context.Background())).To(Succeed())
		baseEnv = []string{"TEST_CTX_SECRET=" + ctxSecret}

		var err error
		itemPayload, err = sdk.MarshalItem(map[string]any{"id": "pkg", "item_key": itemSecret})
		Expect(err).NotTo(HaveOccurred())
	})

	It("keeps no schemas on disk for a preview that must not write", func(ctx SpecContext) {
		// On Windows the default cache also holds the plugin installed above.
		cache := filepath.Join(home, "preview-cache")
		GinkgoT().Setenv("DEVEX_CACHE_DIR", cache)
		req := sdk.NewRequest(sdk.CommandInstall)
		req.Items = []json.RawMessage{itemPayload}
		b.KeepNoSchemas()
		_, err := b.DescribePlugin(ctx, "secret-echo", req)
		Expect(err).NotTo(HaveOccurred())
		Expect(cache).NotTo(BeAnExistingFile())
		b.schemas = nil
		_, err = b.DescribePlugin(ctx, "secret-echo", req)
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Join(cache, "plugin-schemas", "secret-echo.json")).To(BeARegularFile())
	})

	It("scrubs split stderr, stdout, progress, and errors in RunPluginWithOptions while delivering the real request", func() {
		ctx := redact.WithValues(context.Background(), []string{ctxSecret})
		req := sdk.NewRequest(sdk.CommandInstall)
		req.Items = []json.RawMessage{itemPayload}

		var stdout, stderr bytes.Buffer
		var progress []sdk.ProgressEvent
		resp, err := b.RunPluginWithOptions(ctx, "secret-echo", req, sdk.PluginRunOptions{
			IO:  sdk.OperationIO{Stdout: &stdout, Stderr: &stderr},
			Env: baseEnv,
			OnProgress: func(ev sdk.ProgressEvent) {
				progress = append(progress, ev)
			},
		})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring(configuredSecret))
		Expect(err.Error()).NotTo(ContainSubstring(itemSecret))
		Expect(err.Error()).NotTo(ContainSubstring(ctxSecret))
		Expect(err.Error()).To(ContainSubstring("[REDACTED]"))

		Expect(stderr.String()).To(Equal("stderr-secret:[REDACTED] ctx:[REDACTED]\n"))
		Expect(stdout.String()).To(Equal("stdout-secret:[REDACTED] ctx:[REDACTED]\n"))
		Expect(progress).To(HaveLen(1))
		Expect(progress[0].Message).To(Equal("working with [REDACTED] and [REDACTED]"))
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Error).To(Equal("boom custom=[REDACTED] item=[REDACTED] ctx=[REDACTED]"))

		// The plugin still received the real secrets in its request file,
		// and no list of sensitive values was added to the request.
		rawReq, readErr := os.ReadFile(dumpPath)
		Expect(readErr).NotTo(HaveOccurred())
		Expect(string(rawReq)).To(ContainSubstring(configuredSecret))
		Expect(string(rawReq)).To(ContainSubstring(itemSecret))
		Expect(string(rawReq)).NotTo(ContainSubstring(ctxSecret))
		Expect(string(rawReq)).NotTo(ContainSubstring("sensitive"))
	})

	It("scrubs output and errors in RunInstalledPlugin", func() {
		ctx := redact.WithValues(context.Background(), []string{ctxSecret})
		req := sdk.NewRequest(sdk.CommandInstall)
		req.Items = []json.RawMessage{itemPayload}

		var stdout, stderr bytes.Buffer
		_, err := b.RunInstalledPlugin(ctx, "secret-echo", req, sdk.PluginRunOptions{
			IO:  sdk.OperationIO{Stdout: &stdout, Stderr: &stderr},
			Env: baseEnv,
		})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring(configuredSecret))
		Expect(err.Error()).NotTo(ContainSubstring(itemSecret))
		Expect(err.Error()).NotTo(ContainSubstring(ctxSecret))
		Expect(stderr.String()).To(Equal("stderr-secret:[REDACTED] ctx:[REDACTED]\n"))
		Expect(stdout.String()).To(Equal("stdout-secret:[REDACTED] ctx:[REDACTED]\n"))
	})

	It("redacts Description display fields in DescribePlugin after SDK validation", func() {
		GinkgoT().Setenv("TEST_CTX_SECRET", ctxSecret)
		ctx := redact.WithValues(context.Background(), []string{ctxSecret})
		req := sdk.NewRequest(sdk.CommandInstall)

		desc, err := b.DescribePlugin(ctx, "secret-echo", req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Args).To(Equal([]string{"--k=[REDACTED]", "--c=[REDACTED]"}))
		Expect(desc.Actions).To(HaveLen(1))
		Expect(desc.Actions[0].Target).To(Equal("/tmp/[REDACTED]"))
		Expect(desc.Actions[0].Detail).To(Equal("apply [REDACTED]"))
		Expect(desc.Downloads).To(HaveLen(1))
		Expect(desc.Downloads[0].URL).To(Equal("https://[REDACTED].example.com/pkg.tar.gz"))
		Expect(desc.Notes).To(Equal([]string{"note [REDACTED] [REDACTED]"}))

		rawReq, readErr := os.ReadFile(dumpPath)
		Expect(readErr).NotTo(HaveOccurred())
		Expect(string(rawReq)).To(ContainSubstring(configuredSecret))
		Expect(string(rawReq)).NotTo(ContainSubstring(ctxSecret))
	})

	It("redacts the error DescribePlugin returns for an invalid description", func() {
		const spaced = "cfg Secret 987654"
		b.pluginSettings["secret-echo"]["custom_key"] = spaced

		_, err := b.DescribePlugin(context.Background(), "secret-echo", sdk.NewRequest(sdk.CommandInstall))
		Expect(err).To(MatchError(ContainSubstring("invalid URL")))
		Expect(err.Error()).To(ContainSubstring("https://[REDACTED].example.com"))
		Expect(err.Error()).NotTo(ContainSubstring(spaced))
	})

	It("redacts JSON data printed by handleRunPlugin", func() {
		GinkgoT().Setenv("TEST_CTX_SECRET", ctxSecret)
		cmd := NewPluginManagementCmdWithSettings(map[string]map[string]any{
			"secret-echo": {
				"custom_key": configuredSecret,
				"pin":        pinSecret,
			},
		})
		var stdout, stderr bytes.Buffer
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		cmd.SetArgs([]string{"run", "secret-echo", "describe", "install"})
		ctx := redact.WithValues(context.Background(), []string{ctxSecret})
		Expect(cmd.ExecuteContext(ctx)).To(Succeed())

		out := strings.TrimSpace(stdout.String())
		Expect(json.Valid([]byte(out))).To(BeTrue())
		Expect(out).NotTo(ContainSubstring(configuredSecret))
		Expect(out).NotTo(ContainSubstring(ctxSecret))
		Expect(out).NotTo(ContainSubstring(fmt.Sprintf("%d", pinSecret)))
		Expect(out).To(ContainSubstring(`"pin_echo":"[REDACTED]"`))
	})

	It("falls back to likely-secret top-level keys when the plugin schema cannot be read", func() {
		fallbackDir := testhost.TempDir(GinkgoT())
		fallbackDump := filepath.Join(fallbackDir, "req.json")
		writeSecretEchoPlugin(fallbackDir, secretEchoConfig{
			Name:            "no-schema",
			RequestDumpPath: fallbackDump,
			FailSchema:      true,
		})
		fb := &PluginBootstrap{
			homeDir: fallbackDir,
			manager: sdk.NewExecutableManager(fallbackDir),
			pluginSettings: map[string]map[string]any{
				"no-schema": {"api_token": configuredSecret},
			},
		}
		Expect(fb.manager.DiscoverPluginsWithContext(context.Background())).To(Succeed())

		var stdout, stderr bytes.Buffer
		_, err := fb.RunPluginWithOptions(context.Background(), "no-schema", sdk.NewRequest(sdk.CommandInstall), sdk.PluginRunOptions{
			IO: sdk.OperationIO{Stdout: &stdout, Stderr: &stderr},
		})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring(configuredSecret))
		Expect(stderr.String()).NotTo(ContainSubstring(configuredSecret))
		Expect(stdout.String()).NotTo(ContainSubstring(configuredSecret))
	})
})
