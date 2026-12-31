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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
)

// Run a private copy of this test binary as the desktop and its CLI client.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) != "pcmanfm-qt" {
		os.Exit(m.Run())
	}
	if os.Args[1] == "--desktop" {
		fmt.Println("ready")
		_, _ = io.CopyN(io.Discard, os.Stdin, 1)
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
	DescribeTable("ignores a matching process that exited before its arguments could be read", func(empty bool) {
		proc := GinkgoT().TempDir()
		exe, err := exec.LookPath("pcmanfm-qt")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Mkdir(filepath.Join(proc, "123"), 0o700)).To(Succeed())
		Expect(os.Symlink(exe, filepath.Join(proc, "123", "exe"))).To(Succeed())
		if empty {
			settingsfiletest.Write(map[string]string{filepath.Join(proc, "123", "cmdline"): ""})
		}
		running, err := scanProfiles(proc)
		Expect(err).NotTo(HaveOccurred())
		Expect(running).To(BeFalse())
	}, Entry("missing cmdline", false), Entry("empty cmdline", true))
	DescribeTable("recognizes the running executable independently of PATH", func(name string, want bool) {
		proc := GinkgoT().TempDir()
		dir := filepath.Join(proc, "123")
		settingsfiletest.Write(map[string]string{filepath.Join(dir, "cmdline"): "pcmanfm-qt\x00--profile=lxqt\x00"})
		Expect(os.Symlink(filepath.Join("/opt/filemanager", name), filepath.Join(dir, "exe"))).To(Succeed())
		running, err := scanProfiles(proc)
		Expect(err).NotTo(HaveOccurred())
		Expect(running).To(Equal(want))
	}, Entry("other location", "pcmanfm-qt", true), Entry("upgraded", "pcmanfm-qt (deleted)", true), Entry("NixOS", ".pcmanfm-qt-wrapped", true), Entry("similar name", "my-pcmanfm-qt", false))
	It("refuses to preview a wallpaper change for another profile", func(ctx SpecContext) {
		startDesktop(ctx, "other")
		req := sdktest.NewRequest("set-background").DryRun(true).Item(LXQtItem{Path: image}).Build()
		_, err := sdktest.RunProvider(ctx, NewLXQtPlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("another profile")))
		Expect(settingsfiletest.Read(profile)).To(Equal(old))
		Expect(settingsfiletest.Copies(profile)).To(BeEmpty())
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
	It("checks again if the desktop starts while restore waits for an answer", func(ctx SpecContext) {
		archive, err := folders().Backup(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		settingsfiletest.Write(map[string]string{profile: "later"})
		input, answer, err := os.Pipe()
		Expect(err).NotTo(HaveOccurred())
		prompt, output, err := os.Pipe()
		Expect(err).NotTo(HaveOccurred())
		in, out := os.Stdin, os.Stdout
		os.Stdin, os.Stdout = input, output
		defer func() {
			os.Stdin, os.Stdout = in, out
			_ = input.Close()
			_ = answer.Close()
			_ = prompt.Close()
		}()
		done := make(chan error, 1)
		go func() {
			_, e := runLXQt(NewLXQtPlugin(), "restore", &LXQtSettings{BackupFile: archive})
			_ = output.Close()
			done <- e
		}()
		// A caller using pipes waits for the question before sending a reply.
		timer := time.AfterFunc(5*time.Second, func() { _ = answer.Close() })
		defer timer.Stop()
		_, err = bufio.NewReader(prompt).ReadString('?')
		Expect(err).NotTo(HaveOccurred())
		startDesktop(ctx, "lxqt")
		_, err = answer.WriteString("y\n")
		Expect(err).NotTo(HaveOccurred())
		Expect(<-done).To(MatchError(ContainSubstring("pcmanfm-qt --quit")))
		Expect(settingsfiletest.Read(profile)).To(Equal("later"))
	})
	DescribeTable("stops before replacing any folder while the desktop is running", func(ctx SpecContext, removed bool) {
		plugin := NewLXQtPlugin()
		resp, err := runLXQt(plugin, "backup", nil)
		Expect(err).NotTo(HaveOccurred())
		file := resp.Results[0].Changes[0].Name
		startDesktop(ctx, "lxqt")
		if removed {
			path, err := exec.LookPath("pcmanfm-qt")
			Expect(err).NotTo(HaveOccurred())
			Expect(os.Remove(path)).To(Succeed())
			GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		}
		settingsfiletest.Write(map[string]string{profile: "later"})
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		output := sdktest.CaptureStdout(GinkgoT(), func() { _, err = runLXQt(plugin, "restore", &LXQtSettings{BackupFile: file}) })
		Expect(output).NotTo(ContainSubstring("Continue?"))
		Expect(err).To(MatchError(ContainSubstring("pcmanfm-qt --quit")))
		Expect(settingsfiletest.Read(profile)).To(Equal("later"))
		entries, err := os.ReadDir(filepath.Dir(file))
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(HaveLen(1))
	}, Entry("installed", false), Entry("unlinked and missing from PATH", true))
})
