package undo_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/setupundo"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
)

var _ = Describe("Setup undo under sudo", func() {
	var (
		rootHome  string
		aliceHome string
		targetUID int
		targetGID int
	)

	// simulateUserChild runs undo.RunSetupUndoHelper as a non-elevated alice
	// child process, verifying that the parent switched to alice.
	simulateUserChild := func(extraPathDir string, onPlan func(sdk.ExecutionPlan)) func() {
		return testhelper.FakePrivilegeAdapterInstall(func(ctx context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
			Expect(plan.SwitchUser).To(BeTrue())
			Expect(plan.IntendedUser).NotTo(BeNil())
			Expect(plan.IntendedUser.Username).To(Equal("alice"))
			if onPlan != nil {
				onPlan(plan)
			}

			// Inside the child process, DevEx runs as non-elevated alice.
			origResolver := sdk.NewPrivilegeResolver
			origHome := os.Getenv("HOME")
			origPath := os.Getenv("PATH")
			defer func() {
				sdk.NewPrivilegeResolver = origResolver
				_ = os.Setenv("HOME", origHome)
				_ = os.Setenv("PATH", origPath)
			}()
			sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
				return sdk.PrivilegeResolver{
					Elevated: false,
					Getenv:   os.Getenv,
					CurrentUser: func() (*user.User, error) {
						return &user.User{
							Username: "alice",
							Uid:      fmt.Sprintf("%d", targetUID),
							Gid:      fmt.Sprintf("%d", targetGID),
							HomeDir:  aliceHome,
						}, nil
					},
				}
			}
			Expect(os.Setenv("HOME", aliceHome)).To(Succeed())
			if extraPathDir != "" {
				Expect(os.Setenv("PATH", extraPathDir+string(os.PathListSeparator)+origPath)).To(Succeed())
			}

			handled, err := undo.RunSetupUndoHelper(ctx, plan.Args, streams.Stdin, streams.Stdout, streams.Stderr)
			Expect(handled).To(BeTrue())
			return err
		})
	}

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("Unix sudo elevation does not apply on Windows")
		}
		rootHome = GinkgoT().TempDir()
		aliceHome = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), rootHome)

		targetUID = os.Geteuid() + 100
		targetGID = os.Getegid() + 100
		DeferCleanup(testhelper.FakeSudo(rootHome, aliceHome, "alice", targetUID, targetGID))
	})

	It("restores shell-rc, oh-my-zsh, and created-file changes in the invoking user's home as that user (#1293)", func() {
		zshrc := filepath.Join(aliceHome, ".zshrc")
		original := "export EDITOR=vim\n"
		Expect(os.WriteFile(zshrc, []byte(original), 0o600)).To(Succeed())
		_, err := managed.Apply(zshrc, []string{`source "$HOME/.local/share/devex/defaults/zsh/rc"`})
		Expect(err).NotTo(HaveOccurred())
		resolvedZshrc, err := filepath.EvalSymlinks(zshrc)
		Expect(err).NotTo(HaveOccurred())

		omzDir := filepath.Join(aliceHome, ".oh-my-zsh")
		revision := strings.Repeat("a", 40)
		Expect(os.MkdirAll(omzDir, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(omzDir, setupundo.OhMyZshMarker), []byte(setupundo.OhMyZshMarkerContent(revision)), 0o600)).To(Succeed())

		defaultsRoot := filepath.Join(devexpaths.ForHome(aliceHome).Data, "defaults", "zsh")
		Expect(os.MkdirAll(defaultsRoot, 0o700)).To(Succeed())
		createdFile := filepath.Join(defaultsRoot, "rc")
		createdContent := []byte("# bundled default\n")
		Expect(os.WriteFile(createdFile, createdContent, 0o600)).To(Succeed())
		resolvedCreated, err := filepath.EvalSymlinks(createdFile)
		Expect(err).NotTo(HaveOccurred())

		changes := []setupundo.Change{
			{Kind: setupundo.KindShellRC, Description: "DevEx block in " + zshrc, Path: zshrc, Existed: true, Target: resolvedZshrc},
			{Kind: setupundo.KindOhMyZsh, Description: "Oh My Zsh clone " + omzDir, Path: omzDir, Value: revision},
			{Kind: setupundo.KindCreatedFile, Description: "Created " + createdFile, Path: createdFile, Root: defaultsRoot, Target: resolvedCreated, Checksum: fmt.Sprintf("%x", sha256.Sum256(createdContent))},
		}
		encoded, err := setupundo.Encode(changes)
		Expect(err).NotTo(HaveOccurred())

		configDir := devexpaths.ForHome(aliceHome).Config
		um := undo.NewUndoManager(configDir)
		op, err := um.RecordOperation(setupundo.Operation, "devex setup: 3 system changes", "", map[string]interface{}{
			setupundo.MetadataKey: encoded,
		})
		Expect(err).NotTo(HaveOccurred())

		childInvoked := false
		DeferCleanup(simulateUserChild("", func(_ sdk.ExecutionPlan) { childInvoked = true }))

		res, err := um.UndoOperation(op.ID, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(childInvoked).To(BeTrue())
		Expect(res.Success).To(BeTrue())
		Expect(res.Message).To(ContainSubstring("Moved DevEx-created Oh My Zsh"))

		Expect(os.ReadFile(zshrc)).To(Equal([]byte(original)))
		Expect(omzDir).NotTo(BeADirectory())
		Expect(createdFile).NotTo(BeAnExistingFile())
		Expect(os.ReadDir(rootHome)).To(BeEmpty())
	})

	It("preserves child messages when one setup change fails to restore", func() {
		omzDir := filepath.Join(aliceHome, ".oh-my-zsh")
		revision := strings.Repeat("b", 40)
		Expect(os.MkdirAll(omzDir, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(omzDir, setupundo.OhMyZshMarker), []byte(setupundo.OhMyZshMarkerContent(revision)), 0o600)).To(Succeed())

		changes := []setupundo.Change{
			{Kind: setupundo.KindOhMyZsh, Description: "Oh My Zsh clone " + omzDir, Path: omzDir, Value: revision},
			{Kind: setupundo.KindShellRC, Description: "bad rc", Path: "/etc/passwd"},
		}
		encoded, err := setupundo.Encode(changes)
		Expect(err).NotTo(HaveOccurred())

		configDir := devexpaths.ForHome(aliceHome).Config
		um := undo.NewUndoManager(configDir)
		op, err := um.RecordOperation(setupundo.Operation, "devex setup: 2 system changes", "", map[string]interface{}{
			setupundo.MetadataKey: encoded,
		})
		Expect(err).NotTo(HaveOccurred())

		DeferCleanup(simulateUserChild("", nil))

		res, err := um.UndoOperation(op.ID, true)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("not a shell rc file in " + aliceHome))
		Expect(res.Message).To(ContainSubstring("Moved DevEx-created Oh My Zsh"))
		Expect(os.ReadDir(rootHome)).To(BeEmpty())
	})

	It("runs gsettings undo as the invoking user rather than root", func() {
		binDir := GinkgoT().TempDir()
		logFile := filepath.Join(GinkgoT().TempDir(), "gsettings.log")
		fakeGSettings := filepath.Join(binDir, "gsettings")
		script := fmt.Sprintf("#!/bin/sh\nprintf 'HOME=%%s ARGS=%%s\\n' \"$HOME\" \"$*\" >> %q\n", logFile)
		Expect(os.WriteFile(fakeGSettings, []byte(script), 0o755)).To(Succeed())

		changes := []setupundo.Change{
			{
				Kind:        setupundo.KindGSettings,
				Description: "GNOME org.gnome.desktop.interface color-scheme",
				Schema:      "org.gnome.desktop.interface",
				Key:         "color-scheme",
				Value:       "'default'",
			},
		}
		encoded, err := setupundo.Encode(changes)
		Expect(err).NotTo(HaveOccurred())

		configDir := devexpaths.ForHome(aliceHome).Config
		um := undo.NewUndoManager(configDir)
		op, err := um.RecordOperation(setupundo.Operation, "devex setup: 1 system changes", "", map[string]interface{}{
			setupundo.MetadataKey: encoded,
		})
		Expect(err).NotTo(HaveOccurred())

		childInvoked := false
		DeferCleanup(simulateUserChild(binDir, func(_ sdk.ExecutionPlan) { childInvoked = true }))

		res, err := um.UndoOperation(op.ID, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(childInvoked).To(BeTrue())
		Expect(res.Success).To(BeTrue())

		logged, err := os.ReadFile(logFile)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(logged)).To(Equal(fmt.Sprintf("HOME=%s ARGS=set org.gnome.desktop.interface color-scheme 'default'\n", aliceHome)))
		Expect(os.ReadDir(rootHome)).To(BeEmpty())
	})
})
