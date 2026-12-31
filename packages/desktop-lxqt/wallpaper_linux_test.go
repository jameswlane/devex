package main

import (
	"bufio"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
)

var _ = Describe("PCManFM-Qt's running profile", func() {
	It("does not send the wallpaper to another profile", func(ctx SpecContext) {
		sdktest.NewRecorder(GinkgoT(), lxqtFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "LXQt")
		GinkgoT().Setenv("DISPLAY", ":99")
		path, err := exec.LookPath("pcmanfm-qt")
		Expect(err).NotTo(HaveOccurred())
		// A private executable lets the test stand in for an already running
		// desktop without matching any other instance of the shell.
		shell, err := fs.ReadFile(os.DirFS("/bin"), "sh")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(path, shell, 0o600)).To(Succeed())
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `exec pcmanfm-qt -c 'echo ready; read -r stop' desktop --profile=other`)
		input, err := cmd.StdinPipe()
		Expect(err).NotTo(HaveOccurred())
		output, err := cmd.StdoutPipe()
		Expect(err).NotTo(HaveOccurred())
		Expect(cmd.Start()).To(Succeed())
		DeferCleanup(func() { _ = input.Close(); _ = cmd.Wait() })
		ready, err := bufio.NewReader(output).ReadString('\n')
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(Equal("ready\n"))
		_, err = runLXQt(NewLXQtPlugin(), "set-background", nil, LXQtItem{Path: imageFile(GinkgoT().TempDir())})
		Expect(err).To(MatchError(ContainSubstring("another profile")))
	})
	It("preserves the user's settings when the running desktop rewrites the entire file", func() {
		sdktest.NewRecorder(GinkgoT(), lxqtFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "LXQt")
		GinkgoT().Setenv("DISPLAY", ":99")
		image := imageFile(GinkgoT().TempDir())
		profile := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "pcmanfm-qt/lxqt/settings.conf")
		const old = "[Desktop]\n; comment\nWallpaperMode=none\nWallpaper=/before\n[Other]\nMine=true\n"
		settingsfiletest.Write(map[string]string{profile: old})
		binary, err := exec.LookPath("pcmanfm-qt")
		Expect(err).NotTo(HaveOccurred())
		const script = `#!/bin/sh
printf '[Desktop]\nWallpaper=%s\nWallpaperMode=%s\n' "$3" "$5" >"$XDG_CONFIG_HOME/pcmanfm-qt/lxqt/settings.conf"
`
		Expect(os.WriteFile(binary, []byte(script), 0o600)).To(Succeed())
		response, err := runLXQt(NewLXQtPlugin(), "set-background", nil, LXQtItem{Path: image})
		Expect(err).NotTo(HaveOccurred())
		change := response.Results[0].Changes[0]
		Expect(change.Detail).To(HaveKey("backup"))
		Expect(settingsfiletest.Read(change.Detail["backup"].(string))).To(Equal(old))
		Expect(settingsfiletest.Read(profile)).To(Equal("[Desktop]\n; comment\nWallpaperMode=stretch\nWallpaper=" + image + "\n[Other]\nMine=true\n"))
	})
})
