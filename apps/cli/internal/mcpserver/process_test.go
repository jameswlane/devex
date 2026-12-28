package mcpserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/datastore"
	"github.com/jameswlane/devex/apps/cli/internal/datastore/repository"
	"github.com/jameswlane/devex/apps/cli/internal/mcpserver"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

// toolText returns the text content of a tool result.
func toolText(result *mcp.CallToolResult) string {
	text := ""
	for _, content := range result.Content {
		if t, ok := content.(*mcp.TextContent); ok {
			text += t.Text
		}
	}
	return text
}

// processTestHostEnv captures the original process environment before the
// suite-level BeforeEach isolates HOME/USERPROFILE, so `go build` reuses the
// host's GOPATH/GOMODCACHE/GOCACHE instead of downloading read-only modules
// into a Ginkgo TempDir.
var processTestHostEnv = os.Environ()

var _ = Describe("devex mcp serve process", Ordered, Label("process"), func() {
	var binary string

	BeforeAll(func(ctx SpecContext) {
		goBinary, err := exec.LookPath("go")
		if err != nil {
			Skip("the go toolchain is required to build the devex binary")
		}
		binary = testhelper.Executable(testhost.TempDir(GinkgoT()), "devex")
		build := exec.CommandContext(ctx, goBinary, "build", "-o", binary, "../../cmd")
		build.Env = processTestHostEnv
		output, err := build.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
	}, NodeTimeout(5*time.Minute))

	// seedProviders writes the registry index a machine that has run devex
	// online keeps, so providers are known (#865), and returns its path.
	seedProviders := func(env []string) string {
		path, err := testhelper.SeedProviderIndex(env)
		Expect(err).NotTo(HaveOccurred())
		return path
	}

	// serve runs the read-only server with the given PATH under a home that
	// holds only the cached registry index, and checks that it speaks MCP,
	// serves every tool and writes nothing.
	serve := func(ctx SpecContext, path string, globalFlags ...string) {
		home := GinkgoT().TempDir()
		var stderr processLogBuffer
		command := exec.CommandContext(ctx, binary, append(globalFlags, "mcp", "serve")...)
		command.Env = append(testhelper.ProfileEnv(home),
			"PATH="+path,
			// An unreachable registry proves the server never contacts it.
			"DEVEX_PLUGIN_REGISTRY_URL=http://127.0.0.1:9",
		)
		seeded := seedProviders(command.Env)
		if systemRoot := os.Getenv("SYSTEMROOT"); systemRoot != "" {
			command.Env = append(command.Env, "SYSTEMROOT="+systemRoot)
		}
		command.Stderr = &stderr

		client := mcp.NewClient(&mcp.Implementation{Name: "process-test", Version: "0"}, nil)
		session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
		Expect(err).NotTo(HaveOccurred(), stderr.String())

		tools, err := session.ListTools(ctx, nil)
		Expect(err).NotTo(HaveOccurred())
		names := make([]string, 0, len(tools.Tools))
		for _, tool := range tools.Tools {
			names = append(names, tool.Name)
		}
		Expect(names).To(ConsistOf(mcpserver.ReadOnlyTools))

		for _, name := range mcpserver.ReadOnlyTools {
			arguments := map[string]any{}
			if name == "plan_install" {
				// bat is bundled for every platform, so the plan works on any host.
				arguments["apps"] = []string{"bat"}
			}
			result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: arguments})
			Expect(err).NotTo(HaveOccurred(), name)
			Expect(result.IsError).To(BeFalse(), "%s: %v", name, result.Content)
		}
		_, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "install_apps", Arguments: map[string]any{"apps": []string{"bat"}}})
		Expect(err).To(MatchError(ContainSubstring("unknown tool")))
		resource, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: mcpserver.EffectiveConfigURI})
		Expect(err).NotTo(HaveOccurred())
		Expect(resource.Contents[0].Text).To(ContainSubstring(`"applications"`))

		Expect(session.Close()).To(Succeed())

		var created []string
		Expect(filepath.Walk(home, func(path string, info os.FileInfo, err error) error {
			seededParent := info != nil && info.IsDir() && strings.HasPrefix(seeded, path+string(filepath.Separator))
			if err == nil && path != home && path != seeded && !seededParent {
				created = append(created, path)
			}
			return err
		})).To(Succeed())
		Expect(created).To(BeEmpty(), "mcp serve created files under HOME")
		Expect(stderr.String()).NotTo(ContainSubstring("panic"))
	}

	It("speaks MCP on stdout, keeps diagnostics on stderr and writes nothing under an empty home", func(ctx SpecContext) {
		serve(ctx, os.Getenv("PATH"))
	}, SpecTimeout(2*time.Minute))

	It("starts without installer tools such as curl, git or unzip on PATH", func(ctx SpecContext) {
		Expect(filepath.IsAbs(binary)).To(BeTrue())
		serve(ctx, GinkgoT().TempDir())
	}, SpecTimeout(2*time.Minute))

	DescribeTable("starts with a broken configuration and says what is wrong",
		func(ctx SpecContext, name, content, problem string, flags ...string) {
			if len(flags) > 0 && runtime.GOOS == "windows" {
				Skip("--allow-mutations is supported on Linux and macOS only")
			}
			home := GinkgoT().TempDir()
			configDir := filepath.Join(home, "devex-config")
			file := filepath.Join(configDir, filepath.FromSlash(name))
			Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
			Expect(os.WriteFile(file, []byte(content), 0o600)).To(Succeed())

			var stderr processLogBuffer
			command := exec.CommandContext(ctx, binary, append([]string{"mcp", "serve"}, flags...)...)
			command.Env = append(testhelper.ProfileEnv(home), "PATH="+os.Getenv("PATH"), "DEVEX_CONFIG_DIR="+configDir, "DEVEX_PLUGIN_REGISTRY_URL=http://127.0.0.1:9", "DEVEX_OFFLINE=true")
			seedProviders(command.Env)
			if systemRoot := os.Getenv("SYSTEMROOT"); systemRoot != "" {
				command.Env = append(command.Env, "SYSTEMROOT="+systemRoot)
			}
			command.Stderr = &stderr
			client := mcp.NewClient(&mcp.Implementation{Name: "process-test", Version: "0"}, nil)
			session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
			Expect(err).NotTo(HaveOccurred(), stderr.String())
			defer func() { _ = session.Close() }()

			for _, tool := range []string{"plan_install", "validate_config"} {
				result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: map[string]any{}})
				Expect(err).NotTo(HaveOccurred())
				Expect(toolText(result)).To(And(ContainSubstring(problem), Not(ContainSubstring(home))), tool)
			}
		},
		Entry("in config.yaml", "config.yaml", "foo: [unclosed\n", "config.yaml", SpecTimeout(time.Minute)),
		Entry("in config.yaml with mutations", "config.yaml", "foo: [unclosed\n", "config.yaml", "--allow-mutations", SpecTimeout(time.Minute)),
		Entry("in agents.yaml", "config/agents.yaml", "agents:\n  enabled: [nope]\n", "unsupported agent", SpecTimeout(time.Minute)),
	)

	It("serves the mutating tools over the reserved stdout with --allow-mutations", func(ctx SpecContext) {
		if runtime.GOOS == "windows" {
			Skip("--allow-mutations is supported on Linux and macOS only")
		}
		home := GinkgoT().TempDir()
		var stderr processLogBuffer
		command := exec.CommandContext(ctx, binary, "mcp", "serve", "--allow-mutations")
		command.Env = append(testhelper.ProfileEnv(home), "PATH="+os.Getenv("PATH"), "DEVEX_PLUGIN_REGISTRY_URL=http://127.0.0.1:9", "DEVEX_OFFLINE=true")
		seedProviders(command.Env)
		if systemRoot := os.Getenv("SYSTEMROOT"); systemRoot != "" {
			command.Env = append(command.Env, "SYSTEMROOT="+systemRoot)
		}
		command.Stderr = &stderr

		client := mcp.NewClient(&mcp.Implementation{Name: "process-test", Version: "0"}, nil)
		session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
		Expect(err).NotTo(HaveOccurred(), stderr.String())
		defer func() { _ = session.Close() }()

		tools, err := session.ListTools(ctx, nil)
		Expect(err).NotTo(HaveOccurred())
		names := make([]string, 0, len(tools.Tools))
		for _, tool := range tools.Tools {
			names = append(names, tool.Name)
		}
		Expect(names).To(ContainElements(mcpserver.MutatingTools))

		// Preparing only plans; nothing is installed.
		// bat is bundled for every platform, so the plan works on any host.
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "prepare_install", Arguments: map[string]any{"apps": []string{"bat"}}})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.IsError).To(BeFalse(), "%v %s", result.Content, stderr.String())
		Expect(result.StructuredContent).To(HaveKey("plan_id"))
	}, SpecTimeout(2*time.Minute))

	// trackCurlpipe records a DevEx-tracked curlpipe application "canary"
	// whose uninstall command is command, in the datastore under home.
	trackCurlpipe := func(ctx SpecContext, home, command string) {
		dirs := devexpaths.ForPlatform(runtime.GOOS, home, func(key string) string {
			if key == "HOME" {
				return home
			}
			return ""
		})
		Expect(os.MkdirAll(dirs.State, 0o750)).To(Succeed())
		db, err := datastore.NewSQLiteContext(ctx, filepath.Join(dirs.State, "datastore.db"))
		Expect(err).NotTo(HaveOccurred())
		repo := repository.NewRepository(db)
		Expect(repo.AddApp("canary")).To(Succeed())
		definition, err := json.Marshal(types.CrossPlatformApp{Name: "canary", Install: []types.InstallOption{{
			Provider: "curlpipe",
			Config:   map[string]any{"url": "https://example.invalid/install.sh", "options": map[string]any{"uninstall_command": command}},
		}}})
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Set("installed-app-definition:canary", string(definition))).To(Succeed())
		Expect(db.Close()).To(Succeed())
	}

	// serveMutations starts "devex mcp serve --allow-mutations" under home.
	serveMutations := func(ctx SpecContext, home string, stderr *processLogBuffer, args ...string) *mcp.ClientSession {
		command := exec.CommandContext(ctx, binary, append([]string{"mcp", "serve", "--allow-mutations"}, args...)...)
		command.Env = append(testhelper.ProfileEnv(home), "PATH="+os.Getenv("PATH"), "DEVEX_PLUGIN_REGISTRY_URL=http://127.0.0.1:9", "DEVEX_OFFLINE=true")
		seedProviders(command.Env)
		if systemRoot := os.Getenv("SYSTEMROOT"); systemRoot != "" {
			command.Env = append(command.Env, "SYSTEMROOT="+systemRoot)
		}
		command.Stderr = stderr
		client := mcp.NewClient(&mcp.Implementation{Name: "process-test", Version: "0"}, nil)
		session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
		Expect(err).NotTo(HaveOccurred(), stderr.String())
		return session
	}

	prepareUninstall := func(ctx SpecContext, session *mcp.ClientSession, stderr *processLogBuffer) (mcpserver.PreparedPlan, []byte) {
		prepared, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "prepare_uninstall", Arguments: map[string]any{"apps": []string{"canary"}}})
		Expect(err).NotTo(HaveOccurred())
		Expect(prepared.IsError).To(BeFalse(), "%s\n%s", toolText(prepared), stderr.String())
		var plan mcpserver.PreparedPlan
		data, err := json.Marshal(prepared.StructuredContent)
		Expect(err).NotTo(HaveOccurred())
		Expect(json.Unmarshal(data, &plan)).To(Succeed())
		return plan, data
	}

	It("redacts installer and child-process output on stderr during a confirmed uninstall", func(ctx SpecContext) {
		if runtime.GOOS == "windows" {
			Skip("curlpipe uninstall command requires POSIX sh")
		}
		home := GinkgoT().TempDir()
		trackCurlpipe(ctx, home, `echo "stdout https://user:SECRET_CANARY@example.invalid/x?token=SECRET_CANARY"; `+
			`echo "stderr password=SECRET_CANARY" >&2; touch "$HOME/uninstalled"`)
		var stderr processLogBuffer
		session := serveMutations(ctx, home, &stderr)

		plan, data := prepareUninstall(ctx, session, &stderr)
		Expect(string(data)).NotTo(ContainSubstring("SECRET_CANARY"))

		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "uninstall_apps", Arguments: map[string]any{"plan_id": plan.PlanID, "digest": plan.Digest}})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.IsError).To(BeFalse(), "%s\n%s", toolText(result), stderr.String())
		Expect(result.StructuredContent).To(HaveKeyWithValue("result", "completed"), "%v\n%s", result.StructuredContent, stderr.String())
		resultData, err := json.Marshal(result)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(resultData)).NotTo(ContainSubstring("SECRET_CANARY"))
		Expect(filepath.Join(home, "uninstalled")).To(BeAnExistingFile())

		Expect(session.Close()).To(Succeed())
		Expect(stderr.String()).To(ContainSubstring("stdout https://[redacted]@example.invalid/x?[redacted]"))
		Expect(stderr.String()).To(ContainSubstring("stderr password=[redacted]"))
		Expect(stderr.String()).NotTo(ContainSubstring("SECRET_CANARY"))
	}, SpecTimeout(2*time.Minute))

	It("gives child processes the null device as stdin so they cannot consume MCP requests", func(ctx SpecContext) {
		if runtime.GOOS == "windows" {
			Skip("curlpipe uninstall command requires POSIX sh")
		}
		home := GinkgoT().TempDir()
		// The uninstall command signals that it started, then reads one line
		// from stdin. Inheriting the MCP request stream, it would either block
		// forever or swallow the next request.
		trackCurlpipe(ctx, home, `touch "$HOME/started"; IFS= read -r line; printf '%s' "$line" > "$HOME/stdin"; touch "$HOME/uninstalled"`)
		var stderr processLogBuffer
		session := serveMutations(ctx, home, &stderr, "--mutation-timeout", "20s")
		plan, _ := prepareUninstall(ctx, session, &stderr)

		uninstalled := make(chan *mcp.CallToolResult, 1)
		go func() {
			defer GinkgoRecover()
			result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "uninstall_apps", Arguments: map[string]any{"plan_id": plan.PlanID, "digest": plan.Digest}})
			Expect(err).NotTo(HaveOccurred())
			uninstalled <- result
		}()
		Eventually(filepath.Join(home, "started"), 10*time.Second).Should(BeAnExistingFile())

		// A request sent while the child runs must reach the server.
		listCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		listed, err := session.CallTool(listCtx, &mcp.CallToolParams{Name: "list_apps", Arguments: map[string]any{"kind": "categories"}})
		Expect(err).NotTo(HaveOccurred(), "the request sent while the uninstall command ran was not answered\n%s", stderr.String())
		Expect(listed.IsError).To(BeFalse(), toolText(listed))

		var result *mcp.CallToolResult
		Eventually(uninstalled, 15*time.Second).Should(Receive(&result))
		Expect(result.StructuredContent).To(HaveKeyWithValue("result", "completed"), "%v\n%s", result.StructuredContent, stderr.String())
		Expect(filepath.Join(home, "uninstalled")).To(BeAnExistingFile())
		captured, err := os.ReadFile(filepath.Join(home, "stdin"))
		Expect(err).NotTo(HaveOccurred())
		Expect(captured).To(BeEmpty(), "the uninstall command read MCP traffic from stdin")
		Expect(session.Close()).To(Succeed())
	}, SpecTimeout(2*time.Minute))

	It("starts without installer tools and writes nothing when value-taking global flags precede the command", func(ctx SpecContext) {
		serve(ctx, GinkgoT().TempDir(), "--install-concurrency", "1", "--log-level", "error")
	}, SpecTimeout(2*time.Minute))
})

// processLogBuffer permits diagnostics while os/exec is still copying stderr.
type processLogBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *processLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *processLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}
