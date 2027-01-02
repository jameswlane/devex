package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func newTestSigner(name string) (*openpgp.Entity, string, string) {
	GinkgoHelper()
	signer, err := openpgp.NewEntity(name, "", name+"@example.com", nil)
	Expect(err).NotTo(HaveOccurred())
	keyPath := filepath.Join(GinkgoT().TempDir(), name+".asc")
	file, err := os.OpenFile(keyPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	Expect(err).NotTo(HaveOccurred())
	armored, err := armor.Encode(file, openpgp.PublicKeyType, nil)
	Expect(err).NotTo(HaveOccurred())
	Expect(signer.Serialize(armored)).To(Succeed())
	Expect(armored.Close()).To(Succeed())
	Expect(file.Close()).To(Succeed())
	return signer, keyPath, fmt.Sprintf("%X", signer.PrimaryKey.Fingerprint)
}

func signOpenPGPMessage(signer *openpgp.Entity, content []byte) []byte {
	GinkgoHelper()
	var out bytes.Buffer
	writer, err := openpgp.Sign(&out, signer, nil, nil)
	Expect(err).NotTo(HaveOccurred())
	_, err = writer.Write(content)
	Expect(err).NotTo(HaveOccurred())
	Expect(writer.Close()).To(Succeed())
	return out.Bytes()
}

func serveSignaturePath(sigPath string, signature []byte) *httptest.Server {
	GinkgoHelper()
	mux := http.NewServeMux()
	mux.HandleFunc(sigPath, func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(signature))
	})
	server := httptest.NewServer(mux)
	DeferCleanup(server.Close)
	return server
}

var _ = Describe("Windows PowerShell signature verification and upgrades (#448)", func() {
	var (
		recorder    *sdktest.Recorder
		plugin      *CurlpipePlugin
		scriptBody  []byte
		signer      *openpgp.Entity
		keyPath     string
		fingerprint string
	)

	BeforeEach(func() {
		DeferCleanup(SetTargetOS("windows"))
		DeferCleanup(sdk.SetArtifactDirsForTesting(GinkgoT().TempDir(), GinkgoT().TempDir()))
		DeferCleanup(SetUserPath(func() (string, error) { return "", nil }))
		testhost.SetHome(GinkgoT(), GinkgoT().TempDir())
		GinkgoT().Setenv("DEVEX_STATE_DIR", GinkgoT().TempDir())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		sdktest.CloseStdin(GinkgoT())

		recorder = sdktest.NewRecorder(GinkgoT(), "curl", "powershell.exe", "bash")
		recorder.Fallback("curl", sdktest.Response{Stdout: "200 "})
		plugin = NewCurlpipePlugin()

		scriptBody = []byte("Write-Host 'install mise'\n")
		original := sdk.NewCommandContext
		DeferCleanup(func() { sdk.NewCommandContext = original })
		sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if name == "curl" {
				Expect(os.WriteFile(args[2], scriptBody, 0o600)).To(Succeed())
			}
			return original(ctx, name, args...)
		}

		signer, keyPath, fingerprint = newTestSigner("mise-release")
	})

	signedItem := func(sigURL string) CurlpipeItem {
		return CurlpipeItem{
			DownloadItemBase: sdk.DownloadItemBase{ID: "mise"},
			URL:              "https://mise.run/powershell",
			InstalledBinary:  "mise",
			Verification: sdk.ArtifactVerification{
				Policy:        "required",
				SignatureURL:  sigURL,
				PublicKeyPath: keyPath,
				Fingerprint:   fingerprint,
			},
		}
	}

	It("runs powershell.exe when the OpenPGP signed message verifies", func() {
		const sigPath = "/jdx/mise/releases/latest/download/install.ps1.sig"
		server := serveSignaturePath(sigPath, signOpenPGPMessage(signer, scriptBody))

		req := sdktest.NewRequest(sdk.CommandInstall).Scope("user").Item(signedItem(server.URL + sigPath)).Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{
			Item:    "mise",
			Status:  sdk.StatusInstalled,
			Changes: []sdk.Change{{Kind: "script", Action: "executed", Name: "mise"}},
		}}))
		Expect(recorder.Calls("powershell.exe")).To(HaveLen(1))
	})

	It("fails and never starts powershell.exe when the script is tampered", func() {
		const sigPath = "/jdx/mise/releases/latest/download/install.ps1.sig"
		signedOriginal := signOpenPGPMessage(signer, scriptBody)
		scriptBody = []byte("Write-Host 'tampered'\n")
		server := serveSignaturePath(sigPath, signedOriginal)

		req := sdktest.NewRequest(sdk.CommandInstall).Scope("user").Item(signedItem(server.URL + sigPath)).Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("download integrity verification failed")))
		Expect(recorder.Calls("powershell.exe")).To(BeEmpty())
	})

	It("fails and never starts powershell.exe when the signature is by another key", func() {
		const sigPath = "/jdx/mise/releases/latest/download/install.ps1.sig"
		otherSigner, _, _ := newTestSigner("other-signer")
		server := serveSignaturePath(sigPath, signOpenPGPMessage(otherSigner, scriptBody))

		req := sdktest.NewRequest(sdk.CommandInstall).Scope("user").Item(signedItem(server.URL + sigPath)).Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("download integrity verification failed")))
		Expect(recorder.Calls("powershell.exe")).To(BeEmpty())
	})

	It("fails and never starts powershell.exe when the signature returns HTTP 404", func() {
		server := serveSignaturePath("/other.sig", signOpenPGPMessage(signer, scriptBody))

		req := sdktest.NewRequest(sdk.CommandInstall).Scope("user").Item(signedItem(server.URL + "/missing.sig")).Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("HTTP 404")))
		Expect(recorder.Calls("powershell.exe")).To(BeEmpty())
	})

	It("downloads a script with a signature even when its sha256 is cached, so every check covers the locked file", func() {
		cacheDir := GinkgoT().TempDir()
		DeferCleanup(sdk.SetArtifactDirsForTesting(cacheDir, GinkgoT().TempDir()))
		digest := fmt.Sprintf("%x", sha256.Sum256(scriptBody))
		Expect(os.WriteFile(filepath.Join(cacheDir, digest), scriptBody, 0o600)).To(Succeed())
		const sigPath = "/install.ps1.sig"
		server := serveSignaturePath(sigPath, signOpenPGPMessage(signer, scriptBody))
		item := signedItem(server.URL + sigPath)
		item.Verification.SHA256 = digest

		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Scope("user").Item(item).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("curl")).To(HaveLen(1))
		Expect(recorder.Calls("powershell.exe")).To(HaveLen(1))
	})

	Describe("upgrade pinning with signature_url", func() {
		placeInstalledBinary := func() {
			binDir := filepath.Join(os.Getenv("HOME"), ".local", "bin")
			Expect(os.MkdirAll(binDir, 0o750)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(binDir, "mise.exe"), nil, 0o600)).To(Succeed())
		}

		It("re-runs a signed script that sets latest on every upgrade", func() {
			const sigPath = "/jdx/mise/releases/latest/download/install.ps1.sig"
			server := serveSignaturePath(sigPath, signOpenPGPMessage(signer, scriptBody))
			item := signedItem(server.URL + sigPath)
			item.Latest = true
			placeInstalledBinary()

			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Scope("user").Item(item).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("powershell.exe")).To(HaveLen(1))

			for expected := 2; expected <= 3; expected++ {
				resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUpgrade).Scope("user").Item(item).Build())
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(HaveLen(1))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
				Expect(recorder.Calls("powershell.exe")).To(HaveLen(expected))
			}
		})

		It("keeps treating a signature as a pin without latest, even at a latest address", func() {
			const sigPath = "/jdx/mise/releases/latest/download/install.ps1.sig"
			server := serveSignaturePath(sigPath, signOpenPGPMessage(signer, scriptBody))
			item := signedItem(server.URL + sigPath)
			placeInstalledBinary()

			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Scope("user").Item(item).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("powershell.exe")).To(HaveLen(1))

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUpgrade).Scope("user").Item(item).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "mise", Status: sdk.StatusAlreadyInstalled}}))
			Expect(recorder.Calls("powershell.exe")).To(HaveLen(1))
		})

		It("skips upgrade when sha256 is set alongside a latest signature URL", func() {
			const sigPath = "/jdx/mise/releases/latest/download/install.ps1.sig"
			server := serveSignaturePath(sigPath, signOpenPGPMessage(signer, scriptBody))
			item := signedItem(server.URL + sigPath)
			item.Verification.SHA256 = fmt.Sprintf("%x", sha256.Sum256(scriptBody))
			placeInstalledBinary()

			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Scope("user").Item(item).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("powershell.exe")).To(HaveLen(1))

			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUpgrade).Scope("user").Item(item).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "mise", Status: sdk.StatusAlreadyInstalled}}))
			Expect(recorder.Calls("powershell.exe")).To(HaveLen(1))
		})
	})

	It("shows the redacted signature URL and signer fingerprint in dry run without downloading or running", func() {
		log := &captureLogger{Logger: sdk.NewDefaultLogger(true)}
		plugin.logger = log

		item := CurlpipeItem{
			DownloadItemBase: sdk.DownloadItemBase{ID: "mise"},
			URL:              "https://mise.run/powershell",
			InstalledBinary:  "mise",
			Verification: sdk.ArtifactVerification{
				Policy:       "required",
				SignatureURL: "https://user:secret-pass@github.com/jdx/mise/releases/latest/download/install.ps1.sig?token=secret-tok#frag",
				Fingerprint:  sdk.MiseReleaseKeyFingerprint,
			},
		}
		req := sdktest.NewRequest(sdk.CommandInstall).Scope("user").DryRun(true).Item(item).Build()

		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "mise", Status: sdk.StatusPlanned}}))
		Expect(recorder.Calls("curl")).To(BeEmpty())
		Expect(recorder.Calls("powershell.exe")).To(BeEmpty())

		output := log.buf.String()
		Expect(output).To(ContainSubstring("[DRY RUN] Would verify signature from: https://github.com/jdx/mise/releases/latest/download/install.ps1.sig (fingerprint " + sdk.MiseReleaseKeyFingerprint + ")"))
		Expect(output).NotTo(ContainSubstring("secret-pass"))
		Expect(output).NotTo(ContainSubstring("secret-tok"))

		log.buf.Reset()
		noFP := item
		noFP.Verification.Fingerprint = ""
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Scope("user").DryRun(true).Item(noFP).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(log.buf.String()).To(ContainSubstring("[DRY RUN] Would verify signature from: https://github.com/jdx/mise/releases/latest/download/install.ps1.sig\n"))

		desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Downloads).To(HaveLen(1))
		Expect(desc.Downloads[0].URL).To(Equal("https://mise.run/powershell"))
		Expect(desc.Downloads[0].Verification.SignatureURL).To(Equal(item.Verification.SignatureURL))
		Expect(desc.Downloads[0].Verification.Fingerprint).To(Equal(sdk.MiseReleaseKeyFingerprint))
	})

	Describe("same-release retry on signature mismatch (#1783)", func() {
		const (
			miseWinURL = "https://github.com/jdx/mise/releases/latest/download/install.ps1"
			sigPath    = "/jdx/mise/releases/latest/download/install.ps1.sig"
		)

		installTrackingLock := func() (*sync.Mutex, *bool, *[]string) {
			var (
				mu     sync.Mutex
				held   bool
				events []string
			)
			oldLock := lockScriptForRead
			DeferCleanup(func() { lockScriptForRead = oldLock })
			lockScriptForRead = func(string) (io.Closer, error) {
				mu.Lock()
				defer mu.Unlock()
				Expect(held).To(BeFalse(), "previous script lock must be released before re-locking")
				held = true
				events = append(events, "lock")
				return &trackedLockCloser{fn: func() error {
					mu.Lock()
					defer mu.Unlock()
					Expect(held).To(BeTrue(), "lock closed twice")
					held = false
					events = append(events, "unlock")
					return nil
				}}, nil
			}
			return &mu, &held, &events
		}

		It("retries once when a release publishes between script and signature downloads, unlocking before the second download", func() {
			mu, held, events := installTrackingLock()
			v1 := []byte("Write-Host 'install mise v1'\n")
			v2 := []byte("Write-Host 'install mise v2'\n")
			sigV2 := signOpenPGPMessage(signer, v2)

			var curlCalls, sigCalls atomic.Int32
			oldDownload := downloadArtifact
			DeferCleanup(func() { downloadArtifact = oldDownload })
			downloadArtifact = func(_ context.Context, _, destination string) error {
				mu.Lock()
				isHeld := *held
				mu.Unlock()
				Expect(isHeld).To(BeFalse(), "script lock must not be held while writing the script")
				body := v2
				if curlCalls.Add(1) == 1 {
					body = v1
				}
				return os.WriteFile(destination, body, 0o600)
			}

			mux := http.NewServeMux()
			mux.HandleFunc(sigPath, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				isHeld := *held
				mu.Unlock()
				Expect(isHeld).To(BeTrue(), "script lock must be held during signature verification")
				sigCalls.Add(1)
				http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(sigV2))
			})
			server := httptest.NewServer(mux)
			DeferCleanup(server.Close)

			item := signedItem(server.URL + sigPath)
			item.URL = miseWinURL
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Scope("user").Item(item).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{
				Item:    "mise",
				Status:  sdk.StatusInstalled,
				Changes: []sdk.Change{{Kind: "script", Action: "executed", Name: "mise"}},
			}}))
			Expect(curlCalls.Load()).To(Equal(int32(2)))
			Expect(sigCalls.Load()).To(Equal(int32(2)))
			Expect(recorder.Calls("powershell.exe")).To(HaveLen(1))
			mu.Lock()
			Expect(*held).To(BeFalse())
			Expect(*events).To(Equal([]string{"lock", "unlock", "lock", "unlock"}))
			mu.Unlock()
		})

		It("refuses a tampered script after the second try, bounds requests, releases the lock, and never runs powershell.exe", func() {
			mu, held, events := installTrackingLock()
			sigOrig := signOpenPGPMessage(signer, scriptBody)
			tampered := []byte("Write-Host 'tampered'\n")

			var curlCalls, sigCalls atomic.Int32
			oldDownload := downloadArtifact
			DeferCleanup(func() { downloadArtifact = oldDownload })
			downloadArtifact = func(_ context.Context, _, destination string) error {
				curlCalls.Add(1)
				return os.WriteFile(destination, tampered, 0o600)
			}

			mux := http.NewServeMux()
			mux.HandleFunc(sigPath, func(w http.ResponseWriter, r *http.Request) {
				sigCalls.Add(1)
				http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(sigOrig))
			})
			server := httptest.NewServer(mux)
			DeferCleanup(server.Close)

			item := signedItem(server.URL + sigPath)
			item.URL = miseWinURL
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Scope("user").Item(item).Build())
			Expect(err).To(MatchError(ContainSubstring("download integrity verification failed")))
			Expect(recorder.Calls("powershell.exe")).To(BeEmpty())
			Expect(curlCalls.Load()).To(Equal(int32(2)))
			Expect(sigCalls.Load()).To(Equal(int32(2)))
			mu.Lock()
			Expect(*held).To(BeFalse())
			Expect(*events).To(Equal([]string{"lock", "unlock", "lock", "unlock"}))
			mu.Unlock()
		})

		It("stops after one attempt without running powershell.exe on wrong signer or HTTP 404", func() {
			otherSigner, _, _ := newTestSigner("other-win-signer")
			otherSig := signOpenPGPMessage(otherSigner, scriptBody)

			for _, tc := range []struct {
				name   string
				status int
				sig    []byte
			}{
				{name: "wrong signer", status: http.StatusOK, sig: otherSig},
				{name: "HTTP 404", status: http.StatusNotFound},
			} {
				var curlCalls, sigCalls atomic.Int32
				oldDownload := downloadArtifact
				downloadArtifact = func(_ context.Context, _, destination string) error {
					curlCalls.Add(1)
					return os.WriteFile(destination, scriptBody, 0o600)
				}
				mux := http.NewServeMux()
				mux.HandleFunc(sigPath, func(w http.ResponseWriter, r *http.Request) {
					sigCalls.Add(1)
					if tc.status != http.StatusOK {
						w.WriteHeader(tc.status)
						return
					}
					http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(tc.sig))
				})
				server := httptest.NewServer(mux)

				item := signedItem(server.URL + sigPath)
				item.URL = miseWinURL
				_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Scope("user").Item(item).Build())
				downloadArtifact = oldDownload
				server.Close()

				Expect(err).To(HaveOccurred(), tc.name)
				Expect(recorder.Calls("powershell.exe")).To(BeEmpty(), tc.name)
				Expect(curlCalls.Load()).To(Equal(int32(1)), tc.name)
				Expect(sigCalls.Load()).To(Equal(int32(1)), tc.name)
			}
		})
	})
})

type trackedLockCloser struct {
	fn func() error
}

func (c *trackedLockCloser) Close() error { return c.fn() }

type captureLogger struct {
	sdk.Logger
	buf bytes.Buffer
}

func (l *captureLogger) Printf(format string, args ...any) {
	_, _ = fmt.Fprintf(&l.buf, format, args...)
}
