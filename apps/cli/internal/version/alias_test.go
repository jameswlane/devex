package version_test

import (
	"io/fs"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/version"
)

var _ = Describe("YAML references in migrations", func() {
	var base, dir string
	var vm *version.VersionManager
	BeforeEach(func() {
		base = GinkgoT().TempDir()
		dir = filepath.Join(base, "config")
		vm = version.NewVersionManager(base)
	})
	const shared = "a: &x 1\nb: *x\n"
	const anchor = "a: &base {k: 1, nested: {x: 1, keep: 9}}\n"
	const merged = anchor + "b: {<<: *base, extra: 3}\n"
	DescribeTable("leaves unedited values independent", func(input, edit, expected string) {
		writeFile(dir, "x.yaml", input)
		writeMigration(base, "step.json", `{"from_version":"dev","to_version":"1","changes":[`+edit+`]}`)
		Expect(vm.MigrateTo("1")).To(Succeed())
		data, err := fs.ReadFile(os.DirFS(dir), "x.yaml")
		Expect(err).NotTo(HaveOccurred())
		var got, want map[string]any
		Expect(yaml.Unmarshal(data, &got)).To(Succeed(), string(data))
		Expect(yaml.Unmarshal([]byte(expected), &want)).To(Succeed())
		Expect(got).To(Equal(want))
	},
		Entry("remove an anchor", shared, `{"type":"remove","path":"x:a"}`, "b: 1"),
		Entry("modify an anchor", shared, `{"type":"modify","path":"x:a","new_value":2}`, "a: 2\nb: 1"),
		Entry("move an anchor after its use", shared+"box: {}\n", `{"type":"rename","path":"x:a","new_value":"box.a"}`, "b: 1\nbox: {a: 1}"),
		Entry("edit a nested alias", "a: &base {k: 1}\nb: *base\n", `{"type":"modify","path":"x:b.k","new_value":2}`, "a: {k: 1}\nb: {k: 2}"),
		Entry("remove an inherited key", merged, `{"type":"remove","path":"x:b.k"}`, anchor+"b: {nested: {x: 1, keep: 9}, extra: 3}\n"),
		Entry("rename an inherited key", merged, `{"type":"rename","path":"x:b.k","new_value":"b.moved"}`, anchor+"b: {nested: {x: 1, keep: 9}, moved: 1, extra: 3}\n"),
		Entry("modify an inherited nested key", merged, `{"type":"modify","path":"x:b.nested.x","new_value":2}`, anchor+"b: {k: 1, nested: {x: 2, keep: 9}, extra: 3}\n"),
		Entry("prefer explicit then earlier merged values without aliases", "b: {<<: [{k: 1, v: 2, gone: 0}, {k: 3, v: 4}], v: 5}", `{"type":"remove","path":"x:b.gone"}`, "b: {k: 1, v: 5}"),
		Entry("keep merged keys", "a: &base {k: 1}\nb: {<<: *base, extra: 3}\n", `{"type":"modify","path":"x:a.k","new_value":2}`, "a: {k: 2}\nb: {k: 1, extra: 3}"))
	DescribeTable("rejects invalid mappings", func(content, problem string) {
		writeFile(dir, "x.yaml", content)
		writeMigration(base, "step.json", `{"from_version":"dev","to_version":"1","changes":[{"type":"modify","path":"x:a","new_value":2}]}`)
		Expect(vm.MigrateTo("1")).To(MatchError(And(ContainSubstring("x.yaml"), ContainSubstring(problem), ContainSubstring("nothing was changed"))))
		Expect(fs.ReadFile(os.DirFS(dir), "x.yaml")).To(Equal([]byte(content)))
		Expect(vm.ListVersions()).To(BeEmpty())
	}, Entry("duplicate keys", "a: 1\na: 2\n", "already defined"), Entry("self-containing anchor", "a: &x {child: *x}\n", "contains itself"))
})
