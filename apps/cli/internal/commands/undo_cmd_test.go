package commands

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/setupundo"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Undo command partial failures", func() {
	It("reports a preserved clone even when another setup change cannot be restored", func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		clone := filepath.Join(home, ".oh-my-zsh")
		plugin := filepath.Join(clone, "custom", "plugins", "mine", "mine.plugin.zsh")
		Expect(os.MkdirAll(filepath.Dir(plugin), 0o700)).To(Succeed())
		Expect(os.WriteFile(plugin, []byte("user plugin\n"), 0o600)).To(Succeed())
		revision := "6010fb6260f359e71d99ba25f05f9215809b3ed2"
		Expect(os.WriteFile(filepath.Join(clone, setupundo.OhMyZshMarker), []byte(setupundo.OhMyZshMarkerContent(revision)), 0o600)).To(Succeed())

		aliases := filepath.Join(home, ".local", "share", "devex", "defaults", "zsh", "aliases")
		Expect(os.MkdirAll(filepath.Dir(aliases), 0o700)).To(Succeed())
		Expect(os.WriteFile(aliases, []byte("bundled aliases\n"), 0o600)).To(Succeed())
		target, err := filepath.EvalSymlinks(aliases)
		Expect(err).NotTo(HaveOccurred())
		changes := []setupundo.Change{
			{Kind: setupundo.KindCreatedFile, Description: "Created bundled Zsh aliases", Path: aliases, Root: filepath.Dir(aliases), Checksum: fmt.Sprintf("%x", sha256.Sum256([]byte("bundled aliases\n"))), Target: target},
			{Kind: setupundo.KindOhMyZsh, Description: "Oh My Zsh clone", Path: clone, Value: revision},
		}
		encoded, err := setupundo.Encode(changes)
		Expect(err).NotTo(HaveOccurred())
		base := devexpaths.ForHome(home).Config
		manager := undo.NewUndoManager(base)
		Expect(os.MkdirAll(filepath.Join(base, "config"), 0o750)).To(Succeed())
		operation, err := manager.RecordOperation(setupundo.Operation, "devex setup", "", map[string]interface{}{setupundo.MetadataKey: encoded})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(aliases, []byte("user customization\n"), 0o600)).To(Succeed())

		var undoErr error
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			undoErr = undoSpecificOperation(context.Background(), manager, operation.ID, true)
		})

		Expect(undoErr).To(MatchError(ContainSubstring("changed after setup")))
		asides, err := filepath.Glob(clone + ".devex-undo-*")
		Expect(err).NotTo(HaveOccurred())
		Expect(asides).To(HaveLen(1))
		aside := filepath.Join(asides[0], ".oh-my-zsh")
		Expect(output).To(ContainSubstring(aside))
		Expect(filepath.Join(aside, "custom", "plugins", "mine", "mine.plugin.zsh")).To(BeAnExistingFile())
	})
})

var _ = Describe("Undo history storage", func() {
	It("stores history in state, ignores legacy config garbage, lists via devex undo --list, and restores the config backup", func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		dirs := devexpaths.ForHome(home)

		configDir := filepath.Join(dirs.Config, "config")
		Expect(os.MkdirAll(configDir, 0o750)).To(Succeed())
		customFile := filepath.Join(configDir, "custom.yaml")
		Expect(os.WriteFile(customFile, []byte("before: true\n"), 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(configDir, undo.UndoHistoryFile), []byte("{not json"), 0o600)).To(Succeed())

		manager := undo.NewUndoManager(dirs.Config)
		op, err := manager.RecordOperation("config-change", "edit custom", "custom", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Join(dirs.State, undo.UndoHistoryFile)).To(BeAnExistingFile())

		Expect(os.WriteFile(customFile, []byte("after: true\n"), 0o600)).To(Succeed())

		var listErr error
		listOutput := sdktest.CaptureStdout(GinkgoT(), func() {
			cmd := NewUndoCmd(mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home})
			cmd.SetArgs([]string{"--list"})
			listErr = cmd.Execute()
		})
		Expect(listErr).NotTo(HaveOccurred())
		Expect(listOutput).To(ContainSubstring(op.ID))
		Expect(listOutput).To(ContainSubstring("edit custom"))

		result, err := undoNewest(manager, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Success).To(BeTrue())
		Expect(result.RestoredFrom).To(Equal("backup"))

		restored, err := os.ReadFile(customFile)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(restored)).To(Equal("before: true\n"))
	})

	DescribeTable("prints an empty list in a format a program can read", func(format string) {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		var err error
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			cmd := NewUndoCmd(mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home})
			cmd.SetArgs([]string{"--list", "--format", format})
			err = cmd.Execute()
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.TrimSpace(output)).To(Equal("[]"))
	}, Entry("JSON", "json"), Entry("YAML", "yaml"))
})

// undoNewest undoes the newest operation, as `devex undo` does.
func undoNewest(manager *undo.UndoManager, force bool) (*undo.UndoResult, error) {
	last, err := manager.Last()
	if err != nil {
		return nil, err
	}
	return manager.UndoOperation(last.ID, force)
}
