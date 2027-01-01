//go:build windows

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/sys/windows"
)

type tamperResult struct {
	overwriteErr error
	deleteErr    error
	renameErr    error
}

func attemptTamper(scriptPath string) tamperResult {
	return tamperResult{
		overwriteErr: os.WriteFile(scriptPath, []byte("Write-Host 'tampered'\n"), 0o600),
		deleteErr:    os.Remove(scriptPath),
		renameErr:    os.Rename(scriptPath, scriptPath+".moved"),
	}
}

func psLiteral(p string) string {
	return "'" + strings.ReplaceAll(p, "'", "''") + "'"
}

var _ = Describe("Windows script file lock across verification and execution (#448)", func() {
	var (
		plugin      *CurlpipePlugin
		workDir     string
		startedPath string
		releasePath string
		ranPath     string
		scriptBody  []byte
		signer      *openpgp.Entity
		keyPath     string
		fingerprint string
		scope       string
	)

	BeforeEach(func() {
		DeferCleanup(SetTargetOS("windows"))
		DeferCleanup(sdk.SetArtifactDirsForTesting(GinkgoT().TempDir(), GinkgoT().TempDir()))
		DeferCleanup(SetUserPath(func() (string, error) { return "", nil }))
		GinkgoT().Setenv("DEVEX_STATE_DIR", GinkgoT().TempDir())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		GinkgoT().Setenv("PSModulePath", os.Getenv("PSModulePath"))
		sdktest.CloseStdin(GinkgoT())

		scope = "user"
		if windows.GetCurrentProcessToken().IsElevated() {
			scope = "system"
		}

		plugin = NewCurlpipePlugin()
		workDir = GinkgoT().TempDir()
		startedPath = filepath.Join(workDir, "started.txt")
		releasePath = filepath.Join(workDir, "release.txt")
		ranPath = filepath.Join(workDir, "ran.txt")
		scriptBody = []byte(fmt.Sprintf(
			"Set-Content -LiteralPath %s -Value 'started' -Encoding Ascii\r\n"+
				"while (-not (Test-Path -LiteralPath %s)) { Start-Sleep -Milliseconds 20 }\r\n"+
				"Set-Content -LiteralPath %s -Value 'original-content-ran' -Encoding Ascii\r\n",
			psLiteral(startedPath),
			psLiteral(releasePath),
			psLiteral(ranPath),
		))

		signer, keyPath, fingerprint = newTestSigner("win-lock")
	})

	startRunWatcher := func(getPath func() string) <-chan tamperResult {
		done := make(chan tamperResult, 1)
		go func() {
			defer close(done)
			deadline := time.Now().Add(20 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(startedPath); err == nil {
					res := attemptTamper(getPath())
					_ = os.WriteFile(releasePath, []byte("go"), 0o600)
					done <- res
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
			_ = os.WriteFile(releasePath, []byte("timeout"), 0o600)
		}()
		return done
	}

	It("blocks overwrite, delete, and rename during signature fetch and real powershell.exe execution", func() {
		sigBytes := signOpenPGPMessage(signer, scriptBody)

		var (
			mu           sync.Mutex
			capturedPath string
			duringSig    tamperResult
			sigChecked   bool
		)
		getPath := func() string {
			mu.Lock()
			defer mu.Unlock()
			return capturedPath
		}

		oldDownload := downloadArtifact
		DeferCleanup(func() { downloadArtifact = oldDownload })
		downloadArtifact = func(_ context.Context, _, destination string) error {
			mu.Lock()
			capturedPath = destination
			mu.Unlock()
			return os.WriteFile(destination, scriptBody, 0o600)
		}

		mux := http.NewServeMux()
		const sigPath = "/jdx/mise/releases/latest/download/install.ps1.sig"
		mux.HandleFunc(sigPath, func(w http.ResponseWriter, r *http.Request) {
			res := attemptTamper(getPath())
			mu.Lock()
			duringSig = res
			sigChecked = true
			mu.Unlock()
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(sigBytes))
		})
		server := httptest.NewServer(mux)
		DeferCleanup(server.Close)

		runWatcher := startRunWatcher(getPath)
		req := sdktest.NewRequest(sdk.CommandInstall).Scope(scope).Item(CurlpipeItem{
			DownloadItemBase: sdk.DownloadItemBase{ID: "mise"},
			URL:              "https://mise.run/powershell",
			InstalledBinary:  "mise",
			Verification: sdk.ArtifactVerification{
				Policy:        "required",
				SignatureURL:  server.URL + sigPath,
				PublicKeyPath: keyPath,
				Fingerprint:   fingerprint,
			},
		}).Build()

		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))

		duringRun, ok := <-runWatcher
		Expect(ok).To(BeTrue(), "script did not reach started marker")

		mu.Lock()
		checked := sigChecked
		sigRes := duringSig
		scriptPath := capturedPath
		mu.Unlock()

		Expect(checked).To(BeTrue())
		Expect(sigRes.overwriteErr).To(HaveOccurred(), "overwrite must fail while signature is fetched")
		Expect(sigRes.deleteErr).To(HaveOccurred(), "delete must fail while signature is fetched")
		Expect(sigRes.renameErr).To(HaveOccurred(), "rename must fail while signature is fetched")

		Expect(duringRun.overwriteErr).To(HaveOccurred(), "overwrite must fail while script runs")
		Expect(duringRun.deleteErr).To(HaveOccurred(), "delete must fail while script runs")
		Expect(duringRun.renameErr).To(HaveOccurred(), "rename must fail while script runs")

		ranContent, err := fs.ReadFile(os.DirFS(workDir), "ran.txt")
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.TrimSpace(string(ranContent))).To(Equal("original-content-ran"))
		Expect(scriptPath).NotTo(BeAnExistingFile(), "lock must be released before temp script removal")
	})

	It("locks a script served from the SHA256 cache and re-verifies it before running powershell.exe", func() {
		cacheDir := GinkgoT().TempDir()
		DeferCleanup(sdk.SetArtifactDirsForTesting(cacheDir, GinkgoT().TempDir()))
		digest := fmt.Sprintf("%x", sha256.Sum256(scriptBody))
		Expect(os.WriteFile(filepath.Join(cacheDir, digest), scriptBody, 0o600)).To(Succeed())

		oldDownload := downloadArtifact
		DeferCleanup(func() { downloadArtifact = oldDownload })
		downloadArtifact = func(_ context.Context, _, _ string) error {
			return errors.New("unexpected download on cache hit")
		}

		var (
			mu           sync.Mutex
			capturedPath string
		)
		getPath := func() string {
			mu.Lock()
			defer mu.Unlock()
			return capturedPath
		}
		oldLock := lockScriptForRead
		DeferCleanup(func() { lockScriptForRead = oldLock })
		lockScriptForRead = func(p string) (io.Closer, error) {
			mu.Lock()
			capturedPath = p
			mu.Unlock()
			return oldLock(p)
		}

		runWatcher := startRunWatcher(getPath)
		req := sdktest.NewRequest(sdk.CommandInstall).Scope(scope).Item(CurlpipeItem{
			DownloadItemBase: sdk.DownloadItemBase{ID: "mise"},
			URL:              "https://mise.run/powershell",
			InstalledBinary:  "mise",
			Verification: sdk.ArtifactVerification{
				Policy: "required",
				SHA256: digest,
			},
		}).Build()

		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))

		duringRun, ok := <-runWatcher
		Expect(ok).To(BeTrue(), "cached script did not reach started marker")
		Expect(duringRun.overwriteErr).To(HaveOccurred(), "overwrite must fail while cached script runs")
		Expect(duringRun.deleteErr).To(HaveOccurred(), "delete must fail while cached script runs")
		Expect(duringRun.renameErr).To(HaveOccurred(), "rename must fail while cached script runs")

		ranContent, err := fs.ReadFile(os.DirFS(workDir), "ran.txt")
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.TrimSpace(string(ranContent))).To(Equal("original-content-ran"))
		Expect(getPath()).NotTo(BeAnExistingFile())
	})

	It("rejects a cached script tampered with before the lock is acquired", func() {
		cacheDir := GinkgoT().TempDir()
		DeferCleanup(sdk.SetArtifactDirsForTesting(cacheDir, GinkgoT().TempDir()))
		digest := fmt.Sprintf("%x", sha256.Sum256(scriptBody))
		Expect(os.WriteFile(filepath.Join(cacheDir, digest), scriptBody, 0o600)).To(Succeed())

		var capturedPath string
		oldLock := lockScriptForRead
		DeferCleanup(func() { lockScriptForRead = oldLock })
		lockScriptForRead = func(p string) (io.Closer, error) {
			capturedPath = p
			Expect(os.WriteFile(p, []byte("Write-Host 'replaced-before-lock'\n"), 0o600)).To(Succeed())
			return oldLock(p)
		}

		req := sdktest.NewRequest(sdk.CommandInstall).Scope(scope).Item(CurlpipeItem{
			DownloadItemBase: sdk.DownloadItemBase{ID: "mise"},
			URL:              "https://mise.run/powershell",
			InstalledBinary:  "mise",
			Verification: sdk.ArtifactVerification{
				Policy: "required",
				SHA256: digest,
			},
		}).Build()

		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("checksum mismatch")))
		Expect(ranPath).NotTo(BeAnExistingFile())
		Expect(capturedPath).NotTo(BeAnExistingFile())
	})

	It("stops the install and removes the temp file when acquiring the script lock fails", func() {
		var capturedPath string
		oldDownload := downloadArtifact
		DeferCleanup(func() { downloadArtifact = oldDownload })
		downloadArtifact = func(_ context.Context, _, destination string) error {
			capturedPath = destination
			return os.WriteFile(destination, scriptBody, 0o600)
		}

		oldLock := lockScriptForRead
		DeferCleanup(func() { lockScriptForRead = oldLock })
		lockScriptForRead = func(string) (io.Closer, error) {
			return nil, errors.New("lock denied")
		}

		req := sdktest.NewRequest(sdk.CommandInstall).Scope(scope).Item(CurlpipeItem{
			DownloadItemBase: sdk.DownloadItemBase{ID: "mise"},
			URL:              "https://mise.run/powershell",
			InstalledBinary:  "mise",
		}).Build()

		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("lock denied")))
		Expect(ranPath).NotTo(BeAnExistingFile())
		Expect(capturedPath).NotTo(BeAnExistingFile())
	})
})
