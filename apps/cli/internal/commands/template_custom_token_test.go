package commands_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

var _ = Describe("Private custom templates", func() {
	const token = "made-up-token-7f3a9c"

	var (
		home string
		site http.Handler
	)

	// startServer serves the template to requests that pass allow, and returns the credentials each request carried.
	startServer := func(start func(http.Handler) *httptest.Server, handle http.HandlerFunc) (string, func() []string) {
		var mu sync.Mutex
		var seen []string
		server := start(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, password, _ := r.BasicAuth()
			mu.Lock()
			seen = append(seen, password+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			mu.Unlock()
			handle(w, r)
		}))
		DeferCleanup(server.Close)
		return server.URL, func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), seen...)
		}
	}
	authorized := func(r *http.Request) bool {
		_, password, _ := r.BasicAuth()
		return password == token || r.Header.Get("Authorization") == "Bearer "+token
	}
	askForToken := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !authorized(r) {
				w.Header().Set("WWW-Authenticate", `Basic realm="templates"`)
				// Some servers repeat what they were sent; Git prints this text.
				_, password, _ := r.BasicAuth()
				http.Error(w, "rejected "+password, http.StatusUnauthorized)
				return
			}
			next(w, r)
		}
	}
	// redirect sends the first request of a download or a clone to the same path on another server.
	redirect := func(w http.ResponseWriter, r *http.Request, server string) {
		target := "/template.git/info/refs?service=git-upload-pack"
		if strings.HasSuffix(r.URL.Path, ".zip") {
			target = "/template.zip"
		}
		http.Redirect(w, r, server+target, http.StatusFound)
	}
	serveSite := func(w http.ResponseWriter, r *http.Request) { site.ServeHTTP(w, r) }

	install := func(args ...string) (string, error) {
		GinkgoHelper()
		cmd := commands.NewTemplateCustomCmd(nil, config.CrossPlatformSettings{HomeDir: home})
		var stderr bytes.Buffer
		cmd.SetOut(&stderr)
		cmd.SetErr(&stderr)
		cmd.SetArgs(append([]string{"install", "private-template"}, args...))
		stdout, err := captureCmdStdout(func() error { return cmd.ExecuteContext(context.Background()) })
		output := stdout + stderr.String()
		if err != nil {
			output += err.Error()
		}
		return output, err
	}
	// Git's trace is in home too, so this also covers the arguments of every Git process.
	expectNoToken := func(output string) {
		GinkgoHelper()
		forms := []string{token, base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))}
		for _, form := range forms {
			Expect(output).NotTo(ContainSubstring(form))
		}
		files := os.DirFS(home)
		Expect(fs.WalkDir(files, ".", func(path string, entry fs.DirEntry, err error) error {
			if err != nil || !entry.Type().IsRegular() {
				return err
			}
			data, err := fs.ReadFile(files, path)
			for _, form := range forms {
				Expect(bytes.Contains(data, []byte(form))).To(BeFalse(), "%s contains the token", path)
			}
			return err
		})).To(Succeed())
	}
	installed := func() []string {
		GinkgoHelper()
		var found []string
		Expect(filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && entry.Name() == "app.yaml" {
				found = append(found, path)
			}
			return err
		})).To(Succeed())
		return found
	}

	BeforeEach(func() {
		if _, err := exec.LookPath("git"); err != nil {
			Skip("git is required")
		}
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv(templates.TemplateAuthEnv, "")
		GinkgoT().Setenv("GIT_CONFIG_NOSYSTEM", "1")
		GinkgoT().Setenv("GIT_TERMINAL_PROMPT", "0")
		GinkgoT().Setenv("GIT_ASKPASS", "")
		GinkgoT().Setenv("GIT_SSL_NO_VERIFY", "true")

		work, web := GinkgoT().TempDir(), GinkgoT().TempDir()
		git := func(args ...string) {
			GinkgoHelper()
			output, err := exec.Command("git", testhelper.GitArgs(work, append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)...).CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), string(output))
		}
		GinkgoT().Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
		files := map[string]string{
			"manifest.yaml": "id: private-template\nname: Private\nversion: 1.0.0\nfiles: [app.yaml]\n",
			"app.yaml":      "apps: []\n",
		}
		archive, err := os.Create(filepath.Join(web, "template.zip"))
		Expect(err).NotTo(HaveOccurred())
		writer := zip.NewWriter(archive)
		for name, content := range files {
			Expect(os.WriteFile(filepath.Join(work, name), []byte(content), 0o600)).To(Succeed())
			entry, err := writer.Create(name)
			Expect(err).NotTo(HaveOccurred())
			_, err = entry.Write([]byte(content))
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(writer.Close()).To(Succeed())
		Expect(archive.Close()).To(Succeed())
		git("init", "--quiet")
		git("add", ".")
		git("commit", "--quiet", "--message", "template")
		git("clone", "--quiet", "--bare", ".", filepath.Join(web, "template.git"))
		git("--git-dir", filepath.Join(web, "template.git"), "update-server-info")
		site = http.FileServer(http.Dir(web))

		// A helper that saves what it is given, as many people have.
		gitConfig := filepath.Join(home, "gitconfig")
		Expect(os.WriteFile(gitConfig, []byte("[credential]\n\thelper = \"store --file='"+filepath.ToSlash(filepath.Join(home, "saved-credentials"))+"'\"\n"), 0o600)).To(Succeed())
		GinkgoT().Setenv("GIT_CONFIG_GLOBAL", gitConfig)
		GinkgoT().Setenv("GIT_TRACE", filepath.Join(home, "git-trace"))
		GinkgoT().Setenv("GIT_TRACE_CURL", filepath.Join(home, "curl-trace"))
		GinkgoT().Setenv("GIT_TRACE2_EVENT", filepath.Join(home, "event-trace"))
		GinkgoT().Setenv("GIT_TRACE2_ENV_VARS", templates.TemplateAuthEnv)

		original := http.DefaultTransport
		DeferCleanup(func() { http.DefaultTransport = original })
		// Every httptest TLS server uses the same certificate.
		tls := httptest.NewTLSServer(http.NotFoundHandler())
		DeferCleanup(tls.Close)
		http.DefaultTransport = tls.Client().Transport
	})

	DescribeTable("installs with the token and keeps it out of output, arguments and files", func(env string, args ...string) {
		server, seen := startServer(httptest.NewTLSServer, askForToken(serveSite))
		GinkgoT().Setenv(templates.TemplateAuthEnv, env)
		args[1] = server + args[1]

		output, err := install(args...)

		Expect(err).NotTo(HaveOccurred())
		Expect(installed()).To(HaveLen(1))
		Expect(seen()).To(ContainElement(ContainSubstring(token)))
		if args[0] == "--git" {
			Expect(fs.ReadFile(os.DirFS(home), "git-trace")).To(ContainSubstring("clone"))
		}
		expectNoToken(output)
	},
		Entry("from Git", "", "--git", "/template.git", "--private", "--token", token),
		Entry("from Git without --private", "", "--git", "/template.git", "--token", token),
		Entry("from Git with the environment variable", token, "--git", "/template.git"),
		Entry("from an archive", "", "--http", "/template.zip", "--token", token),
		Entry("from an archive with the environment variable", token, "--http", "/template.zip"),
	)

	DescribeTable("hides a token that the server repeats in its error", func(verbose string) {
		server, _ := startServer(httptest.NewTLSServer, func(w http.ResponseWriter, r *http.Request) {
			_, password, _ := r.BasicAuth()
			w.Header().Set("WWW-Authenticate", `Basic realm="templates"`)
			http.Error(w, "rejected "+password+" "+r.Header.Get("Authorization"), http.StatusUnauthorized)
		})
		if verbose != "" {
			GinkgoT().Setenv(verbose, "1")
			GinkgoT().Setenv("GIT_TRACE_REDACT", "0")
		}

		output, err := install("--git", server+"/template.git", "--private", "--token", token)

		Expect(err).To(HaveOccurred())
		Expect(output).To(ContainSubstring("rejected [REDACTED] Basic [REDACTED]"))
		expectNoToken(output)
	},
		Entry("in Git's message", ""),
		Entry("with GIT_CURL_VERBOSE", "GIT_CURL_VERBOSE"),
	)

	DescribeTable("does not send the token to another server after a redirect", func(start func(http.Handler) *httptest.Server, flag, path string) {
		other, otherSeen := startServer(start, askForToken(serveSite))
		server, seen := startServer(httptest.NewTLSServer, askForToken(func(w http.ResponseWriter, r *http.Request) {
			redirect(w, r, other)
		}))

		output, err := install(flag, server+path, "--token", token)

		Expect(err).To(HaveOccurred())
		Expect(seen()).To(ContainElement(ContainSubstring(token)))
		Expect(otherSeen()).NotTo(BeEmpty())
		Expect(otherSeen()).To(HaveEach(BeEmpty()))
		expectNoToken(output)
	},
		Entry("Git", httptest.NewTLSServer, "--git", "/template.git"),
		Entry("Git, unencrypted", httptest.NewServer, "--git", "/template.git"),
		Entry("archive", httptest.NewTLSServer, "--http", "/template.zip"),
		Entry("archive, unencrypted", httptest.NewServer, "--http", "/template.zip"),
	)

	DescribeTable("does not give Git the token for a server it was redirected to", func(start func(http.Handler) *httptest.Server) {
		other, otherSeen := startServer(start, askForToken(serveSite))
		server, _ := startServer(httptest.NewTLSServer, func(w http.ResponseWriter, r *http.Request) {
			redirect(w, r, other)
		})

		output, err := install("--git", server+"/template.git", "--token", token)

		Expect(err).To(HaveOccurred())
		Expect(otherSeen()).NotTo(BeEmpty())
		Expect(otherSeen()).To(HaveEach(BeEmpty()))
		expectNoToken(output)
	},
		Entry("encrypted", httptest.NewTLSServer),
		Entry("unencrypted", httptest.NewServer),
	)

	It("keeps sending the token after a redirect on the same server", func() {
		server, _ := startServer(httptest.NewTLSServer, askForToken(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/old.zip" {
				http.Redirect(w, r, "/template.zip", http.StatusFound)
				return
			}
			serveSite(w, r)
		}))

		_, err := install("--http", server+"/old.zip", "--token", token)

		Expect(err).NotTo(HaveOccurred())
		Expect(installed()).To(HaveLen(1))
	})

	DescribeTable("refuses to send the token unencrypted", func(flag, path string) {
		server, seen := startServer(httptest.NewServer, serveSite)

		output, err := install(flag, server+path, "--token", token)

		Expect(err).To(MatchError(ContainSubstring("use an https:// URL")))
		Expect(seen()).To(BeEmpty())
		expectNoToken(output)

		_, err = install(flag, server+path)
		Expect(err).NotTo(HaveOccurred(), "a public template still installs over http")
	},
		Entry("Git", "--git", "/template.git"),
		Entry("archive", "--http", "/template.zip"),
	)

	DescribeTable("refuses a token in the URL, which DevEx saves", func(flag, path, user string) {
		server, seen := startServer(httptest.NewTLSServer, serveSite)

		output, err := install(flag, strings.Replace(server, "https://", "https://"+user+"@", 1)+path, "--token", token)

		Expect(err).To(MatchError(ContainSubstring("remove it from the URL")))
		Expect(seen()).To(BeEmpty())
		expectNoToken(output)
	},
		Entry("Git", "--git", "/template.git", "user:"+token),
		Entry("Git, as an encoded username", "--git", "/template.git", strings.Replace(token, "m", "%6D", 1)),
		Entry("archive", "--http", "/template.zip", "user:"+token),
		Entry("archive, encoded in the query", "--http", "/template.zip?key="+strings.Replace(token, "m", "%6D", 1), "user"),
	)

	It("does not send the token to another server that a repository takes its objects from", func() {
		other, otherSeen := startServer(httptest.NewServer, serveSite)
		server, _ := startServer(httptest.NewTLSServer, askForToken(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/objects/info/http-alternates"):
				http.ServeContent(w, r, "http-alternates", time.Time{}, strings.NewReader(other+"/template.git/objects\n"))
			case strings.Contains(r.URL.Path, "/objects/"):
				http.NotFound(w, r)
			default:
				serveSite(w, r)
			}
		}))
		GinkgoT().Setenv("GIT_CONFIG_COUNT", "1")
		GinkgoT().Setenv("GIT_CONFIG_KEY_0", "http.followRedirects")
		GinkgoT().Setenv("GIT_CONFIG_VALUE_0", "true")

		output, err := install("--git", server+"/template.git", "--token", token)

		Expect(err).To(HaveOccurred())
		Expect(otherSeen()).To(BeEmpty())
		expectNoToken(output)
	})

	DescribeTable("compares the server after a redirect", func(target, credentials string) {
		var hosts []string
		transport := http.DefaultTransport
		http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hosts = append(hosts, r.URL.Host+" "+r.Header.Get("Authorization"))
			response := httptest.NewRecorder()
			if len(hosts) == 1 {
				response.Header().Set("Location", "https://"+target+"/template.zip")
				response.WriteHeader(http.StatusFound)
			} else {
				response.WriteHeader(http.StatusUnauthorized)
			}
			result := response.Result()
			result.Request = r
			return result, nil
		})
		DeferCleanup(func() { http.DefaultTransport = transport })

		_, err := install("--http", "https://i.example/template.zip", "--token", token)

		Expect(err).To(HaveOccurred())
		Expect(hosts).To(Equal([]string{"i.example Bearer " + token, target + " " + credentials}))
	},
		Entry("the same name in capitals", "I.EXAMPLE", "Bearer "+token),
		Entry("the default port", "i.example:443", "Bearer "+token),
		Entry("another port", "i.example:8443", ""),
		Entry("another name that only looks the same", "İ.example", ""),
	)

	It("lets an empty --token turn off the environment variable", func() {
		server, _ := startServer(httptest.NewServer, serveSite)
		GinkgoT().Setenv(templates.TemplateAuthEnv, token)

		_, err := install("--http", server+"/template.zip", "--token", "")

		Expect(err).NotTo(HaveOccurred())
	})

	It("refuses a URL it can't decode, because the token could be in it", func() {
		server, seen := startServer(httptest.NewTLSServer, serveSite)

		output, err := install("--http", strings.Replace(server, "https://", "https://"+strings.Replace(token, "m", "%6D", 1)+"@", 1)+"/template.zip?key=%", "--token", token)

		Expect(err).To(MatchError(ContainSubstring("URL is not valid")))
		Expect(seen()).To(BeEmpty())
		expectNoToken(output)
	})

	It("refuses a token with a line break, which Git would read as another answer", func() {
		server, seen := startServer(httptest.NewTLSServer, serveSite)

		output, err := install("--git", server+"/template.git", "--token", token+"\nhost=other.example.com")

		Expect(err).To(MatchError(ContainSubstring("line break")))
		Expect(seen()).To(BeEmpty())
		expectNoToken(output)
	})

	It("says that a local template doesn't use the token", func() {
		source := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(source, "manifest.yaml"), []byte("id: private-template\nfiles: []\n"), 0o600)).To(Succeed())

		output, err := install("--local", source, "--token", token)

		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("the token is not used"))
		expectNoToken(output)
	})
})
