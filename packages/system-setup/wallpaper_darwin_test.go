package main

import (
	"os"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("wallpaper and screen saver on a real Mac", func() {
	It("are set, read back and restored by macOS", func() {
		if os.Getenv("GITHUB_ACTIONS") != "true" {
			Skip("changes the wallpaper, so it only runs on a throwaway CI runner")
		}
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_DATA_DIR", home)
		plugin := NewSystemSetupPlugin()
		run := func(settings map[string]any) sdk.ResultStatus {
			GinkgoHelper()
			response, err := runSystemCommand(plugin, "wallpaper", settings)
			Expect(err).NotTo(HaveOccurred())
			Expect(response.Results).To(HaveLen(1))
			return response.Results[0].Status
		}
		records := func() []string {
			GinkgoHelper()
			found, err := filepath.Glob(filepath.Join(home, "backups", "system", "wallpaper-*.json"))
			Expect(err).NotTo(HaveOccurred())
			return found
		}
		config := filepath.Join(home, "config.yaml")
		configure := func(image, scaling string) {
			GinkgoHelper()
			Expect(os.WriteFile(config, []byte("wallpaper: {image: "+image+", scaling: "+scaling+", screensaver: Flurry}\n"), 0o600)).To(Succeed())
		}
		_, saver, err := plugin.runScreenSaver(GinkgoT().Context(), "Flurry")
		Expect(err).NotTo(HaveOccurred())
		Expect(saver).NotTo(BeElementOf("", "Flurry"))
		start, err := plugin.runWallpaper(GinkgoT().Context(), wallpaperRequest{})
		Expect(err).NotTo(HaveOccurred())

		configure("/System/Library/Desktop Pictures/Solid Colors/Teal.png", "fit")
		Expect(run(map[string]any{"config": config})).To(Equal(sdk.StatusPlanned))
		Expect(records()).To(BeEmpty())
		Expect(run(map[string]any{"config": config, "apply": true})).To(Equal(sdk.StatusInstalled))
		Expect(run(map[string]any{"config": config, "apply": true})).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(records()).To(HaveLen(1))
		record := records()[0]
		for _, scaling := range []string{"stretch", "center", "fill"} {
			configure("/System/Library/Desktop Pictures/Solid Colors/Teal.png", scaling)
			Expect(run(map[string]any{"config": config, "apply": true})).To(Equal(sdk.StatusInstalled), scaling)
		}

		Expect(run(map[string]any{"restore": record})).To(Equal(sdk.StatusInstalled))
		end, err := plugin.runWallpaper(GinkgoT().Context(), wallpaperRequest{})
		Expect(err).NotTo(HaveOccurred())
		Expect(end.Displays).To(Equal(start.Displays))
		_, restored, err := plugin.runScreenSaver(GinkgoT().Context(), "Flurry")
		Expect(err).NotTo(HaveOccurred())
		Expect(restored).To(Equal(saver))

		Expect(os.WriteFile(config, []byte("wallpaper: {screensaver: Nonsense Name}\n"), 0o600)).To(Succeed())
		_, err = runSystemCommand(plugin, "wallpaper", map[string]any{"config": config, "apply": true})
		Expect(err).To(MatchError(ContainSubstring("no screen saver named")))

		configure("/etc/hosts", "fill")
		_, err = runSystemCommand(plugin, "wallpaper", map[string]any{"config": config, "apply": true})
		Expect(err).To(MatchError(ContainSubstring("as an image")))
	})
})
