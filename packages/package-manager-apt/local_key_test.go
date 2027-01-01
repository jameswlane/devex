package main_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-apt"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

func binaryKey(entity *openpgp.Entity) []byte {
	var buf bytes.Buffer
	Expect(entity.Serialize(&buf)).To(Succeed())
	return buf.Bytes()
}

func secretKey(entity *openpgp.Entity) []byte {
	var buf bytes.Buffer
	Expect(entity.SerializePrivate(&buf, nil)).To(Succeed())
	return buf.Bytes()
}

func armored(kind string, data []byte) string {
	var buf bytes.Buffer
	w, err := armor.Encode(&buf, kind, nil)
	Expect(err).NotTo(HaveOccurred())
	_, err = w.Write(data)
	Expect(err).NotTo(HaveOccurred())
	Expect(w.Close()).To(Succeed())
	return buf.String()
}

// treeOf maps every file below the directories to its contents.
func treeOf(dirs ...string) map[string]string {
	files := map[string]string{}
	for _, dir := range dirs {
		Expect(filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			data, err := os.ReadFile(path)
			files[path] = string(data)
			return err
		})).To(Succeed())
	}
	return files
}

var _ = Describe("APT keys from the configuration", func() {
	var (
		vendor, other            *openpgp.Entity
		etcDir, listsDir, config string
		stateDir, keyPath        string
		plugin                   *main.APTInstaller
		recorder                 *sdktest.Recorder
		now                      time.Time
	)

	source := func(change func(*main.APTSource)) main.APTSource {
		src := main.APTSource{Name: "vendor", URI: "https://vendor.example/apt", Suites: []string{"stable"}, Components: []string{"main"}, KeyFingerprint: fingerprintOf(vendor)}
		change(&src)
		return src
	}
	inline := func(key []byte) main.APTSource {
		return source(func(src *main.APTSource) { src.KeyData = string(key) })
	}
	fromFile := func(name string) main.APTSource {
		return source(func(src *main.APTSource) { src.KeyFile, src.KeyFileRoot = name, config })
	}
	request := func(command string, sources ...main.APTSource) *sdktest.RequestBuilder {
		return sdktest.NewRequest(command).Unattended(true).
			Item(main.APTItem{PackagesItem: sdk.PackagesItem{ID: "vendor-app", Packages: []string{"vendor-app"}}, Sources: sources})
	}
	run := func(req sdk.Request) (sdk.Response, error) {
		return sdktest.RunProvider(context.Background(), plugin, req)
	}
	add := func(src main.APTSource) []sdk.Change {
		resp, err := run(request("add-repository", src).Build())
		ExpectWithOffset(1, err).NotTo(HaveOccurred())
		return resp.Results[0].Changes
	}
	keyChange := func(action string) sdk.Change {
		return sdk.Change{Kind: "apt-keyring", Action: action, Name: keyPath}
	}
	writeConfig := func(name string, data []byte) {
		path := filepath.Join(config, name)
		ExpectWithOffset(1, os.MkdirAll(filepath.Dir(path), 0o755)).To(Succeed())
		ExpectWithOffset(1, os.WriteFile(path, data, 0o600)).To(Succeed())
	}
	// extend gives the vendor key a new self-signature, as a vendor does that
	// prolongs its key. A zero lifetime never ends.
	extend := func(lifetime uint32) {
		id := vendor.PrimaryIdentity()
		id.SelfSignature.KeyLifetimeSecs = &lifetime
		ExpectWithOffset(1, id.SelfSignature.SignUserId(id.UserId.Id, vendor.PrimaryKey, vendor.PrivateKey, nil)).To(Succeed())
	}

	BeforeEach(func() {
		vendor, other = testGPGKey("vendor"), testGPGKey("other")
		recorder = sdktest.NewRecorder(GinkgoT(), "apt", "apt-get", "apt-cache", "dpkg-query", "install", "rm")
		simulateInstallAndRm()
		etcDir, listsDir, config = filepath.Join(GinkgoT().TempDir(), "apt"), GinkgoT().TempDir(), GinkgoT().TempDir()
		stateDir = filepath.Join(GinkgoT().TempDir(), "state")
		Expect(os.MkdirAll(filepath.Join(etcDir, "sources.list.d"), 0o755)).To(Succeed())
		Expect(os.MkdirAll(filepath.Join(etcDir, "keyrings"), 0o755)).To(Succeed())
		Expect(os.MkdirAll(stateDir, 0o755)).To(Succeed())
		keyPath = filepath.Join(etcDir, "keyrings", "vendor.gpg")
		plugin = main.NewAPTPlugin()
		plugin.SetAPTEtcDir(etcDir)
		plugin.SetListsDir(listsDir)
		plugin.SetOwnershipPath(filepath.Join(stateDir, "ownership.json"))
		// Later signatures use the real clock and must not lie in the future.
		now = vendor.PrimaryKey.CreationTime.Add(10 * time.Minute)
		plugin.SetNow(func() time.Time { return now })
		writeFakeReleaseIndex(listsDir, "https://vendor.example/apt", "stable")
		// Without CA roots every key download fails, and no key here needs one.
		DeferCleanup(main.SetSystemCertPoolForTest(func() (*x509.CertPool, error) { return x509.NewCertPool(), nil }))
	})

	Describe("reading the key", func() {
		It("installs only the pinned key of key_data", func() {
			Expect(add(inline(armoredKeyring(other, vendor)))).To(ContainElement(keyChange("created")))
			Expect(os.ReadFile(keyPath)).To(Equal(binaryKey(vendor)))
			Expect(os.ReadFile(filepath.Join(etcDir, "sources.list.d", "vendor.sources"))).To(ContainSubstring("Signed-By: " + keyPath))
		})

		DescribeTable("installs the pinned key of key_file", func(encode func() []byte) {
			writeConfig("files/keys/vendor.key", encode())
			Expect(add(fromFile("files/keys/vendor.key"))).To(ContainElement(keyChange("created")))
			Expect(os.ReadFile(keyPath)).To(Equal(binaryKey(vendor)))
		},
			Entry("armored", func() []byte { return armoredKeyring(other, vendor) }),
			Entry("binary", func() []byte { return append(binaryKey(other), binaryKey(vendor)...) }))

		DescribeTable("needs exactly one key", func(change func(*main.APTSource), message string) {
			resp, err := run(request("install", source(change)).DryRun(true).Build())
			Expect(err).To(HaveOccurred())
			Expect(resp.Results[0].Error).To(ContainSubstring(message))
		},
			Entry("none", func(*main.APTSource) {}, "set one of key_url, key_data and key_file"),
			Entry("blank", func(src *main.APTSource) { src.KeyURL, src.KeyData, src.KeyFile = " ", "\n", "" }, "set one of key_url, key_data and key_file"),
			Entry("url and data", func(src *main.APTSource) { src.KeyURL, src.KeyData = "https://vendor.example/key", "x" }, "set only one of key_url, key_data and key_file, not key_url and key_data"),
			Entry("data and file", func(src *main.APTSource) { src.KeyData, src.KeyFile = "x", "y" }, "not key_data and key_file"),
			Entry("all", func(src *main.APTSource) {
				src.KeyURL, src.KeyData, src.KeyFile = "https://vendor.example/key", "x", "y"
			}, "not key_url and key_data and key_file"))

		DescribeTable("checks key_fingerprint before it changes anything", func(useFile bool, fingerprint func() string, message string) {
			writeConfig("vendor.asc", armoredKeyring(vendor))
			src := inline(armoredKeyring(vendor))
			if useFile {
				src = fromFile("vendor.asc")
			}
			src.KeyFingerprint = fingerprint()
			for _, command := range []string{"install", "add-repository"} {
				before := treeOf(etcDir, stateDir)
				resp, err := run(request(command, src).Build())
				Expect(err).To(HaveOccurred())
				Expect(resp.Results[0].Error).To(ContainSubstring(message))
				Expect(treeOf(etcDir, stateDir)).To(Equal(before))
			}
			_, err := run(request("validate-repository", src).Build())
			Expect(err).To(MatchError(ContainSubstring(message)))
		},
			Entry("missing for key_data", false, func() string { return "" }, "must be a 40-character hexadecimal"),
			Entry("missing for key_file", true, func() string { return "" }, "must be a 40-character hexadecimal"),
			Entry("wrong for key_data", false, func() string { return fingerprintOf(other) }, "key_data: GPG key fingerprint mismatch"),
			Entry("wrong for key_file", true, func() string { return fingerprintOf(other) }, `key_file "vendor.asc": GPG key fingerprint mismatch`))

		DescribeTable("refuses a file that is no public key", func(data []byte, message string) {
			writeConfig("vendor.asc", data)
			Expect(plugin.ValidateAPTSource(fromFile("vendor.asc"))).To(MatchError(ContainSubstring(message)))
		},
			Entry("empty", []byte(" \n"), "it is empty"),
			Entry("text", []byte("not a key"), "not a readable public key"),
			Entry("cut short", []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nmQIN"), "missing its END line"),
			Entry("too large", make([]byte, 1<<20+1), "larger than"))

		It("needs armor in key_data", func() {
			Expect(plugin.ValidateAPTSource(inline([]byte("mQINBGpypFUBEACi1")))).To(MatchError(ContainSubstring("must be an armored public key")))
		})
	})

	Describe("the place of key_file", func() {
		It("follows a link that stays inside the configuration", func() {
			writeConfig("keys/real.asc", armoredKeyring(vendor))
			if err := os.Symlink("real.asc", filepath.Join(config, "keys", "link.asc")); err != nil {
				Skip("cannot create symlinks: " + err.Error())
			}
			Expect(plugin.ValidateAPTSource(fromFile("keys/link.asc"))).To(Succeed())
		})

		DescribeTable("never leaves the configuration", func(prepare func(outside string) string) {
			outside := filepath.Join(GinkgoT().TempDir(), "outside.asc")
			Expect(os.WriteFile(outside, armoredKeyring(vendor), 0o600)).To(Succeed())
			Expect(plugin.ValidateAPTSource(fromFile(prepare(outside)))).To(MatchError(ContainSubstring("key_file")))
			Expect(plugin.ValidateAPTSource(fromFile(prepare(outside)))).NotTo(MatchError(ContainSubstring("no such file")))
		},
			Entry("absolute", func(outside string) string { return outside }),
			Entry("parent", func(outside string) string {
				rel, err := filepath.Rel(config, outside)
				Expect(err).NotTo(HaveOccurred())
				return rel
			}),
			Entry("parent in the middle", func(string) string { return "keys/../../outside.asc" }),
			Entry("linked file", func(outside string) string {
				_ = os.Symlink(outside, filepath.Join(config, "link.asc"))
				return "link.asc"
			}),
			Entry("linked folder", func(outside string) string {
				_ = os.Symlink(filepath.Dir(outside), filepath.Join(config, "linked"))
				return "linked/outside.asc"
			}))

		It("refuses a folder and a missing file", func() {
			Expect(os.Mkdir(filepath.Join(config, "keys"), 0o755)).To(Succeed())
			Expect(plugin.ValidateAPTSource(fromFile("keys"))).To(MatchError(ContainSubstring("not a regular file")))
			Expect(plugin.ValidateAPTSource(fromFile("keys/gone.asc"))).To(MatchError(os.ErrNotExist))
		})

		It("refuses a pipe without waiting for it", func() {
			// PATH only has the recorded commands.
			mkfifo := "/usr/bin/mkfifo"
			if _, err := os.Stat(mkfifo); err != nil {
				Skip("no mkfifo")
			}
			Expect(exec.CommandContext(context.Background(), mkfifo, filepath.Join(config, "pipe")).Run()).To(Succeed())
			Expect(plugin.ValidateAPTSource(fromFile("pipe"))).To(MatchError(ContainSubstring("not a regular file")))
		})

		DescribeTable("needs to know the configuration", func(root string) {
			src := fromFile("vendor.asc")
			src.KeyFileRoot = root
			Expect(plugin.ValidateAPTSource(src)).To(MatchError(ContainSubstring("put the key in key_data")))
		}, Entry("unset", ""), Entry("relative", "config"))
	})

	DescribeTable("refuses a private key and never prints it", func(text func() string) {
		private := text()
		writeConfig("vendor.asc", []byte(private))
		var secrets []string
		for _, line := range strings.Fields(private) {
			if len(line) > 20 {
				secrets = append(secrets, line)
			}
		}
		Expect(secrets).NotTo(BeEmpty())
		pasted := source(func(src *main.APTSource) { src.KeyFile, src.KeyFileRoot = private, config })
		for _, src := range []main.APTSource{inline([]byte(private)), fromFile("vendor.asc"), pasted} {
			for _, command := range []string{"install", "add-repository", "upgrade", "validate-repository"} {
				for _, dryRun := range []bool{false, true} {
					before := treeOf(etcDir, stateDir)
					var stdout, stderr bytes.Buffer
					resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, request(command, src).DryRun(dryRun).Build(), &stdout, &stderr)
					encoded, jsonErr := json.Marshal(resp)
					Expect(jsonErr).NotTo(HaveOccurred())
					output := stdout.String() + stderr.String() + string(encoded)
					if err != nil {
						output += err.Error()
					}
					Expect(code != 0 || err != nil).To(BeTrue(), command)
					Expect(output).To(Or(ContainSubstring("it holds a private key"), ContainSubstring("key_file must be the path of a file")))
					for _, secret := range secrets {
						Expect(output).NotTo(ContainSubstring(secret))
					}
					after := treeOf(etcDir, stateDir)
					delete(after, filepath.Join(stateDir, "ownership.json.lock"))
					delete(before, filepath.Join(stateDir, "ownership.json.lock"))
					Expect(after).To(Equal(before))
				}
			}
			_, err := sdktest.DescribeProvider(context.Background(), plugin, request("install", src).Build())
			Expect(err).To(HaveOccurred())
			for _, secret := range secrets {
				Expect(err.Error()).NotTo(ContainSubstring(secret))
			}
		}
	},
		Entry("PGP", func() string { return armored(openpgp.PrivateKeyType, secretKey(vendor)) }),
		Entry("PGP behind a public key", func() string {
			return string(armoredKeyring(vendor)) + armored(openpgp.PrivateKeyType, secretKey(vendor))
		}),
		Entry("PGP in a public key block", func() string { return armored(openpgp.PublicKeyType, secretKey(vendor)) }),
		Entry("PGP with folded lines", func() string {
			return strings.ReplaceAll(armored(openpgp.PrivateKeyType, secretKey(vendor)), "\n", " ")
		}),
		Entry("PEM", func() string {
			key, err := rsa.GenerateKey(rand.Reader, 2048)
			Expect(err).NotTo(HaveOccurred())
			return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
		}),
		Entry("OpenSSH", func() string {
			return string(pem.EncodeToMemory(&pem.Block{Type: "OPENSSH PRIVATE KEY", Bytes: secretKey(vendor)}))
		}))

	It("refuses a binary private key in key_file", func() {
		writeConfig("vendor.gpg", secretKey(vendor))
		Expect(plugin.ValidateAPTSource(fromFile("vendor.gpg"))).To(MatchError(ContainSubstring("it holds a private key")))
	})

	Describe("a changed key", func() {
		var original []byte
		BeforeEach(func() {
			add(inline(armoredKeyring(vendor)))
			var err error
			original, err = os.ReadFile(keyPath)
			Expect(err).NotTo(HaveOccurred())
			extend(0)
			Expect(vendor.AddSigningSubkey(nil)).To(Succeed())
			writeConfig("vendor.asc", armoredKeyring(vendor))
			recorder.Reset()
		})

		DescribeTable("replaces the keyring that DevEx wrote, once", func(command string, offline bool) {
			recorder.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "vendor-app"}, sdktest.Response{Stdout: "install ok installed\t1.0\n"})
			for _, src := range []main.APTSource{fromFile("vendor.asc"), inline(armoredKeyring(vendor))} {
				Expect(os.RemoveAll(filepath.Join(stateDir, "ownership.json"))).To(Succeed())
				Expect(os.RemoveAll(keyPath)).To(Succeed())
				Expect(os.RemoveAll(filepath.Join(etcDir, "sources.list.d", "vendor.sources"))).To(Succeed())
				old := src
				old.KeyFile, old.KeyFileRoot, old.KeyData = "", "", armored(openpgp.PublicKeyType, original)
				add(old)
				Expect(os.ReadFile(keyPath)).To(Equal(original))

				req := request(command, src).Build()
				req.Options.Offline = offline
				resp, err := run(req)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Changes).To(ContainElement(keyChange("updated")))
				Expect(os.ReadFile(keyPath)).To(Equal(binaryKey(vendor)))

				resp, err = run(req)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Changes).NotTo(ContainElement(HaveField("Kind", "apt-keyring")))
			}
		},
			Entry("add-repository", "add-repository", false),
			Entry("install", "install", true),
			Entry("upgrade", "upgrade", false),
			Entry("upgrade offline", "upgrade", true))

		It("leaves a keyring that someone edited", func() {
			edited := append(append([]byte{}, original...), binaryKey(other)...)
			Expect(os.WriteFile(keyPath, original[:len(original)-1], 0o644)).To(Succeed())
			_, _ = run(request("upgrade", fromFile("vendor.asc")).Build())
			Expect(os.ReadFile(keyPath)).To(Equal(original[:len(original)-1]))
			Expect(os.WriteFile(keyPath, edited, 0o644)).To(Succeed())
			_, err := run(request("upgrade", fromFile("vendor.asc")).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(os.ReadFile(keyPath)).To(Equal(edited))
		})

		It("leaves a keyring that DevEx did not write", func() {
			Expect(os.RemoveAll(filepath.Join(stateDir, "ownership.json"))).To(Succeed())
			Expect(os.Remove(filepath.Join(etcDir, "sources.list.d", "vendor.sources"))).To(Succeed())
			Expect(add(fromFile("vendor.asc"))).To(ContainElement(And(HaveField("Kind", "apt-keyring"), HaveField("Action", "skipped"))))
			Expect(os.ReadFile(keyPath)).To(Equal(original))
		})

		It("keeps the working key when the new one has expired", func() {
			extend(1)
			now = now.Add(time.Hour)
			Expect(add(inline(armoredKeyring(vendor)))).To(BeEmpty())
			Expect(os.ReadFile(keyPath)).To(Equal(original))
		})

		It("is not seen where only the order of the user IDs differs", func() {
			for _, name := range []string{"second", "third", "fourth"} {
				Expect(vendor.AddUserId(name, "", "", &packet.Config{})).To(Succeed())
			}
			data := armoredKeyring(vendor)
			Expect(add(inline(data))).To(ContainElement(keyChange("updated")))
			for range 20 {
				Expect(add(inline(data))).To(BeEmpty())
			}
		})

		Describe("with another fingerprint", func() {
			var rotated main.APTSource

			BeforeEach(func() {
				rotated = source(func(src *main.APTSource) {
					src.KeyData, src.KeyFingerprint = string(armoredKeyring(other)), fingerprintOf(other)
				})
			})

			It("replaces the keyring in an upgrade", func() {
				resp, err := run(request("upgrade", rotated).DryRun(true).Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Changes).To(ContainElement(keyChange("update")))
				Expect(os.ReadFile(keyPath)).To(Equal(original))

				resp, err = run(request("upgrade", rotated).Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Changes).To(ContainElement(keyChange("updated")))
				Expect(os.ReadFile(keyPath)).To(Equal(binaryKey(other)))
				// The new fingerprint is the recorded one, so another app can share it.
				second := main.APTItem{PackagesItem: sdk.PackagesItem{ID: "second", Packages: []string{"second"}}, Sources: []main.APTSource{rotated}}
				_, err = run(sdktest.NewRequest("add-repository").Unattended(true).Item(second).Build())
				Expect(err).NotTo(HaveOccurred())
			})

			It("leaves a keyring that another app uses too", func() {
				current := inline([]byte(armored(openpgp.PublicKeyType, original)))
				second := main.APTItem{PackagesItem: sdk.PackagesItem{ID: "second", Packages: []string{"second"}}, Sources: []main.APTSource{current}}
				_, err := run(sdktest.NewRequest("add-repository").Unattended(true).Item(second).Build())
				Expect(err).NotTo(HaveOccurred())
				_, err = run(request("upgrade", rotated).Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(os.ReadFile(keyPath)).To(Equal(original))
			})

			It("leaves a keyring that someone edited", func() {
				edited := append(append([]byte{}, original...), binaryKey(other)...)
				Expect(os.WriteFile(keyPath, edited, 0o644)).To(Succeed())
				_, err := run(request("upgrade", rotated).Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(os.ReadFile(keyPath)).To(Equal(edited))
			})
		})

		DescribeTable("refuses two apps that give one source different keys", func(command string, dryRun bool) {
			second := main.APTItem{PackagesItem: sdk.PackagesItem{ID: "second", Packages: []string{"second"}}, Sources: []main.APTSource{inline([]byte(armored(openpgp.PublicKeyType, original)))}}
			resp, err := run(request(command, fromFile("vendor.asc")).Item(second).DryRun(dryRun).Build())
			Expect(err).To(HaveOccurred())
			Expect(resp.Results[0].Error).To(BeEmpty())
			Expect(resp.Results[1].Error).To(ContainSubstring("give it a different key"))
			if !dryRun {
				Expect(os.ReadFile(keyPath)).To(Equal(binaryKey(vendor)))
			}
		},
			Entry("add-repository", "add-repository", false),
			Entry("upgrade", "upgrade", false),
			Entry("dry run of add-repository", "add-repository", true),
			Entry("dry run of upgrade", "upgrade", true))

		It("fails only its own item in an upgrade when the file is wrong", func() {
			writeConfig("vendor.asc", armoredKeyring(other))
			req := request("upgrade", fromFile("vendor.asc")).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
			resp, err := run(req)
			Expect(err).To(HaveOccurred())
			Expect(resp.Results[0].Error).To(ContainSubstring("fingerprint mismatch"))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusUpgraded))
			Expect(os.ReadFile(keyPath)).To(Equal(original))
		})

		It("is removed without its key file", func() {
			Expect(os.Remove(filepath.Join(config, "vendor.asc"))).To(Succeed())
			_, err := run(request("remove-repository", fromFile("vendor.asc")).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(keyPath).NotTo(BeAnExistingFile())
		})
	})

	It("refuses two definitions of a source in one app that differ in the key", func() {
		first := inline(armoredKeyring(vendor))
		extend(0)
		resp, err := run(request("install", first, inline(armoredKeyring(vendor))).DryRun(true).Build())
		Expect(err).To(HaveOccurred())
		Expect(resp.Results[0].Error).To(ContainSubstring("conflicting definitions"))
	})

	Describe("the dry run", func() {
		var src main.APTSource
		var sourcePath string
		BeforeEach(func() {
			writeConfig("vendor.asc", armoredKeyring(vendor))
			src, sourcePath = fromFile("vendor.asc"), filepath.Join(etcDir, "sources.list.d", "vendor.sources")
		})
		// plan runs req as a dry run and makes sure it changed nothing.
		plan := func(req *sdktest.RequestBuilder) []sdk.Result {
			before := treeOf(etcDir, stateDir, config)
			recorder.Reset()
			resp, err := run(req.DryRun(true).Build())
			ExpectWithOffset(1, err).NotTo(HaveOccurred())
			ExpectWithOffset(1, treeOf(etcDir, stateDir, config)).To(Equal(before))
			ExpectWithOffset(1, recorder.Calls("apt-get")).To(BeEmpty())
			ExpectWithOffset(1, recorder.Calls("install")).To(BeEmpty())
			ExpectWithOffset(1, recorder.Calls("rm")).To(BeEmpty())
			return resp.Results
		}
		pkg := func(action string) sdk.Change {
			return sdk.Change{Kind: "package", Action: action, Name: "vendor-app"}
		}
		created := func() []sdk.Change {
			return []sdk.Change{keyChange("create"), {Kind: "apt-source", Action: "create", Name: sourcePath}}
		}

		It("shows what is new, then only what differs", func() {
			Expect(plan(request("install", src))[0].Changes).To(Equal(append(created(), pkg("install"))))
			Expect(plan(request("add-repository", src))[0].Changes).To(Equal(created()))
			add(src)
			Expect(plan(request("install", src))[0].Changes).To(Equal([]sdk.Change{pkg("install")}))
			extend(0)
			writeConfig("vendor.asc", armoredKeyring(vendor))
			Expect(plan(request("install", src))[0].Changes).To(Equal([]sdk.Change{keyChange("update"), pkg("install")}))
			Expect(plan(request("upgrade", src))[0].Changes).To(Equal([]sdk.Change{keyChange("update"), pkg("upgrade")}))
			src.Arch = []string{"arm64"}
			Expect(plan(request("add-repository", src))[0].Changes).To(Equal([]sdk.Change{keyChange("update"), {Kind: "apt-source", Action: "update", Name: sourcePath}}))
		})

		It("shows a source that is left alone", func() {
			Expect(os.WriteFile(sourcePath, []byte("Types: deb\nURIs: https://vendor.example/apt\nSuites: stable\n"), 0o644)).To(Succeed())
			changes := plan(request("install", src))[0].Changes
			Expect(changes).To(ConsistOf(And(HaveField("Kind", "apt-source"), HaveField("Action", "skip")), pkg("install")))
		})

		It("shows the sources of the settings", func() {
			settings := main.APTSettings{Sources: []main.APTSource{src}}
			Expect(plan(request("install").Settings(settings))[0].Changes).To(Equal(append(created(), pkg("install"))))
			Expect(plan(request("add-repository").Settings(settings))[0].Changes).To(Equal(created()))
			resp, err := run(request("add-repository").Settings(settings).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Changes).To(ContainElement(keyChange("created")))
			extend(0)
			writeConfig("vendor.asc", armoredKeyring(vendor))
			Expect(plan(request("upgrade").Settings(settings))[0].Changes).To(Equal([]sdk.Change{keyChange("update"), pkg("upgrade")}))
			Expect(plan(sdktest.NewRequest("upgrade").Settings(settings))[0].Changes).To(Equal([]sdk.Change{keyChange("update")}))
			resp, err = run(request("install").Settings(settings).Build())
			Expect(resp.Results[0].Changes).To(ContainElement(keyChange("updated")), "%v", err)
		})

		It("counts files that two apps share once", func() {
			second := main.APTItem{PackagesItem: sdk.PackagesItem{ID: "second", Packages: []string{"second"}}, Sources: []main.APTSource{src}}
			results := plan(request("install", src).Item(second))
			Expect(results[0].Changes).To(Equal(append(created(), pkg("install"))))
			Expect(results[1].Changes).To(Equal([]sdk.Change{{Kind: "package", Action: "install", Name: "second"}}))

			_, err := run(request("add-repository", src).Item(second).Build())
			Expect(err).NotTo(HaveOccurred())
			kept := plan(request("uninstall", src))[0].Changes
			Expect(kept).To(ConsistOf(pkg("remove"),
				And(HaveField("Name", sourcePath), HaveField("Action", "skip")), And(HaveField("Name", keyPath), HaveField("Action", "skip"))))
			both := plan(request("remove-repository", src).Item(second))
			Expect(both[1].Changes).To(Equal([]sdk.Change{{Kind: "apt-source", Action: "remove", Name: sourcePath}, keyChange("remove")}))
		})

		It("removes nothing that DevEx did not write", func() {
			Expect(plan(request("uninstall", src))[0].Changes).To(Equal([]sdk.Change{pkg("remove")}))
		})

		It("fails where the install would fail", func() {
			add(src)
			renamed := src
			renamed.Name = "renamed"
			duplicate := main.APTItem{PackagesItem: sdk.PackagesItem{ID: "second", Packages: []string{"second"}}, Sources: []main.APTSource{renamed}}
			resp, err := run(sdktest.NewRequest("install").Item(duplicate).DryRun(true).Build())
			Expect(err).To(HaveOccurred())
			Expect(resp.Results[0].Error).To(ContainSubstring("duplicates DevEx source"))
			// A channel switch checks the new option while the old one is installed.
			Expect(plan(request("install", renamed))[0].Status).To(Equal(sdk.StatusPlanned))
			// An install fails on it, so the preview says so.
			desc, err := sdktest.DescribeProvider(context.Background(), plugin, request("install", renamed).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Notes).To(ContainElement(ContainSubstring("installing vendor-app fails unless that source is removed first")))
			_, err = run(request("add-repository", renamed).Build())
			Expect(err).To(MatchError(ContainSubstring("duplicates DevEx source")))
		})

		It("leaves files that a pre-install hook can still change to the install", func() {
			Expect(os.WriteFile(keyPath, binaryKey(other), 0o644)).To(Succeed())
			resp, err := run(request("install", src).DryRun(true).Build())
			Expect(err).To(HaveOccurred())
			Expect(resp.Results[0].Error).To(ContainSubstring("does not match pinned fingerprint"))
			GinkgoT().Setenv("DEVEX_PRE_INSTALL_HOOKS", "1")
			Expect(plan(request("install", src))[0].Status).To(Equal(sdk.StatusPlanned))
		})

		It("describes the same changes", func() {
			details := func(command string) []string {
				desc, err := sdktest.DescribeProvider(context.Background(), plugin, request(command, src).Build())
				Expect(err).NotTo(HaveOccurred())
				out := make([]string, 0, len(desc.Actions))
				for _, action := range desc.Actions {
					out = append(out, action.Detail)
				}
				return out
			}
			Expect(details("install")).To(Equal([]string{
				"Install pinned GPG key from vendor.asc at " + keyPath,
				"Configure deb822 APT repository https://vendor.example/apt stable main in " + sourcePath,
				"Install APT package vendor-app",
			}))
			add(src)
			Expect(details("install")).To(Equal([]string{"Install APT package vendor-app"}))
			Expect(details("upgrade")).To(Equal([]string{"Upgrade APT package vendor-app"}))
			extend(0)
			writeConfig("vendor.asc", armoredKeyring(vendor))
			Expect(details("install")).To(HaveExactElements("Update pinned GPG key from vendor.asc at "+keyPath, "Install APT package vendor-app"))
			Expect(details("upgrade")).To(HaveExactElements("Update pinned GPG key at "+keyPath, "Upgrade APT package vendor-app"))
		})
	})

	// The keys are from the vendors' own packages. Each package writes its
	// repository entry itself unless there is one: ChatGPT looks for a file
	// named chatgpt.sources, Claude Desktop for the address.
	DescribeTable("writes vendors without a key address and without hooks", func(name, uri, fingerprint string, useFile bool) {
		data, err := os.ReadFile(filepath.Join("testdata", "keys", name+".asc"))
		Expect(err).NotTo(HaveOccurred())
		src := main.APTSource{Name: name, URI: uri, Suites: []string{"stable"}, Components: []string{"main"}, Arch: []string{"amd64"}, KeyFingerprint: fingerprint}
		if useFile {
			writeConfig("files/keys/"+name+".asc", data)
			src.KeyFile, src.KeyFileRoot = "files/keys/"+name+".asc", config
		} else {
			src.KeyData = string(data)
		}
		now = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
		writeFakeReleaseIndex(listsDir, uri, "stable")
		add(src)
		written, err := os.ReadFile(filepath.Join(etcDir, "keyrings", name+".gpg"))
		Expect(err).NotTo(HaveOccurred())
		keys, err := openpgp.ReadKeyRing(bytes.NewReader(written))
		Expect(err).NotTo(HaveOccurred())
		Expect(keys).To(HaveLen(1))
		Expect(fingerprintOf(keys[0])).To(Equal(strings.ReplaceAll(fingerprint, " ", "")))
		Expect(filepath.Join(etcDir, "sources.list.d", name+".sources")).To(BeARegularFile())
	},
		Entry("Claude Desktop", "claude-desktop", "https://downloads.claude.ai/claude-desktop/apt/stable", "31DD DE24 DDFA B679 F42D 7BD2 BAA9 29FF 1A7E CACE", true),
		Entry("ChatGPT", "chatgpt", "https://persistent.oaistatic.com/codex-app-prod/linux/deb", "3BFA 0E4A E8B8 CC16 A2D9 BA68 4A3B 4A56 6C46 60E4", false))
})
