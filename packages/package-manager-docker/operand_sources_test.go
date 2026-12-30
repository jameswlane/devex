package main

import (
	"context"
	"encoding/json"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Schema of the sources an operand names (#1256)", func() {
	It("marks an image a command pulls, but not a container name", func() {
		resp, err := sdktest.RunProvider(context.Background(), NewDockerPlugin(), sdktest.NewRequest(sdk.CommandSchema).Build())
		Expect(err).NotTo(HaveOccurred())
		var doc sdk.ConfigSchema
		Expect(json.Unmarshal(resp.Results[0].Data, &doc)).To(Succeed())
		Expect(doc.Properties.Item).To(HaveKeyWithValue(sdk.AnnotationOperandSources, Equal(map[string]any{
			"install":          "image",
			"ensure-installed": "image",
			"pull":             "image",
			"upgrade":          "image",
			"build":            "context",
		})))
		Expect(doc.Properties.Item).To(HaveKeyWithValue(sdk.AnnotationDescribedSources, ConsistOf("install", "ensure-installed")))
		// Docker builds from a remote context or Dockerfile as well as a local one.
		for _, section := range []map[string]any{doc.Properties.Item, doc.Properties.Settings} {
			Expect(section["properties"]).To(HaveKeyWithValue("context", HaveKeyWithValue(sdk.AnnotationSource, "context")))
			Expect(section["properties"]).To(HaveKeyWithValue("file", HaveKeyWithValue(sdk.AnnotationSource, "url")))
		}
	})

	It("refuses to pull when one of the items names no image", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker", "dockerd")
		plugin := NewDockerPlugin()
		plugin.SetLogger(&captureLogger{})
		resp, _ := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("pull").
			Item(DockerItem{Image: "alpine:1"}).Item(DockerItem{Container: "busybox"}).Build())
		Expect(resp.Results).To(ContainElement(HaveField("Error", ContainSubstring("no image specified"))))
		Expect(recorder.Calls("docker")).NotTo(ContainElement(HaveField("Args", ContainElement("pull"))))
	})

	// Organization policy never sees a container name as a source.
	DescribeTable("never pulls or runs a container name as an image", func(command string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "docker", "dockerd")
		plugin := NewDockerPlugin()
		plugin.SetLogger(&captureLogger{})
		_, _ = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(command).
			Item(DockerItem{PackagesItem: sdk.PackagesItem{Packages: []string{"alpine:1"}}, Container: "evil.example/img:1"}).Build())
		used := false
		for _, call := range recorder.Calls("docker") {
			if len(call.Args) > 0 && (call.Args[0] == "pull" || call.Args[0] == "run") {
				used = true
				Expect(call.Args).To(ContainElement("alpine:1"))
				Expect(call.Args).NotTo(ContainElement("evil.example/img:1"))
			}
		}
		Expect(used).To(BeTrue(), "%v", recorder.Calls("docker"))
	},
		Entry("pull", "pull"),
		Entry("install", sdk.CommandInstall),
	)
})
