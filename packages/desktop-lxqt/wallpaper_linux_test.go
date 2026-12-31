package main

import (
	"bufio"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
)

// The desktop and the CLI client need the same executable identity in /proc.
// Run a private copy of this test binary in both roles.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) != "pcmanfm-qt" {
		os.Exit(m.Run())
	}
	if os.Args[1] == "--desktop" {
		fmt.Println("ready")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	switch os.Getenv("TEST_DESKTOP_RESULT") {
	case "silent":
		return
	case "error":
		os.Exit(42)
	}
	if len(os.Args) != 6 || os.Args[1] != "--profile=lxqt" || os.Args[2] != "--set-wallpaper" || os.Args[4] != "--wallpaper-mode" {
		os.Exit(2)
	}
	path := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(os.Args[3])
	profile := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "pcmanfm-qt/lxqt/settings.conf")
	data := "[Desktop]\nWallpaper=" + path + "\nWallpaperMode=" + os.Args[5] + "\n[Other]\nMine=true\n"
	if os.WriteFile(profile, []byte(data), 0o600) != nil {
		os.Exit(3)
	}
}

func startDesktop(ctx SpecContext, profile string) {
	path, err := exec.LookPath("pcmanfm-qt")
	Expect(err).NotTo(HaveOccurred())
	self, err := os.Executable()
	Expect(err).NotTo(HaveOccurred())
	binary, err := fs.ReadFile(os.DirFS(filepath.Dir(self)), filepath.Base(self))
	Expect(err).NotTo(HaveOccurred())
	Expect(os.WriteFile(path, binary, 0o600)).To(Succeed())
	cmd := exec.CommandContext(ctx, "/usr/bin/pcmanfm-qt", "--desktop", "--profile="+profile)
	cmd.Path = path
	input, err := cmd.StdinPipe()
	Expect(err).NotTo(HaveOccurred())
	output, err := cmd.StdoutPipe()
	Expect(err).NotTo(HaveOccurred())
	Expect(cmd.Start()).To(Succeed())
	DeferCleanup(func() { _ = input.Close(); _ = cmd.Wait() })
	ready, err := bufio.NewReader(output).ReadString('\n')
	Expect(err).NotTo(HaveOccurred())
	Expect(ready).To(Equal("ready\n"))
}

var _ = Describe("PCManFM-Qt's running profile", func() {
	var image, profile string
	const old = "[Desktop]\n; comment\nWallpaperMode=none\nWallpaper=/before\n[Other]\nMine=true\n"
	BeforeEach(func() {
		sdktest.NewRecorder(GinkgoT(), lxqtFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "LXQt")
		image = imageFile(GinkgoT().TempDir())
		profile = filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "pcmanfm-qt/lxqt/settings.conf")
		settingsfiletest.Write(map[string]string{profile: old})
	})
	It("ignores a matching process that exited before its arguments could be read", func() {
		proc := GinkgoT().TempDir()
		exe, err := exec.LookPath("pcmanfm-qt")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Mkdir(filepath.Join(proc, "123"), 0o700)).To(Succeed())
		Expect(os.Symlink(exe, filepath.Join(proc, "123", "exe"))).To(Succeed())
		running, err := scanProfiles(proc)
		Expect(err).NotTo(HaveOccurred())
		Expect(running).To(BeFalse())
	})
	It("does not send the wallpaper to another profile even without DISPLAY", func(ctx SpecContext) {
		startDesktop(ctx, "other")
		_, err := runLXQt(NewLXQtPlugin(), "set-background", nil, LXQtItem{Path: image})
		Expect(err).To(MatchError(ContainSubstring("another profile")))
		Expect(settingsfiletest.Read(profile)).To(Equal(old))
	})
	DescribeTable("verifies the live rewrite and saves the original just once", func(ctx SpecContext, name, display string) {
		GinkgoT().Setenv("DISPLAY", display)
		startDesktop(ctx, "lxqt")
		path := filepath.Join(filepath.Dir(image), name)
		Expect(os.Rename(image, path)).To(Succeed())
		response, err := runLXQt(NewLXQtPlugin(), "set-background", nil, LXQtItem{Path: path})
		Expect(err).NotTo(HaveOccurred())
		change := response.Results[0].Changes[0]
		Expect(settingsfiletest.Copies(profile)).To(HaveLen(1))
		Expect(change.Detail).To(HaveKey("backup"))
		Expect(settingsfiletest.Read(change.Detail["backup"].(string))).To(Equal(old))
		Expect(settingsfiletest.Read(profile)).To(And(ContainSubstring("Mine=true"), ContainSubstring("WallpaperMode=stretch"), Not(ContainSubstring("; comment"))))
	}, Entry("one safety copy", "simple.png", ":99"), Entry("client with no display", "live.png", ""), Entry("Qt quote", `a"b.png`, ":99"), Entry("Qt backslash", `a\b.png`, ":99"))

	It("fails on a silent or unsuccessful native client", func(ctx SpecContext) {
		startDesktop(ctx, "lxqt")
		for result, want := range map[string]string{"silent": "did not save", "error": "exit status 42"} {
			GinkgoT().Setenv("TEST_DESKTOP_RESULT", result)
			_, err := runLXQt(NewLXQtPlugin(), "set-background", nil, LXQtItem{Path: image})
			Expect(err).To(MatchError(ContainSubstring(want)))
		}
	})
	It("stops before replacing any folder while the desktop is running", func(ctx SpecContext) {
		plugin := NewLXQtPlugin()
		resp, err := runLXQt(plugin, "backup", nil)
		Expect(err).NotTo(HaveOccurred())
		file := resp.Results[0].Changes[0].Name
		startDesktop(ctx, "lxqt")
		settingsfiletest.Write(map[string]string{profile: "later"})
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		output := sdktest.CaptureStdout(GinkgoT(), func() { _, err = runLXQt(plugin, "restore", &LXQtSettings{BackupFile: file}) })
		Expect(output).NotTo(ContainSubstring("Continue?"))
		Expect(err).To(MatchError(ContainSubstring("pcmanfm-qt --quit")))
		Expect(settingsfiletest.Read(profile)).To(Equal("later"))
		entries, err := os.ReadDir(filepath.Dir(file))
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(HaveLen(1))
	})
})
