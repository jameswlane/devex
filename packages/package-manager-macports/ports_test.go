package main

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Port names", func() {
	DescribeTable("splits the variants off and sorts them",
		func(pkg, name, canonical string, args []string) {
			spec, err := parsePortSpec(pkg)
			Expect(err).NotTo(HaveOccurred())
			Expect(spec.name).To(Equal(name))
			Expect(spec.String()).To(Equal(canonical))
			Expect(spec.args()).To(Equal(args))
		},
		Entry("no variants", "git", "git", "git", []string{"git"}),
		Entry("one variant", "vim+python312", "vim", "vim+python312", []string{"vim", "+python312"}),
		Entry("variants in another order and twice", "vim+ruby+huge+ruby", "vim", "vim+huge+ruby", []string{"vim", "+huge+ruby"}),
		Entry("a hyphen and a plus in the name", "dvd+rw-tools", "dvd+rw-tools", "dvd+rw-tools", []string{"dvd+rw-tools"}),
		Entry("a name that ends in plus signs", "libsigc++", "libsigc++", "libsigc++", []string{"libsigc++"}),
		Entry("a version in the name", "py312-numpy", "py312-numpy", "py312-numpy", []string{"py312-numpy"}),
		Entry("a name like a set of ports", "all-repository-fonts", "all-repository-fonts", "all-repository-fonts", []string{"all-repository-fonts"}),
	)

	DescribeTable("rejects what port would read as something else",
		func(pkg, message string) {
			_, err := parsePortSpec(pkg)
			Expect(err).To(MatchError(ContainSubstring(message)))
		},
		Entry("a space before the variant", "vim +python312", "such as vim+python312"),
		Entry("a variant alone", "+python312", "such as vim+python312"),
		Entry("a version", "vim@9.1.0_0", "a version or a -variant is not supported"),
		Entry("an option", "--force", "invalid MacPorts port"),
		Entry("a glob", "py*", "invalid MacPorts port"),
		Entry("a path", "editors/vim", "invalid MacPorts port"),
		Entry("a selector", "name:vim", "invalid MacPorts port"),
		Entry("a setting", "prefix=/tmp", "invalid MacPorts port"),
		Entry("an empty name", "", "invalid MacPorts port"),
		Entry("every port", "all", "as a set of ports"),
		Entry("every installed port", "Installed", "as a set of ports"),
		Entry("every outdated port with a variant", "outdated+universal", "as a set of ports"),
		Entry("an operator", "not", "as a set of ports"),
	)
})

var _ = Describe("Finding an executable", func() {
	It("takes the installer's path before PATH, and skips what it cannot run", func() {
		newRecorder("port")
		onPath, err := findPort()
		Expect(err).NotTo(HaveOccurred())

		plain := filepath.Join(GinkgoT().TempDir(), "port")
		Expect(os.WriteFile(plain, nil, 0o600)).To(Succeed())
		portPaths = []string{plain}
		Expect(findPort()).To(Equal(onPath))

		Expect(os.Chmod(plain, 0o700)).To(Succeed()) // #nosec G302 -- a fake executable
		Expect(findPort()).To(Equal(plain))
	})
})
