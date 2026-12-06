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

var _ = Describe("Detect command over protocol v2", func() {
	var (
		plugin  *main.StackDetectorPlugin
		project string
	)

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

	BeforeEach(func() {
		project = GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(project, "go.mod"), []byte("module example.com/demo\n\ngo 1.22\n"), 0o600)).To(Succeed())
		plugin = main.NewStackDetectorPlugin()
	})

	DescribeTable("detect analyzes the requested directory",
		func(buildReq func() sdk.Request) {
			var (
				resp sdk.Response
				err  error
			)
			output := captureStdout(func() {
				resp, err = sdktest.RunProvider(context.Background(), plugin, buildReq())
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(ContainSubstring("Detecting development stack in: " + project))
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Item).To(Equal(project))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))

			var data main.DetectResult
			Expect(json.Unmarshal(resp.Results[0].Data, &data)).To(Succeed())
			Expect(data.ProjectPath).To(Equal(project))
			Expect(data.Technologies).NotTo(BeEmpty())
			Expect(data.Technologies[0].Name).To(Equal("Go"))
		},
		Entry("with settings.path", func() sdk.Request {
			return sdktest.NewRequest("detect").Settings(main.StackDetectorSettings{Path: project}).Build()
		}),
		Entry("with item.path", func() sdk.Request {
			return sdktest.NewRequest("detect").Item(main.StackDetectorItem{Path: project}).Build()
		}),
		Entry("with item.id", func() sdk.Request {
			return sdktest.NewRequest("detect").Item(main.StackDetectorItem{PackagesItem: sdk.PackagesItem{ID: project}}).Build()
		}),
		Entry("with item.packages positional fallback", func() sdk.Request {
			return sdktest.NewRequest("detect").Item(main.StackDetectorItem{PackagesItem: sdk.PackagesItem{Packages: []string{project}}}).Build()
		}),
	)

	It("batches multiple project directories into per-item results", func() {
		other := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(other, "Cargo.toml"), []byte("[package]\nname = \"demo\"\n"), 0o600)).To(Succeed())

		req := sdktest.NewRequest("detect").
			Item(main.StackDetectorItem{Path: project}).
			Item(main.StackDetectorItem{Path: other}).
			Build()

		var (
			resp sdk.Response
			err  error
		)
		_ = captureStdout(func() {
			resp, err = sdktest.RunProvider(context.Background(), plugin, req)
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))

		var first, second main.DetectResult
		Expect(json.Unmarshal(resp.Results[0].Data, &first)).To(Succeed())
		Expect(json.Unmarshal(resp.Results[1].Data, &second)).To(Succeed())
		Expect(first.ProjectPath).To(Equal(project))
		Expect(first.Technologies[0].Name).To(Equal("Go"))
		Expect(second.ProjectPath).To(Equal(other))
		Expect(second.Technologies[0].Name).To(Equal("Rust"))
	})

	It("honors dry_run and returns StatusPlanned with structured data", func() {
		req := sdktest.NewRequest("detect").
			Item(main.StackDetectorItem{Path: project}).
			DryRun(true).
			Build()

		var (
			resp sdk.Response
			err  error
		)
		output := captureStdout(func() {
			resp, err = sdktest.RunProvider(context.Background(), plugin, req)
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(BeEmpty())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))

		var data main.DetectResult
		Expect(json.Unmarshal(resp.Results[0].Data, &data)).To(Succeed())
		Expect(data.ProjectPath).To(Equal(project))
	})

	It("returns a failed result and non-zero exit for a non-existent directory", func() {
		missing := filepath.Join(project, "does-not-exist")
		req := sdktest.NewRequest("detect").Settings(main.StackDetectorSettings{Path: missing}).Build()

		resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, req, nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(exitCode).NotTo(Equal(0))
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
		Expect(resp.Results[0].Error).To(ContainSubstring("cannot access directory"))
	})
})
