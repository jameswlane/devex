package sdk_test

import (
	"fmt"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"runtime"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Shared paths", func() {
	It("uses XDG defaults on Linux and macOS", func() {
		for _, platform := range []string{"linux", "darwin"} {
			p := sdk.ResolvePathsFor(platform, "/home/alice", func(string) string { return "" })
			Expect(p.Config).To(Equal("/home/alice/.config/devex"))
			Expect(p.Data).To(Equal("/home/alice/.local/share/devex"))
			Expect(p.State).To(Equal("/home/alice/.local/state/devex"))
			Expect(p.Cache).To(Equal("/home/alice/.cache/devex"))
			Expect(p.Bin).To(Equal("/home/alice/.local/bin"))
		}
	})
	It("honors every XDG and DevEx override with DevEx taking precedence", func() {
		for _, key := range []string{"CONFIG", "DATA", "STATE", "CACHE"} {
			env := map[string]string{"XDG_" + key + "_HOME": "/xdg", "DEVEX_" + key + "_DIR": "/override"}
			get := func(k string) string { return env[k] }
			values := func(p sdk.Paths) map[string]string {
				return map[string]string{"CONFIG": p.Config, "DATA": p.Data, "STATE": p.State, "CACHE": p.Cache}
			}
			Expect(values(sdk.ResolvePathsFor("linux", "/home/alice", get))[key]).To(Equal("/override"))
			delete(env, "DEVEX_"+key+"_DIR")
			Expect(values(sdk.ResolvePathsFor("linux", "/home/alice", get))[key]).To(Equal("/xdg/devex"))
			env["XDG_"+key+"_HOME"] = "relative"
			Expect(values(sdk.ResolvePathsFor("linux", "/home/alice", get))[key]).NotTo(ContainSubstring("relative"))
		}
	})
	It("maps Windows config to roaming and remaining directories to local app data", func() {
		p := sdk.ResolvePathsFor("windows", "C:/users/alice", func(k string) string {
			if k == "APPDATA" {
				return "C:/roaming"
			}
			if k == "LOCALAPPDATA" {
				return "C:/local"
			}
			return ""
		})
		Expect(p.Config).To(Equal(filepath.Join("C:/roaming", "DevEx")))
		Expect(p.Data).To(Equal(filepath.Join("C:/local", "DevEx")))
		Expect(p.State).To(Equal(p.Data))
		Expect(p.Cache).To(Equal(p.Data))
	})
	It("resolves the sudo invoking account rather than root HOME", func() {
		original := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{Elevated: true, CurrentUser: func() (*user.User, error) { return &user.User{Uid: "0", HomeDir: "/root"}, nil }, LookupUser: func(name string) (*user.User, error) {
				Expect(name).To(Equal("alice"))
				return &user.User{Uid: "1000", HomeDir: "/home/alice"}, nil
			}, Getenv: func(k string) string {
				if k == "SUDO_USER" {
					return "alice"
				}
				return "/root"
			}}
		}
		p, err := sdk.ResolvePaths()
		Expect(err).NotTo(HaveOccurred())
		Expect(p.Home).To(Equal("/home/alice"))
	})
	Describe("XDG folders under sudo", func() {
		folders := map[string]string{"CONFIG": ".config", "DATA": ".local/share", "STATE": ".local/state", "CACHE": ".cache"}
		var elevated bool
		var sudoUser, rootHome string
		resolve := func(home string) map[string]string {
			p := sdk.ResolvePathsFor("linux", home, sdk.EnvForHome(home))
			return map[string]string{"CONFIG": p.Config, "DATA": p.Data, "STATE": p.State, "CACHE": p.Cache}
		}
		BeforeEach(func() {
			elevated, sudoUser, rootHome = true, "alice", "/root"
			original := sdk.NewPrivilegeResolver
			DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
			sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
				return sdk.PrivilegeResolver{
					Elevated:    elevated,
					CurrentUser: func() (*user.User, error) { return &user.User{Username: "root", Uid: "0", HomeDir: rootHome}, nil },
					LookupUser: func(name string) (*user.User, error) {
						return &user.User{Username: name, Uid: "1000", HomeDir: "/home/" + name}, nil
					},
					Getenv: func(key string) string {
						if key == "SUDO_USER" {
							return sudoUser
						}
						return ""
					},
				}
			}
			for kind, folder := range folders {
				GinkgoT().Setenv("XDG_"+kind+"_HOME", "/root/"+folder)
			}
		})

		It("ignores folders inside root's home (#1421)", func() {
			for kind, dir := range resolve("/home/alice") {
				Expect(dir).To(Equal("/home/alice/"+folders[kind]+"/devex"), kind)
			}
		})
		It("resolves the running host's folders in the invoking user's home (#1421)", func() {
			if runtime.GOOS == "windows" {
				Skip("Windows does not use XDG folders")
			}
			p, err := sdk.ResolvePaths()
			Expect(err).NotTo(HaveOccurred())
			for _, dir := range []string{p.Config, p.Data, p.State, p.Cache} {
				Expect(dir).To(HavePrefix("/home/alice/"))
			}
		})
		It("keeps folders the user chose", func() {
			for _, chosen := range []string{"/srv/xdg", "/home/alice/xdg", "/rootless/xdg", "/root/../srv/xdg"} {
				for kind := range folders {
					GinkgoT().Setenv("XDG_"+kind+"_HOME", chosen)
				}
				for kind, dir := range resolve("/home/alice") {
					Expect(dir).To(Equal(path.Join(chosen, "devex")), kind)
				}
			}
		})
		It("keeps a DEVEX folder inside root's home", func() {
			GinkgoT().Setenv("DEVEX_DATA_DIR", "/root/devex-data")
			Expect(resolve("/home/alice")["DATA"]).To(Equal("/root/devex-data"))
		})
		It("keeps folders of a user whose home is inside root's", func() {
			GinkgoT().Setenv("XDG_DATA_HOME", "/root/alice/xdg")
			dirs := resolve("/root/alice")
			Expect(dirs["DATA"]).To(Equal("/root/alice/xdg/devex"))
			Expect(dirs["CONFIG"]).To(Equal("/root/alice/.config/devex"))
		})
		It("keeps chosen folders when root's home is /", func() {
			rootHome = "/"
			GinkgoT().Setenv("XDG_DATA_HOME", "/srv/xdg")
			Expect(resolve("/home/alice")["DATA"]).To(Equal("/srv/xdg/devex"))
		})
		It("keeps every folder for root itself and without elevation", func() {
			sudoUser = ""
			Expect(resolve("/home/alice")["DATA"]).To(Equal("/root/.local/share/devex"))
			sudoUser = "root"
			GinkgoT().Setenv("XDG_DATA_HOME", "/root/xdg")
			Expect(resolve("/root")["DATA"]).To(Equal("/root/xdg/devex"))
			elevated, sudoUser = false, "alice"
			Expect(resolve("/home/alice")["DATA"]).To(Equal("/root/xdg/devex"))
		})
	})
	It("falls back to the OS home if the privilege resolver fails", func() {
		original := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{CurrentUser: func() (*user.User, error) { return nil, fmt.Errorf("account unavailable") }}
		}
		home, err := os.UserHomeDir()
		Expect(err).NotTo(HaveOccurred())
		Expect(sdk.PathsForHome("").Home).To(Equal(home))
		Expect(filepath.IsAbs(sdk.PathsForHome("").Backups())).To(BeTrue())
	})
})
