package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type exitError int

func (c exitError) Error() string { return fmt.Sprintf("exit status %d", int(c)) }
func (c exitError) ExitCode() int { return int(c) }

// fakePC stands in for Windows: its installers change the Installed apps list.
type fakePC struct {
	mutex     sync.Mutex
	products  []product
	signature signature
	declined  bool
	code      int
	onInstall func()
	// signatures overrides signature for one file.
	signatures map[string]signature
	// runs are the programs started directly, and prompts those started through
	// the Windows prompt for administrator rights.
	runs, prompts []string
	// late makes an uninstaller end before the application is gone.
	late bool
	// swapped replaces a program after its signature was checked.
	swapped bool
}

func (pc *fakePC) list() ([]product, error) {
	pc.mutex.Lock()
	defer pc.mutex.Unlock()
	return slices.Clone(pc.products), nil
}

func (pc *fakePC) clear() {
	pc.mutex.Lock()
	defer pc.mutex.Unlock()
	pc.products = nil
}

func (pc *fakePC) change(name, arguments string) {
	chromiumRemoved := pc.code == 19 && strings.Contains(arguments, "uninstall")
	if pc.code != 0 && pc.code != exitRestartRequired && !chromiumRemoved {
		return
	}
	if strings.Contains(arguments, "uninstall") || strings.HasPrefix(arguments, "/x ") {
		if pc.late {
			go func() { time.Sleep(20 * time.Millisecond); pc.clear() }()
			return
		}
		pc.clear()
	} else if pc.onInstall != nil {
		pc.onInstall()
	}
}

// Run is the privilege adapter for programs started directly.
func (pc *fakePC) Run(_ context.Context, plan sdk.ExecutionPlan, _ sdk.OperationIO) error {
	if plan.Elevate || plan.SwitchUser {
		return sdk.NewAuthorizationRequiredError("Windows never changes the rights of a program", nil)
	}
	arguments := commandLine(plan.Args)
	pc.runs = append(pc.runs, plan.Name+" "+arguments)
	pc.change(plan.Name, arguments)
	if pc.code != 0 {
		return exitError(pc.code)
	}
	return nil
}

func (pc *fakePC) script(_ context.Context, script string, input, output any) error {
	data, err := json.Marshal(input)
	if err != nil {
		return err
	}
	var request map[string]any
	if err := json.Unmarshal(data, &request); err != nil {
		return err
	}
	var report any = pc.signature
	if script == elevatedScript {
		name, _ := request["name"].(string)
		arguments, _ := request["arguments"].(string)
		pc.prompts = append(pc.prompts, name+" "+arguments)
		if report = map[string]any{"declined": true}; request["certificate"] != nil && pc.swapped {
			report = map[string]any{"changed": true}
		} else if !pc.declined {
			pc.change(name, arguments)
			report = map[string]any{"code": pc.code}
		}
	} else if script != signatureScript {
		return errors.New("unknown script")
	} else if path, _ := request["path"].(string); pc.signatures != nil {
		if other, ok := pc.signatures[path]; ok {
			report = other
		}
	}
	if data, err = json.Marshal(report); err != nil {
		return err
	}
	return json.Unmarshal(data, output)
}

func certificateOf(organization ...string) []byte {
	GinkgoHelper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	Expect(err).NotTo(HaveOccurred())
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Tool", Organization: organization}, NotAfter: time.Now().Add(time.Hour)}
	data, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	Expect(err).NotTo(HaveOccurred())
	return data
}

var _ = Describe("Vendor downloads on Windows", func() {
	const (
		exe  = "https://vendor.test/app/Tool%20Setup.exe"
		msi  = "https://vendor.test/app/Tool.msi"
		guid = "{12345678-ABCD-abcd-1234-1234567890AB}"
	)
	var (
		site     *vendorSite
		pc       *fakePC
		plugin   *vendorPlugin
		tool     VendorItem
		elevated bool
	)

	BeforeEach(func() {
		sdktest.NewRecorder(GinkgoT())
		site = newVendorSite()
		elevated = false
		resolver := sdk.NewPrivilegeResolver
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			facts := resolver()
			facts.Elevated = elevated
			return facts
		}
		pc = &fakePC{signature: signature{Status: "Valid", Certificate: certificateOf("Tool Inc"), Version: "2.0.0.0"}}
		sdk.DefaultPrivilegeAdapter = pc
		plugin = newPlugin("windows", windowsOS{products: pc.list, script: pc.script})
		tool = VendorItem{ItemBase: sdk.ItemBase{ID: "tool"}, URL: exe, Publisher: "Tool Inc", Product: "Tool Desktop",
			InstallArgs: []string{"install", "--quiet", "--dir=C:\\My Tools"}, UninstallArgs: []string{"uninstall", "--quiet"},
			Verification: sdk.ArtifactVerification{Policy: "required", ChecksumURL: sums}}
		site.publish(exe, "installer 2.0")
		pc.onInstall = func() {
			pc.products = []product{{key: "Tool Desktop", name: "Tool", version: "2.0", uninstall: `"C:\Apps\Tool\Tool Setup.exe" "uninstall"`, scope: sdk.ScopeUser}}
		}
	})

	It("uses the declared format for a latest link and still checks its signer", func() {
		tool.URL = "https://vendor.test/latest/win32/x64-1.2"
		tool.Format = "exe"
		tool.Verification = sdk.ArtifactVerification{}
		site.redirects[tool.URL] = exe
		pc.signature.Status = "NotSigned"
		_, err := send(plugin, sdk.CommandInstall, "", tool)
		Expect(err).To(MatchError(ContainSubstring("NotSigned")))
		Expect(pc.runs).To(BeEmpty())

		pc.signature.Status = "Valid"
		_, err = send(plugin, sdk.CommandInstall, "", tool)
		Expect(err).NotTo(HaveOccurred())
		Expect(pc.runs).To(ConsistOf(ContainSubstring("download.exe install --quiet")))
		Expect(site.requested).To(Equal([]string{tool.URL, exe, tool.URL, exe}))
	})

	It("runs the installer for this account without a prompt", func() {
		resp, err := send(plugin, sdk.CommandInstall, "", tool)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[0].Version).To(Equal("2.0"))
		Expect(pc.runs).To(ConsistOf(HaveSuffix(`download.exe install --quiet "--dir=C:\My Tools"`)))
		Expect(pc.prompts).To(BeEmpty())
		program, _, _ := strings.Cut(pc.runs[0], " install")
		Expect(program).NotTo(BeAnExistingFile(), "the download is removed afterwards")
	})

	It("does not cache an unsigned installer", func() {
		pc.signature.Status = "NotSigned"
		for range 2 {
			_, err := send(plugin, sdk.CommandInstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("Windows reports NotSigned")))
		}
		Expect(site.requested).To(Equal([]string{sums, exe, sums, exe}))
		Expect(pc.runs).To(BeEmpty())
	})

	DescribeTable("runs nothing that the vendor didn't sign", func(message string, change func()) {
		change()
		_, err := send(plugin, sdk.CommandInstall, "", tool)
		Expect(err).To(MatchError(ContainSubstring(message)))
		Expect(pc.runs).To(BeEmpty())
		Expect(pc.prompts).To(BeEmpty())
	},
		Entry("another checksum", "checksum mismatch", func() { site.files[exe] = "other" }),
		Entry("no signature", "Windows reports NotSigned", func() { pc.signature = signature{Status: "NotSigned"} }),
		Entry("a changed file", "Windows reports HashMismatch", func() { pc.signature.Status = "HashMismatch" }),
		Entry("another signer", `is signed by "Other Inc", not by "Tool Inc"`, func() { pc.signature.Certificate = certificateOf("Other Inc") }),
		Entry("two signers", `not by "Tool Inc"`, func() { pc.signature.Certificate = certificateOf("Other Inc", "Tool Inc") }),
		Entry("no organization", `is signed by ""`, func() { pc.signature.Certificate = certificateOf() }),
	)

	Context("for all users", func() {
		BeforeEach(func() {
			pc.onInstall = func() {
				pc.products = []product{{key: "Tool Desktop", version: "2.0", uninstall: `"C:\Apps\Tool\Tool Setup.exe" "uninstall"`, scope: sdk.ScopeSystem}}
			}
		})

		It("lets Windows ask once, for the installer only", func() {
			_, err := send(plugin, sdk.CommandInstall, "system", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(pc.runs).To(BeEmpty())
			Expect(pc.prompts).To(ConsistOf(HaveSuffix(`download.exe install --quiet "--dir=C:\My Tools"`)))
		})

		It("changes nothing when the prompt is declined", func() {
			pc.declined = true
			_, err := send(plugin, sdk.CommandInstall, "system", tool)
			Expect(err).To(MatchError(ContainSubstring("declined, so nothing was changed")))
			Expect(pc.products).To(BeEmpty())
		})

		It("needs no prompt in an administrator terminal", func() {
			elevated = true
			_, err := send(plugin, sdk.CommandInstall, "system", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(pc.runs).To(HaveLen(1))
			Expect(pc.prompts).To(BeEmpty())
		})

		It("stops before the download when nobody can answer the prompt", func() {
			GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
			_, err := send(plugin, sdk.CommandInstall, "system", tool)
			Expect(err).To(MatchError(ContainSubstring("Run as administrator")))
			Expect(site.requested).To(BeEmpty())
		})
	})

	It("does not install for an account from an administrator terminal", func() {
		elevated = true
		_, err := send(plugin, sdk.CommandInstall, "", tool)
		Expect(err).To(MatchError(ContainSubstring("without administrator rights")))
		Expect(site.requested).To(BeEmpty())
	})

	DescribeTable("reports a restart as its own result", func(code int, scope string) {
		pc.code = code
		pc.onInstall = nil
		resp, err := send(plugin, sdk.CommandInstall, scope, tool)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(resp.Results[0].Data)).To(MatchJSON(`{"restart_required":true}`))
	},
		Entry("required", exitRestartRequired, ""),
		Entry("required, for all users", exitRestartRequired, "system"),
		Entry("started", exitRestartInitiated, ""),
		Entry("started, for all users", exitRestartInitiated, "system"),
	)

	DescribeTable("fails when the installer is canceled", func(scope string) {
		pc.code = exitCanceled
		_, err := send(plugin, sdk.CommandInstall, scope, tool)
		Expect(err).To(MatchError(ContainSubstring("was canceled")))
	}, Entry("for this account", ""), Entry("for all users", "system"))

	It("fails with the installer's exit code", func() {
		pc.code = 5
		_, err := send(plugin, sdk.CommandInstall, "", tool)
		Expect(err).To(MatchError(ContainSubstring("the installer for Tool Desktop failed with exit code 5")))
		_, err = send(plugin, sdk.CommandInstall, "system", tool)
		Expect(err).To(MatchError(ContainSubstring("exit code 5")))
	})

	It("does not believe an installer that left nothing", func() {
		pc.onInstall = nil
		_, err := send(plugin, sdk.CommandInstall, "", tool)
		Expect(err).To(MatchError(ContainSubstring("reported success, but the application is not there")))
	})

	Context("with an installed version", func() {
		BeforeEach(func() {
			_, err := send(plugin, sdk.CommandInstall, "", tool)
			Expect(err).NotTo(HaveOccurred())
			pc.runs = nil
		})

		It("upgrades it, but never to an older version", func() {
			site.publish(exe, "installer 2.1")
			pc.signature.Version = "2.1.0"
			pc.onInstall = func() { pc.products[0].version = "2.1" }
			pc.runs, tool.UpgradeArgs = nil, []string{"install", "--keep"}
			resp, err := send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
			Expect(pc.runs).To(ConsistOf(HaveSuffix("install --keep")))

			pc.runs, pc.products[0].version = nil, "2.3"
			site.publish(exe, "installer 2.2")
			pc.signature.Version = "2.2.0"
			resp, err = send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(pc.runs).To(BeEmpty())
		})

		It("does not run an installer again that lists another version than its own", func() {
			sum := fmt.Sprintf("%x", sha256.Sum256([]byte("installer 2.1")))
			tool.Verification = sdk.ArtifactVerification{Policy: "required", SHA256: sum}
			site.publish(exe, "installer 2.1")
			pc.signature.Version = "3.1.0.0"
			pc.onInstall = func() { pc.products[0].version = "2.1" }
			for range 2 {
				_, err := send(plugin, sdk.CommandUpgrade, "", tool)
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(pc.runs).To(HaveLen(1))
		})

		It("does not add a second copy for other users", func() {
			site.publish(exe, "installer 2.1")
			_, err := send(plugin, sdk.CommandUpgrade, "system", tool)
			Expect(err).To(MatchError(ContainSubstring("installed for this account only; set scope: user")))
		})

		It("runs the vendor's uninstaller", func() {
			resp, err := send(plugin, sdk.CommandUninstall, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			Expect(pc.runs).To(Equal([]string{`C:\Apps\Tool\Tool Setup.exe uninstall --quiet`}))
		})

		It("recognizes Chromium removal codes only for its signed uninstaller (#1760)", func() {
			pc.code = 20
			tool.ChromiumUninstaller = true
			_, err := send(plugin, sdk.CommandUninstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("exit code 20")))

			pc.code = 19
			resp, err := send(plugin, sdk.CommandUninstall, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			Expect(resp.Results[0].Data).To(BeEmpty())

			_, err = send(plugin, sdk.CommandInstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("exit code 19")))
			pc.onInstall()
			tool.ChromiumUninstaller = false
			_, err = send(plugin, sdk.CommandUninstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("exit code 19")))
		})

		It("reports a pending restart when Chromium returns 29 (#1760)", func() {
			pc.code = 29
			tool.ChromiumUninstaller = true
			resp, err := send(plugin, sdk.CommandUninstall, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
			Expect(string(resp.Results[0].Data)).To(MatchJSON(`{"restart_required":true}`))
		})

		It("waits for an uninstaller that goes on in a copy of itself", func() {
			pc.late, plugin.settle = true, time.Second
			resp, err := send(plugin, sdk.CommandUninstall, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
		})

		It("does not believe an uninstaller that left the application", func() {
			plugin.settle = time.Millisecond
			tool.UninstallArgs = []string{"remove"}
			_, err := send(plugin, sdk.CommandUninstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("still there")))
		})

		It("lets nobody swap an uninstaller that gets administrator rights", func() {
			pc.products[0].scope, elevated = sdk.ScopeSystem, true
			pc.swapped = true
			_, err := send(plugin, sdk.CommandUninstall, "system", tool)
			Expect(err).To(MatchError(ContainSubstring("after DevEx checked who signed it")))
			pc.swapped = false
			_, err = send(plugin, sdk.CommandUninstall, "system", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(pc.runs).To(BeEmpty())
		})

		It("does not accept terms that an uninstall command accepts", func() {
			tool.UninstallArgs = nil
			pc.products[0].quietUninstall = `"C:\Apps\Tool\Tool Setup.exe" uninstall --accept-license`
			_, err := send(plugin, sdk.CommandUninstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("never does that for you")))
			Expect(pc.runs).To(BeEmpty())
		})

		It("does not believe an upgrade that changed nothing", func() {
			site.publish(exe, "installer 2.1")
			pc.signature.Version, pc.onInstall = "2.1.0", nil
			tool.UpgradeArgs = []string{}
			for range 2 {
				pc.runs = nil
				_, err := send(plugin, sdk.CommandUpgrade, "", tool)
				Expect(err).To(MatchError(ContainSubstring("version 2.0 is still there")))
				Expect(pc.runs).To(ConsistOf(HaveSuffix("download.exe ")), "no arguments is a choice too")
			}
		})

		It("does not run an uninstaller that somebody else signed", func() {
			pc.signatures = map[string]signature{`C:\Apps\Tool\Tool Setup.exe`: {Status: "NotSigned"}}
			_, err := send(plugin, sdk.CommandUninstall, "", tool)
			Expect(err).To(MatchError(And(ContainSubstring("nothing was removed"), ContainSubstring("Installed apps"))))
			Expect(pc.runs).To(BeEmpty())
		})

		It("does not replace a version it can't compare", func() {
			pc.products[0].version = "2.0.0-beta.2"
			site.publish(exe, "installer 2.0")
			site.publish(exe, "installer 2.0.0")
			pc.signature.Version = "2.0.0"
			resp, err := send(plugin, sdk.CommandUpgrade, "", tool)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusSkipped))
			Expect(pc.runs).To(BeEmpty())
		})

		It("does not open an uninstaller's window", func() {
			tool.UninstallArgs = nil
			_, err := send(plugin, sdk.CommandUninstall, "", tool)
			Expect(err).To(MatchError(ContainSubstring("without a window")))
			Expect(pc.runs).To(BeEmpty())
		})
	})

	It("refuses an application that is installed twice", func() {
		pc.products = []product{{key: "Tool Desktop", scope: sdk.ScopeUser}, {key: "x", name: "tool desktop", scope: sdk.ScopeSystem}}
		_, err := send(plugin, sdk.CommandIsInstalled, "", tool)
		Expect(err).To(MatchError(ContainSubstring("installed twice")))
	})

	It("refuses a name that two applications have", func() {
		pc.products = []product{{key: "a", name: "Tool Desktop", scope: sdk.ScopeUser}, {key: "b", name: "Tool Desktop", scope: sdk.ScopeUser}}
		_, err := send(plugin, sdk.CommandIsInstalled, "", tool)
		Expect(err).To(MatchError(ContainSubstring("more than one application")))
	})

	It("installs and removes an .msi file with Windows Installer", func() {
		tool.URL, tool.InstallArgs, tool.UninstallArgs = msi, []string{"TOOLS=1"}, nil
		site.publish(msi, "package")
		pc.onInstall = func() {
			pc.products = []product{{key: guid, name: "Tool Desktop", version: "2.0", msi: true, scope: sdk.ScopeUser}}
		}
		_, err := send(plugin, sdk.CommandInstall, "", tool)
		Expect(err).NotTo(HaveOccurred())
		Expect(pc.runs).To(ConsistOf(MatchRegexp(`(?i)\\System32\\msiexec\.exe /i .*download\.msi"? /qn /norestart ALLUSERS=2 MSIINSTALLPERUSER=1 TOOLS=1$`)))
		_, err = send(plugin, sdk.CommandUninstall, "", tool)
		Expect(err).NotTo(HaveOccurred())
		Expect(pc.runs).To(ContainElement(MatchRegexp(`(?i)\\System32\\msiexec\.exe /x ` + regexp.QuoteMeta(guid) + ` /qn /norestart$`)))

		By("refusing a space when an .exe file installed the package")
		tool.URL, tool.UninstallArgs, pc.runs = exe, []string{"LOG=a b"}, nil
		pc.products = []product{{key: guid, name: "Tool Desktop", version: "2.0", msi: true, scope: sdk.ScopeUser}}
		_, err = send(plugin, sdk.CommandUninstall, "", tool)
		Expect(err).To(MatchError(ContainSubstring("can't contain spaces")))
		Expect(pc.runs).To(BeEmpty())
		tool.URL, tool.UninstallArgs, pc.products = msi, nil, nil

		By("asking the package for every user when the entry does")
		pc.onInstall = func() {
			pc.products = []product{{key: `{GUID} /i C:\other.msi`, name: "Tool Desktop", version: "2.0", msi: true, scope: sdk.ScopeSystem}}
		}
		tool.InstallArgs = nil
		_, err = send(plugin, sdk.CommandInstall, "system", tool)
		Expect(err).NotTo(HaveOccurred())
		Expect(pc.prompts).To(ConsistOf(HaveSuffix("/qn /norestart ALLUSERS=1")))

		By("not passing on a product code that isn't one")
		_, err = send(plugin, sdk.CommandUninstall, "system", tool)
		Expect(err).To(MatchError(ContainSubstring("no valid product code")))
		Expect(pc.prompts).To(HaveLen(1))
	})

	It("names the other scope when a package can't be installed for one account", func() {
		tool.URL, tool.InstallArgs, tool.UninstallArgs = msi, nil, nil
		site.publish(msi, "package")
		pc.code = exitFailed
		_, err := send(plugin, sdk.CommandInstall, "", tool)
		Expect(err).To(MatchError(And(ContainSubstring("exit code 1603"), ContainSubstring("scope: system"))))
	})

	It("says when Windows will ask for administrator rights, and why", func() {
		plan, err := describe(plugin, sdk.CommandInstall, "system", tool)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Actions[0].Scope).To(Equal(sdk.ScopeSystem))
		Expect(plan.Downloads[0].Detail).To(ContainSubstring("a valid signature by Tool Inc"))
		Expect(plan.Notes).To(ContainElement(ContainSubstring("administrator rights: it installs for every user")))
		Expect(plan.Notes).To(ContainElement(ContainSubstring("Windows will prompt")))
	})

	It("previews the MSI switches for all users and removal without running either", func() {
		tool.URL = msi
		tool.InstallArgs, tool.UninstallArgs = nil, nil
		plan, err := describe(plugin, sdk.CommandInstall, "system", tool)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Notes).To(ContainElement(ContainSubstring("msiexec /i <download> /qn /norestart ALLUSERS=1")))
		pc.products = []product{{key: guid, name: tool.Product, scope: sdk.ScopeSystem, msi: true}}
		plan, err = describe(plugin, sdk.CommandUninstall, "system", tool)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Notes).To(ContainElement(ContainSubstring("msiexec /x " + guid + " /qn /norestart")))
		Expect(site.requested).To(BeEmpty())
		Expect(pc.prompts).To(BeEmpty())
		Expect(pc.runs).To(BeEmpty())
	})

	It("previews the per-user installer and uninstaller without exposing custom values", func() {
		tool.Product = "c6dbe996-22a9-5998-b542-7abe33da3b83"
		tool.InstallArgs = []string{"install", "/S", "/currentuser", "--key=private", "KEY=private"}
		tool.UninstallArgs = []string{"/S"}
		plan, err := describe(plugin, sdk.CommandInstall, "user", tool)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Notes).To(ContainElement(ContainSubstring("tool with install /S /currentuser --key=<hidden> <hidden>")))
		Expect(plan.Actions[0].Target).To(Equal("tool")) // not the generated key
		Expect(plan.Notes).NotTo(ContainElement(Or(ContainSubstring("private"), ContainSubstring("prompt"))))
		pc.products = []product{{key: tool.Product, name: "Tool", scope: sdk.ScopeUser}}
		plan, err = describe(plugin, sdk.CommandUninstall, "user", tool)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Notes).To(ContainElement(ContainSubstring("uninstaller for tool with /S")))
	})

	DescribeTable("reads an uninstall command", func(command, name string, args []string, ok bool) {
		gotName, gotArgs, gotOK := splitUninstall(command)
		Expect(gotOK).To(Equal(ok))
		Expect(gotName).To(Equal(name))
		Expect(gotArgs).To(Equal(args))
	},
		Entry("quoted", `"C:\My Apps\un.exe" /S /x`, `C:\My Apps\un.exe`, []string{"/S", "/x"}, true),
		Entry("without quotes", `C:\My Apps\un.EXE /S`, `C:\My Apps\un.EXE`, []string{"/S"}, true),
		Entry("without arguments", `"C:\un.exe"`, `C:\un.exe`, nil, true),
		Entry("quoted arguments", `"C:\My Apps\un.exe" "uninstall"  "--dir=x y" /S`, `C:\My Apps\un.exe`, []string{"uninstall", "--dir=x y", "/S"}, true),
		Entry("quotes inside an argument", `"C:\un.exe" --dir="x y"`, `C:\un.exe`, nil, false),
		Entry("an escaped quote", `"C:\un.exe" "C:\x\" /S"`, `C:\un.exe`, nil, false),
		Entry("no end of the program", `"C:\un.exe /S`, "", nil, false),
		Entry("no program", `rundll32 x`, "", nil, false),
		Entry("nothing", "", "", nil, false),
	)

	It("joins arguments the way Windows splits them", func() {
		Expect(commandLine([]string{"a", "", `C:\x y\`, `C:\z\`})).To(Equal(`a "" "C:\x y\\" C:\z\`))
	})

	It("removes the temporary folder after a failure", func() {
		pc.code = 5
		_, err := send(plugin, sdk.CommandInstall, "", tool)
		Expect(err).To(HaveOccurred())
		entries, err := os.ReadDir(os.TempDir())
		Expect(err).NotTo(HaveOccurred())
		for _, entry := range entries {
			Expect(entry.Name()).NotTo(HavePrefix("devex-vendor-"))
		}
	})
})
