package main_test

import (
	"context"
	"fmt"
	"os/user"

	main "github.com/jameswlane/devex/packages/package-manager-flatpak"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// elevateUnderSudo makes the plugin see the process sudo leaves behind: root,
// with the invoking account in SUDO_USER. Call it after sdktest.NewRecorder,
// whose cleanup restores the original resolver.
func elevateUnderSudo(sudoUser string) {
	accounts := map[string]*user.User{
		"root":  {Username: "root", Uid: "0", Gid: "0", HomeDir: "/root"},
		"alice": {Username: "alice", Uid: "1000", Gid: "1000", HomeDir: "/home/alice"},
	}
	sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
		return sdk.PrivilegeResolver{
			Elevated:    true,
			CurrentUser: func() (*user.User, error) { return accounts["root"], nil },
			LookupUser: func(name string) (*user.User, error) {
				if account, ok := accounts[name]; ok {
					return account, nil
				}
				return nil, fmt.Errorf("unknown account %q", name)
			},
			Getenv: func(key string) string {
				if key == "SUDO_USER" {
					return sudoUser
				}
				return ""
			},
		}
	}
}

func asAlice(args ...string) []string {
	return append([]string{"-n", "-H", "-u", "alice", "--", "env", "HOME=/home/alice", "USER=alice", "LOGNAME=alice", "flatpak"}, args...)
}

var _ = Describe("Flatpak --user under sudo", func() {
	It("adds Flathub to the invoking user's installation, not root's", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		elevateUnderSudo("alice")

		_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), sdktest.NewRequest("add-flathub").Settings(map[string]any{"user": true}).Build())
		Expect(err).NotTo(HaveOccurred())

		Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{
			{Args: asAlice("remote-list", "--user", "--show-disabled", "--columns=name,url,options")},
			{Args: asAlice("remote-add", "--user", "flathub", flathubRepoURL)},
		}))
	})

	It("installs into the invoking user's installation with --scope=user", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		elevateUnderSudo("alice")

		_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), sdktest.NewRequest(sdk.CommandInstall).
			Item(sdk.PackagesItem{ID: "org.example.App", Packages: []string{"org.example.App"}}).
			Scope("user").
			Build())
		Expect(err).NotTo(HaveOccurred())

		Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{
			{Args: asAlice("list", "--app", "--user", "--columns=application,version")},
			{Args: asAlice("install", "--user", "-y", "org.example.App")},
		}))
	})

	It("does not skip an app that only root's user installation has", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", []string{"list", "--app", "--user", "--columns=application,version"}, sdktest.Response{Stdout: "org.example.App\n"})
		recorder.Script("sudo", asAlice("list", "--app", "--user", "--columns=application,version"), sdktest.Response{Stdout: ""})
		elevateUnderSudo("alice")

		resp, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), sdktest.NewRequest(sdk.CommandInstall).
			Item(sdk.PackagesItem{ID: "org.example.App", Packages: []string{"org.example.App"}}).
			Scope("user").
			Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(recorder.Calls("sudo")).To(ContainElement(sdktest.Call{Args: asAlice("install", "--user", "-y", "org.example.App")}))
	})

	It("checks the invoking user's installation for Flathub when choosing where to install", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}, sdktest.Response{Stdout: "fedora\n"})
		recorder.Script("flatpak", []string{"remote-list", "--user", "--show-disabled", "--columns=name,url,options"}, sdktest.Response{Stdout: "flathub\n"})
		recorder.Script("flatpak", []string{"remote-ls", "--user", "--all", "--columns=application", "flathub"}, sdktest.Response{Stdout: "org.example.App\n"})
		elevateUnderSudo("alice")

		_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), flatpakPkgReq(sdk.CommandInstall, "org.example.App"))
		Expect(err).NotTo(HaveOccurred())

		Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{
			{Args: asAlice("remote-list", "--user", "--show-disabled", "--columns=name,url,options")},
			{Args: asAlice("list", "--app", "--user", "--columns=application,version")},
			{Args: asAlice("remote-ls", "--user", "--all", "--columns=application", "flathub")},
			{Args: asAlice("install", "--user", "-y", "org.example.App")},
		}))
	})

	It("checks the system installation only for a system install", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("sudo", asAlice("list", "--app", "--user", "--columns=application,version"), sdktest.Response{Stdout: "org.example.App\n"})
		recorder.Script("flatpak", []string{"list", "--app"}, sdktest.Response{Stdout: "org.example.App\n"})
		elevateUnderSudo("alice")

		resp, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), sdktest.NewRequest(sdk.CommandInstall).
			Item(sdk.PackagesItem{ID: "org.example.App", Packages: []string{"org.example.App"}}).
			Scope("system").
			Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
		Expect(recorder.Calls("flatpak")).To(Equal([]sdktest.Call{
			{Args: []string{"list", "--app", "--system", "--columns=application,version"}},
			{Args: []string{"install", "--system", "-y", "org.example.App"}},
		}))
	})

	It("keeps root's own user installation when root runs without sudo", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		elevateUnderSudo("")

		_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), sdktest.NewRequest("add-flathub").Settings(map[string]any{"user": true}).Build())
		Expect(err).NotTo(HaveOccurred())

		Expect(recorder.Calls("sudo")).To(BeEmpty())
		Expect(recorder.Calls("flatpak")).To(Equal([]sdktest.Call{
			{Args: []string{"remote-list", "--user", "--show-disabled", "--columns=name,url,options"}},
			{Args: []string{"remote-add", "--user", "flathub", flathubRepoURL}},
		}))
	})
})
