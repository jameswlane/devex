package sdk_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ExecutableManager.DescribePlugin", func() {
	var (
		root    string
		manager *sdk.ExecutableManager
	)

	install := func(info, body string) {
		source := filepath.Join(root, "source")
		script := "#!/bin/sh\nif [ \"$1\" = --plugin-info ]; then\n echo '" + info + "'\n exit 0\nfi\n" +
			"REQ=\"$2\"\nRESP=\"$4\"\n" + body + "\n"
		Expect(os.WriteFile(source, []byte(script), 0o700)).To(Succeed())
		Expect(manager.InstallPlugin(source, "demo")).To(Succeed())
	}
	const describable = `{"api_version":2,"name":"demo","version":"1","commands":[{"name":"ensure-installed"}],"supports_describe":true}`

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX executable fixtures")
		}
		root = GinkgoT().TempDir()
		manager = sdk.NewExecutableManager(filepath.Join(root, "plugins"))
	})

	It("returns the parsed description over v2 transport with stdin closed and unattended set", func() {
		install(describable, `grep -q '"command":"describe"' "$REQ" || exit 9
grep -q '"target_command":"ensure-installed"' "$REQ" || exit 10
grep -q '"global":true' "$REQ" || exit 11
[ "$DEVEX_UNATTENDED" = 1 ] || exit 8
read -r line && exit 7
echo "probing" >&2
printf '%s\n' '{"type":"result","item":"ensure-installed","status":"planned","data":{"schema_version":1,"plugin":"demo","command":"ensure-installed","already_satisfied":false,"actions":[{"kind":"service","target":"docker","scope":"system"}]}}' >> "$RESP"`)

		req := sdktest.NewRequest("ensure-installed").Settings(map[string]any{"global": true}).Build()
		description, err := manager.DescribePlugin(context.Background(), "demo", req)
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Actions).To(Equal([]sdk.PlannedAction{{Kind: sdk.ActionService, Target: "docker", Scope: sdk.ScopeSystem}}))
	})

	It("describes in the directory and environment the request runs with (#1540)", func() {
		install(describable, `printf '{"type":"result","item":"x","status":"planned","data":{"schema_version":1,"plugin":"demo","command":"ensure-installed","already_satisfied":true,"actions":[],"notes":["%s","%s"]}}\n' "$(pwd -P)" "$TOOL_HOME" >> "$RESP"`)
		dir, err := filepath.EvalSymlinks(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())

		description, err := manager.DescribePluginWithOptions(context.Background(), "demo", sdk.NewRequest("ensure-installed"),
			sdk.PluginRunOptions{Dir: dir, Env: []string{"TOOL_HOME=/opt/tool"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Notes).To(Equal([]string{dir, "/opt/tool"}))
	})

	It("never runs plugins that do not advertise describe", func() {
		marker := filepath.Join(root, "ran")
		install(`{"api_version":2,"name":"demo","version":"1","commands":[]}`, "touch "+marker)

		_, err := manager.DescribePlugin(context.Background(), "demo", sdk.NewRequest("ensure-installed"))
		Expect(err).To(MatchError(sdk.ErrDescribeUnsupported))
		Expect(marker).NotTo(BeAnExistingFile())
	})

	It("maps the unsupported exit status to ErrDescribeUnsupported", func() {
		install(describable, "exit 3")
		_, err := manager.DescribePlugin(context.Background(), "demo", sdk.NewRequest("uninstall"))
		Expect(err).To(MatchError(sdk.ErrDescribeUnsupported))
	})

	It("reports failures with the plugin's stderr", func() {
		install(describable, "echo 'Error: boom' >&2\nexit 1")
		_, err := manager.DescribePlugin(context.Background(), "demo", sdk.NewRequest("ensure-installed"))
		Expect(err).To(MatchError(ContainSubstring("Error: boom")))
	})

	It("rejects a description of a different command", func() {
		install(describable, `printf '%s\n' '{"type":"result","item":"ensure-installed","status":"already_installed","data":{"schema_version":1,"plugin":"demo","command":"other","already_satisfied":true,"actions":[]}}' >> "$RESP"`)
		_, err := manager.DescribePlugin(context.Background(), "demo", sdk.NewRequest("ensure-installed"))
		Expect(err).To(MatchError(ContainSubstring("returned a description of demo other")))
	})

	It("probes again after a discovery cut short by the caller's deadline", func() {
		slow := filepath.Join(root, "slow")
		Expect(os.WriteFile(slow, nil, 0o600)).To(Succeed())
		source := filepath.Join(root, "source")
		script := "#!/bin/sh\nif [ \"$1\" = --plugin-info ]; then\n [ -e '" + slow + "' ] && sleep 5\n echo '" + describable + "'\n exit 0\nfi\n" +
			`printf '%s\n' '{"type":"result","item":"ensure-installed","status":"already_installed","data":{"schema_version":1,"plugin":"demo","command":"ensure-installed","already_satisfied":true,"actions":[]}}' >> "$4"` + "\n"
		Expect(os.WriteFile(source, []byte(script), 0o700)).To(Succeed())
		Expect(manager.InstallPlugin(source, "demo")).To(Succeed())

		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		_, err := manager.DescribePlugin(ctx, "demo", sdk.NewRequest("ensure-installed"))
		Expect(err).To(MatchError(context.DeadlineExceeded))

		Expect(os.Remove(slow)).To(Succeed())
		description, err := manager.DescribePlugin(context.Background(), "demo", sdk.NewRequest("ensure-installed"))
		Expect(err).NotTo(HaveOccurred())
		Expect(description.AlreadySatisfied).To(BeTrue())
	})

	It("fails for plugins that are not installed", func() {
		_, err := manager.DescribePlugin(context.Background(), "missing", sdk.NewRequest("ensure-installed"))
		Expect(err).To(MatchError(ContainSubstring("plugin missing is not installed")))
	})
})
