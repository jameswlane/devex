package homeowner_test

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

type chownCall struct {
	path string
	uid  int
	gid  int
}

var _ = Describe("Homeowner", func() {
	var (
		tempHome  string
		targetUID int
		targetGID int
		recorded  []chownCall
	)

	injectElevated := func(home string, uid, gid int, username string) {
		originalResolver := sdk.NewPrivilegeResolver
		account := &user.User{
			Username: username,
			Uid:      strconv.Itoa(uid),
			Gid:      strconv.Itoa(gid),
			HomeDir:  home,
		}
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				Elevated: true,
				CurrentUser: func() (*user.User, error) {
					return &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: "/root"}, nil
				},
				LookupUser: func(name string) (*user.User, error) {
					Expect(name).To(Equal(username))
					return account, nil
				},
				Getenv: func(key string) string {
					if key == "SUDO_USER" {
						return username
					}
					return ""
				},
			}
		}
		DeferCleanup(func() { sdk.NewPrivilegeResolver = originalResolver })
	}

	recordedPaths := func() []string {
		paths := make([]string, 0, len(recorded))
		for _, call := range recorded {
			paths = append(paths, call.path)
		}
		return paths
	}

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("Unix sudo ownership transfer does not apply on Windows")
		}
		tempHome = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), tempHome)

		targetUID = os.Geteuid() + 100
		targetGID = os.Getegid() + 100
		recorded = nil

		injectElevated(tempHome, targetUID, targetGID, "alice")
		DeferCleanup(homeowner.SetChownForTest(func(file *os.File, path string, uid, gid int) error {
			Expect(file).NotTo(BeNil())
			recorded = append(recorded, chownCall{path: path, uid: uid, gid: gid})
			return nil
		}))
	})

	Describe("MkdirAll", func() {
		It("hands over created parent directories below home without touching home itself", func() {
			target := filepath.Join(tempHome, ".local", "state", "devex", "logs")
			Expect(homeowner.MkdirAll(target, 0o750)).To(Succeed())
			Expect(target).To(BeADirectory())

			Expect(recordedPaths()).To(Equal([]string{
				filepath.Join(tempHome, ".local"),
				filepath.Join(tempHome, ".local", "state"),
				filepath.Join(tempHome, ".local", "state", "devex"),
				target,
			}))
			for _, call := range recorded {
				Expect(call.uid).To(Equal(targetUID))
				Expect(call.gid).To(Equal(targetGID))
			}
			Expect(recordedPaths()).NotTo(ContainElement(tempHome))
		})

		It("skips directories outside home or equal to home", func() {
			outside := filepath.Join(GinkgoT().TempDir(), "sub")
			Expect(homeowner.MkdirAll(outside, 0o750)).To(Succeed())
			Expect(outside).To(BeADirectory())
			Expect(homeowner.MkdirAll(tempHome, 0o750)).To(Succeed())
			Expect(recorded).To(BeEmpty())
		})

		It("still creates the directory behind a symlink and leaves its owner alone", func() {
			outside := GinkgoT().TempDir()
			Expect(os.MkdirAll(filepath.Join(tempHome, ".local"), 0o750)).To(Succeed())
			Expect(os.Symlink(outside, filepath.Join(tempHome, ".local", "state"))).To(Succeed())

			Expect(homeowner.MkdirAll(filepath.Join(tempHome, ".local", "state", "devex"), 0o750)).To(Succeed())

			Expect(filepath.Join(outside, "devex")).To(BeADirectory())
			Expect(recordedPaths()).To(Equal([]string{filepath.Join(tempHome, ".local")}))
		})
	})

	Describe("HandBack", func() {
		It("hands over parents, nested directories, and regular files across all four DevEx trees without touching siblings", func() {
			dirs := devexpaths.ForHome(tempHome)
			configFile := filepath.Join(dirs.Config, "config", "apps", "git.yaml")
			dataFile := filepath.Join(dirs.Data, "backups", "shell", "zshrc")
			stateFile := filepath.Join(dirs.State, "logs", "devex.log")
			cacheFile := filepath.Join(dirs.Cache, "plugin-schemas", "apt.json")
			for _, f := range []string{configFile, dataFile, stateFile, cacheFile} {
				Expect(os.MkdirAll(filepath.Dir(f), 0o750)).To(Succeed())
				Expect(os.WriteFile(f, []byte("ok\n"), 0o600)).To(Succeed())
			}

			// Siblings under shared XDG parent dirs must not be touched.
			cacheSiblingDir := filepath.Join(tempHome, ".cache", "other")
			cacheSiblingFile := filepath.Join(cacheSiblingDir, "keep.txt")
			shareSiblingDir := filepath.Join(tempHome, ".local", "share", "other")
			shareSiblingFile := filepath.Join(shareSiblingDir, "keep.txt")
			for _, f := range []string{cacheSiblingFile, shareSiblingFile} {
				Expect(os.MkdirAll(filepath.Dir(f), 0o750)).To(Succeed())
				Expect(os.WriteFile(f, []byte("sibling\n"), 0o600)).To(Succeed())
			}

			Expect(homeowner.HandBack()).To(Succeed())

			paths := recordedPaths()
			Expect(paths).To(ContainElements(
				filepath.Join(tempHome, ".config"),
				dirs.Config,
				filepath.Join(dirs.Config, "config"),
				filepath.Join(dirs.Config, "config", "apps"),
				configFile,
				filepath.Join(tempHome, ".local"),
				filepath.Join(tempHome, ".local", "share"),
				dirs.Data,
				filepath.Join(dirs.Data, "backups"),
				filepath.Join(dirs.Data, "backups", "shell"),
				dataFile,
				filepath.Join(tempHome, ".local", "state"),
				dirs.State,
				filepath.Join(dirs.State, "logs"),
				stateFile,
				filepath.Join(tempHome, ".cache"),
				dirs.Cache,
				filepath.Join(dirs.Cache, "plugin-schemas"),
				cacheFile,
			))
			Expect(paths).NotTo(ContainElement(tempHome))
			Expect(paths).NotTo(ContainElement(cacheSiblingDir))
			Expect(paths).NotTo(ContainElement(cacheSiblingFile))
			Expect(paths).NotTo(ContainElement(shareSiblingDir))
			Expect(paths).NotTo(ContainElement(shareSiblingFile))
			for _, call := range recorded {
				Expect(call.uid).To(Equal(targetUID))
				Expect(call.gid).To(Equal(targetGID))
			}
		})

		It("does not follow a symlink inside a DevEx tree to an outside file or directory", func() {
			dirs := devexpaths.ForHome(tempHome)
			Expect(os.MkdirAll(dirs.Cache, 0o750)).To(Succeed())
			regular := filepath.Join(dirs.Cache, "regular.json")
			Expect(os.WriteFile(regular, []byte("{}"), 0o600)).To(Succeed())

			outsideDir := GinkgoT().TempDir()
			outsideFile := filepath.Join(outsideDir, "secret.txt")
			Expect(os.WriteFile(outsideFile, []byte("secret"), 0o600)).To(Succeed())

			fileLink := filepath.Join(dirs.Cache, "link-file")
			dirLink := filepath.Join(dirs.Cache, "link-dir")
			Expect(os.Symlink(outsideFile, fileLink)).To(Succeed())
			Expect(os.Symlink(outsideDir, dirLink)).To(Succeed())

			Expect(homeowner.HandBack()).To(Succeed())

			paths := recordedPaths()
			Expect(paths).To(ContainElement(regular))
			Expect(paths).NotTo(ContainElement(fileLink))
			Expect(paths).NotTo(ContainElement(dirLink))
			Expect(paths).NotTo(ContainElement(outsideDir))
			Expect(paths).NotTo(ContainElement(outsideFile))
			Expect(paths).NotTo(ContainElement(filepath.Join(dirLink, "secret.txt")))
		})

		It("returns an error naming a symlinked DevEx directory without touching its target and still handles other trees", func() {
			dirs := devexpaths.ForHome(tempHome)
			outside := GinkgoT().TempDir()
			outsideFile := filepath.Join(outside, "untouched.txt")
			Expect(os.WriteFile(outsideFile, []byte("keep"), 0o600)).To(Succeed())

			Expect(os.MkdirAll(filepath.Dir(dirs.Cache), 0o750)).To(Succeed())
			Expect(os.Symlink(outside, dirs.Cache)).To(Succeed())

			stateFile := filepath.Join(dirs.State, "datastore.db")
			Expect(os.MkdirAll(dirs.State, 0o750)).To(Succeed())
			Expect(os.WriteFile(stateFile, []byte("db"), 0o600)).To(Succeed())

			err := homeowner.HandBack()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(dirs.Cache))

			paths := recordedPaths()
			Expect(paths).To(ContainElement(stateFile))
			Expect(paths).NotTo(ContainElement(dirs.Cache))
			Expect(paths).NotTo(ContainElement(outside))
			Expect(paths).NotTo(ContainElement(outsideFile))
			Expect(paths).NotTo(ContainElement(filepath.Join(dirs.Cache, "untouched.txt")))
		})

		It("returns an error naming a symlinked parent component on the way to a DevEx directory without touching its target", func() {
			outside := GinkgoT().TempDir()
			outsideDevex := filepath.Join(outside, "devex")
			Expect(os.MkdirAll(outsideDevex, 0o750)).To(Succeed())
			outsideFile := filepath.Join(outsideDevex, "keep.db")
			Expect(os.WriteFile(outsideFile, []byte("keep"), 0o600)).To(Succeed())

			Expect(os.MkdirAll(filepath.Join(tempHome, ".local"), 0o750)).To(Succeed())
			symlinkParent := filepath.Join(tempHome, ".local", "state")
			Expect(os.Symlink(outside, symlinkParent)).To(Succeed())

			err := homeowner.HandBack()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(symlinkParent))

			paths := recordedPaths()
			Expect(paths).NotTo(ContainElement(symlinkParent))
			Expect(paths).NotTo(ContainElement(outside))
			Expect(paths).NotTo(ContainElement(outsideDevex))
			Expect(paths).NotTo(ContainElement(outsideFile))
		})

		It("skips hard-linked files", func() {
			dirs := devexpaths.ForHome(tempHome)
			Expect(os.MkdirAll(dirs.State, 0o750)).To(Succeed())

			outsideFile := filepath.Join(GinkgoT().TempDir(), "outside.txt")
			Expect(os.WriteFile(outsideFile, []byte("shared-inode"), 0o600)).To(Succeed())
			linked := filepath.Join(dirs.State, "linked.txt")
			Expect(os.Link(outsideFile, linked)).To(Succeed())

			normal := filepath.Join(dirs.State, "normal.txt")
			Expect(os.WriteFile(normal, []byte("single"), 0o600)).To(Succeed())

			Expect(homeowner.HandBack()).To(Succeed())

			paths := recordedPaths()
			Expect(paths).To(ContainElement(normal))
			Expect(paths).NotTo(ContainElement(linked))
		})

		It("leaves a shared parent alone when it holds no DevEx directory", func() {
			Expect(os.MkdirAll(filepath.Join(tempHome, ".config", "other"), 0o750)).To(Succeed())
			Expect(os.Mkdir(filepath.Join(tempHome, ".local"), 0o750)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(tempHome, ".local", "state"), nil, 0o600)).To(Succeed())
			Expect(homeowner.HandBack()).To(Succeed())
			Expect(recorded).To(BeEmpty())
		})

		It("skips a DevEx directory outside home and one equal to home", func() {
			outside := filepath.Join(GinkgoT().TempDir(), "outside-cache")
			Expect(os.MkdirAll(outside, 0o750)).To(Succeed())
			outsideFile := filepath.Join(outside, "entry.json")
			Expect(os.WriteFile(outsideFile, []byte("{}"), 0o600)).To(Succeed())

			homeFile := filepath.Join(tempHome, "unrelated.txt")
			Expect(os.WriteFile(homeFile, []byte("hi"), 0o600)).To(Succeed())

			GinkgoT().Setenv("DEVEX_CACHE_DIR", outside)
			GinkgoT().Setenv("DEVEX_CONFIG_DIR", tempHome)

			Expect(homeowner.HandBack()).To(Succeed())

			paths := recordedPaths()
			Expect(paths).NotTo(ContainElement(tempHome))
			Expect(paths).NotTo(ContainElement(homeFile))
			Expect(paths).NotTo(ContainElement(outside))
			Expect(paths).NotTo(ContainElement(outsideFile))
		})

		It("keeps going after a chown error and returns all errors joined", func() {
			dirs := devexpaths.ForHome(tempHome)
			f1 := filepath.Join(dirs.State, "a.txt")
			f2 := filepath.Join(dirs.Cache, "b.txt")
			Expect(os.MkdirAll(dirs.State, 0o750)).To(Succeed())
			Expect(os.MkdirAll(dirs.Cache, 0o750)).To(Succeed())
			Expect(os.WriteFile(f1, []byte("a"), 0o600)).To(Succeed())
			Expect(os.WriteFile(f2, []byte("b"), 0o600)).To(Succeed())

			errBoom := errors.New("simulated chown failure")
			DeferCleanup(homeowner.SetChownForTest(func(file *os.File, path string, uid, gid int) error {
				recorded = append(recorded, chownCall{path: path, uid: uid, gid: gid})
				if path == f1 {
					return errBoom
				}
				return nil
			}))

			err := homeowner.HandBack()
			Expect(err).To(MatchError(errBoom))
			Expect(recordedPaths()).To(ContainElements(f1, f2))
		})

		It("leaves entries owned by another user untouched", func() {
			dirs := devexpaths.ForHome(tempHome)
			f := filepath.Join(dirs.State, "user-owned.db")
			Expect(os.MkdirAll(dirs.State, 0o750)).To(Succeed())
			Expect(os.WriteFile(f, []byte("db"), 0o600)).To(Succeed())

			// Simulate a different effective UID than the files on disk.
			DeferCleanup(homeowner.SetEffectiveUIDForTest(func() int { return os.Geteuid() + 999 }))

			Expect(homeowner.HandBack()).To(Succeed())
			Expect(recorded).To(BeEmpty())
		})

		It("works when the invoking user's home passes through a symlink", func() {
			realBase := GinkgoT().TempDir()
			linkParent := GinkgoT().TempDir()
			linkedHome := filepath.Join(linkParent, "home-link")
			Expect(os.Symlink(realBase, linkedHome)).To(Succeed())

			testhelper.SetProfileEnv(GinkgoT(), linkedHome)
			injectElevated(linkedHome, targetUID, targetGID, "alice")

			dirs := devexpaths.ForHome(linkedHome)
			f := filepath.Join(dirs.State, "datastore.db")
			Expect(os.MkdirAll(dirs.State, 0o750)).To(Succeed())
			Expect(os.WriteFile(f, []byte("db"), 0o600)).To(Succeed())

			Expect(homeowner.HandBack()).To(Succeed())
			Expect(recordedPaths()).To(ContainElements(
				filepath.Join(linkedHome, ".local"),
				filepath.Join(linkedHome, ".local", "state"),
				dirs.State,
				f,
			))
		})

		It("is a no-op when not elevated", func() {
			dirs := devexpaths.ForHome(tempHome)
			Expect(os.MkdirAll(dirs.State, 0o750)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(dirs.State, "datastore.db"), []byte("db"), 0o600)).To(Succeed())

			originalResolver := sdk.NewPrivilegeResolver
			sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
				return sdk.PrivilegeResolver{
					Elevated: false,
					CurrentUser: func() (*user.User, error) {
						return &user.User{Username: "alice", Uid: strconv.Itoa(targetUID), Gid: strconv.Itoa(targetGID), HomeDir: tempHome}, nil
					},
					Getenv: func(string) string { return "" },
				}
			}
			DeferCleanup(func() { sdk.NewPrivilegeResolver = originalResolver })

			Expect(homeowner.MkdirAll(filepath.Join(dirs.Cache, "sub"), 0o750)).To(Succeed())
			Expect(homeowner.HandBack()).To(Succeed())
			Expect(recorded).To(BeEmpty())
		})

		It("is a no-op when the invoking user is root", func() {
			dirs := devexpaths.ForHome(tempHome)
			Expect(os.MkdirAll(dirs.State, 0o750)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(dirs.State, "datastore.db"), []byte("db"), 0o600)).To(Succeed())

			originalResolver := sdk.NewPrivilegeResolver
			sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
				return sdk.PrivilegeResolver{
					Elevated: true,
					CurrentUser: func() (*user.User, error) {
						return &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: tempHome}, nil
					},
					LookupUser: func(string) (*user.User, error) {
						return &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: tempHome}, nil
					},
					Getenv: func(string) string { return "" },
				}
			}
			DeferCleanup(func() { sdk.NewPrivilegeResolver = originalResolver })

			Expect(homeowner.MkdirAll(filepath.Join(dirs.Cache, "sub"), 0o750)).To(Succeed())
			Expect(homeowner.HandBack()).To(Succeed())
			Expect(recorded).To(BeEmpty())
		})
	})
})
