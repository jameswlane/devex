package main_test

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	main "github.com/jameswlane/devex/packages/tool-stackdetector"
)

var _ = Describe("Machine-readable stack report", func() {
	captureStdout := func(run func()) string {
		reader, writer, err := os.Pipe()
		Expect(err).NotTo(HaveOccurred())
		stdout := os.Stdout
		os.Stdout = writer
		run()
		os.Stdout = stdout
		Expect(writer.Close()).To(Succeed())
		output, err := io.ReadAll(reader)
		Expect(err).NotTo(HaveOccurred())
		return string(output)
	}

	var (
		project string
		plugin  *main.StackDetectorPlugin
	)

	BeforeEach(func() {
		project = GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(project, "go.mod"), []byte("module example.com/demo\n\ngo 1.22\n"), 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(project, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o600)).To(Succeed())
		plugin = main.NewStackDetectorPlugin()
	})

	It("returns the JSON report in Result.Data and stdout with lowercase keys", func() {
		req := sdktest.NewRequest("report").
			Settings(map[string]any{"format": "json", "path": project}).
			Item(sdk.PackagesItem{ID: project}).
			Build()

		var (
			resp sdk.Response
			err  error
		)
		output := captureStdout(func() {
			resp, err = sdktest.RunProvider(context.Background(), plugin, req)
		})

		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Item).To(Equal(project))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[0].Data).NotTo(BeEmpty())

		for _, raw := range [][]byte{resp.Results[0].Data, []byte(output)} {
			var report map[string]any
			Expect(json.Unmarshal(raw, &report)).To(Succeed(), string(raw))
			Expect(report).To(HaveKeyWithValue("project_path", project))
			Expect(report).To(HaveKey("technologies"))
			Expect(report).To(HaveKey("dependencies"))
			Expect(report).To(HaveKey("project_size"))
			Expect(report).To(HaveKey("recommendations"))
			Expect(report).To(HaveKey("issues"))
			Expect(report).To(HaveKey("summary"))

			technologies, ok := report["technologies"].([]any)
			Expect(ok).To(BeTrue())
			Expect(technologies).NotTo(BeEmpty())
			first, ok := technologies[0].(map[string]any)
			Expect(ok).To(BeTrue())
			Expect(first).To(HaveKey("name"))
			Expect(first).To(HaveKey("confidence"))

			names := make([]any, 0, len(technologies))
			for _, technology := range technologies {
				names = append(names, technology.(map[string]any)["name"])
			}
			Expect(names).To(ContainElement("Go"))
		}
	})

	It("supports text and yaml formats while still populating structured Result.Data", func() {
		for _, format := range []string{"text", "yaml"} {
			req := sdktest.NewRequest("report").
				Settings(main.StackDetectorSettings{Format: format, Path: project}).
				Build()

			var (
				resp sdk.Response
				err  error
			)
			output := captureStdout(func() {
				resp, err = sdktest.RunProvider(context.Background(), plugin, req)
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(output).NotTo(BeEmpty())
			Expect(resp.Results).To(HaveLen(1))

			var report main.StackReport
			Expect(json.Unmarshal(resp.Results[0].Data, &report)).To(Succeed())
			Expect(report.ProjectPath).To(Equal(project))
			Expect(report.Summary.PrimaryLanguage).To(Equal("Go"))
		}
	})

	It("writes to the output file when requested and skips writing on dry_run", func() {
		dryTarget := filepath.Join(project, "dry-report.json")
		dryReq := sdktest.NewRequest("report").
			Settings(main.StackDetectorSettings{Format: "json", Path: project, Output: dryTarget}).
			DryRun(true).
			Build()

		dryResp, err := sdktest.RunProvider(context.Background(), plugin, dryReq)
		Expect(err).NotTo(HaveOccurred())
		Expect(dryResp.Results).To(HaveLen(1))
		Expect(dryResp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		_, statErr := os.Stat(dryTarget)
		Expect(os.IsNotExist(statErr)).To(BeTrue())

		outTarget := filepath.Join(project, "report.json")
		req := sdktest.NewRequest("report").
			Settings(main.StackDetectorSettings{Format: "json", Path: project, Output: outTarget}).
			Build()

		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))

		written, err := os.ReadFile(outTarget)
		Expect(err).NotTo(HaveOccurred())
		var report main.StackReport
		Expect(json.Unmarshal(written, &report)).To(Succeed())
		Expect(report.ProjectPath).To(Equal(project))
	})

	It("rejects unsupported report formats", func() {
		req := sdktest.NewRequest("report").
			Settings(main.StackDetectorSettings{Format: "xml", Path: project}).
			Build()

		resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, req, nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(exitCode).NotTo(Equal(0))
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
		Expect(resp.Results[0].Error).To(ContainSubstring("invalid format"))
	})
})
