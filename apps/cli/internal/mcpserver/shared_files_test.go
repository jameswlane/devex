package mcpserver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mcpserver"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

const mcpTestLinuxOS = "linux"

var _ = Describe("MCP shared config_files warnings", func() {
	var (
		ctx      context.Context
		home     string
		settings config.CrossPlatformSettings
		repo     *mocks.MockRepository
	)

	BeforeEach(func() {
		ctx = context.Background()
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting(mcpTestLinuxOS))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS: mcpTestLinuxOS, Distribution: "ubuntu", DistributionLike: []string{"debian"},
		}))
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		repo = mocks.NewMockRepository()
		settings = config.CrossPlatformSettings{HomeDir: home, Catalog: &catalog.Result{}}
		Expect(config.LoadCatalogOffline(ctx, settings)).To(Succeed())
	})

	connect := func() *mcp.ClientSession {
		server := mcpserver.New(mcpserver.Options{
			Version:  "test",
			Repo:     repo,
			Settings: settings,
			DetectPlatform: func(context.Context) (*platform.Platform, error) {
				return &platform.Platform{OS: mcpTestLinuxOS, Distribution: "ubuntu", Architecture: "amd64", PackageManagers: []string{"apt"}}, nil
			},
		})
		serverTransport, clientTransport := mcp.NewInMemoryTransports()
		serverSession, err := server.Connect(ctx, serverTransport, nil)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(serverSession.Close)
		client := mcp.NewClient(&mcp.Implementation{Name: "shared-test-client", Version: "0"}, nil)
		session, err := client.Connect(ctx, clientTransport, nil)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(session.Close)
		return session
	}

	callTool := func(session *mcp.ClientSession, name string, args any, target any) {
		GinkgoHelper()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.IsError).To(BeFalse(), "tool %s error: %v", name, res.Content)
		data, err := json.Marshal(res.StructuredContent)
		Expect(err).NotTo(HaveOccurred())
		Expect(json.Unmarshal(data, target)).To(Succeed())
	}

	It("reports shared config_files destinations in validate_config and plan_install", func() {
		cfgFile := filepath.Join(home, "config.yaml")
		body := fmt.Sprintf(`applications:
  - name: app-a
    install:
      - provider: config
        config_files:
          - source: a.conf
            destination: ~/.shared-mcp.conf
  - name: app-b
    install:
      - provider: config
        config_files:
          - source: b.conf
            destination: %s
`, filepath.Join(home, ".shared-mcp.conf"))
		Expect(os.WriteFile(cfgFile, []byte(body), 0o600)).To(Succeed())
		viper.SetConfigFile(cfgFile)
		Expect(viper.ReadInConfig()).To(Succeed())

		session := connect()

		var valOut mcpserver.ValidateOutput
		callTool(session, "validate_config", mcpserver.ValidateInput{Strict: true}, &valOut)
		Expect(valOut.Valid).To(BeTrue())
		Expect(valOut.Errors).To(Equal(0))
		Expect(valOut.Warnings).To(Equal(1))
		Expect(valOut.Diagnostics).To(ConsistOf(And(
			HaveField("Severity", agentapi.SeverityWarning),
			HaveField("Category", agentapi.CategoryApplicationConflict),
			HaveField("Message", ContainSubstring("app-a and app-b can both write")),
		)))

		var plan agentapi.Plan
		callTool(session, "plan_install", mcpserver.PlanInput{}, &plan)
		Expect(plan.Warnings).To(ContainElement(ContainSubstring("app-a and app-b can both write")))
	})
})
