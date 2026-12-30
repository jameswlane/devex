package records_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jameswlane/devex/apps/cli/internal/state/records"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestRecords(t *testing.T) { RegisterFailHandler(Fail); RunSpecs(t, "Records suite") }

var _ = Describe("Records", func() {
	var home, dir string

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_STATE_DIR", filepath.Join(home, "state"))
		dir = records.Dir(home, "kind")
	})

	It("saves, replaces and removes one record per application, whatever the name's case", func() {
		Expect(dir).To(Equal(filepath.Join(home, "state", "kind")))
		var got []string
		Expect(records.Load(home, dir, "App", &got)).To(BeFalse())
		Expect(records.Remove(home, dir, "App")).To(Succeed())
		Expect(filepath.Dir(dir)).NotTo(BeADirectory())

		Expect(records.Save(home, dir, "App", []string{"a"})).To(Succeed())
		Expect(records.Save(home, dir, "app", []string{"b"})).To(Succeed())
		Expect(records.Load(home, dir, "APP", &got)).To(BeTrue())
		Expect(got).To(Equal([]string{"b"}))
		Expect(os.ReadDir(dir)).To(HaveLen(1))

		Expect(records.Remove(home, dir, "aPP")).To(Succeed())
		Expect(records.Load(home, dir, "app", &got)).To(BeFalse())
	})

	It("reports a record it can't use", func() {
		Expect(records.Save(home, dir, "app", "text")).To(Succeed())
		_, err := records.Load(home, dir, "app", &[]string{})
		Expect(err).To(HaveOccurred())
		Expect(records.Save(home, dir, "app", make(chan int))).NotTo(Succeed())

		file := filepath.Join(home, "file")
		Expect(os.WriteFile(file, nil, 0o600)).To(Succeed())
		Expect(records.Save(home, filepath.Join(file, "kind"), "app", "text")).NotTo(Succeed())
		Expect(records.Save(home, file, "app", "text")).NotTo(Succeed())
	})
})
