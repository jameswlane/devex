//go:build e2e

package e2enative_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/types"
)

const publicRegistry = "https://registry.devex.sh"

// machine is the runner's real user account: the suite uses no temporary home.
type machine struct {
	home, binary, work, registry string
	dirs                         devexpaths.Dirs
	powerShell                   bool
}

// environment is what a new terminal would pass to the CLI.
func (m *machine) environment() []string {
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return key == "CI" || key == "GITHUB_ACTIONS" || key == "SHELL" ||
			strings.HasPrefix(key, "DEVEX_") || strings.HasPrefix(key, "XDG_")
	})
	if m.powerShell {
		env = slices.DeleteFunc(env, func(entry string) bool {
			key, _, _ := strings.Cut(entry, "=")
			return strings.EqualFold(key, "SHELL") || strings.EqualFold(key, "PSExecutionPolicyPreference") || strings.EqualFold(key, "PSModulePath")
		})
	} else {
		env = append(env, "SHELL="+loginShell())
	}
	return append(env, "DEVEX_PLUGIN_REGISTRY_URL="+m.registry)
}

// run returns the command's standard output, and an error that includes both streams.
func (m *machine) run(name string, args ...string) (string, error) {
	GinkgoHelper()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env, cmd.WaitDelay = m.work, m.environment(), 5*time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	transcript := fmt.Sprintf("$ %s %s\n%s\nstderr:\n%s\nresult: %v\n", name, strings.Join(args, " "), stdout.String(), stderr.String(), err)
	GinkgoWriter.Print(transcript)
	if err != nil {
		err = fmt.Errorf("%s", transcript)
	}
	return strings.ReplaceAll(stdout.String(), "\r\n", "\n"), err
}

func (m *machine) devex(args ...string) string {
	GinkgoHelper()
	output, err := m.run(m.binary, args...)
	Expect(err).NotTo(HaveOccurred())
	return output
}

// caffeinateProcess matches the caffeinate that DevEx starts in a list of parent
// process IDs and commands. Homebrew runs its own, with other arguments.
var caffeinateProcess = regexp.MustCompile(`(?m)^ *(\d+) /usr/bin/caffeinate -i -s -w (\d+)$`)

// caffeinates lists those processes, each as the whole line, the parent process
// ID, and the ID of the process it waits for. One that outlives DevEx gets
// another parent.
func caffeinates() ([][]string, error) {
	if runtime.GOOS != "darwin" {
		return nil, nil
	}
	output, err := exec.Command("/bin/ps", "-axo", "ppid=,args=").Output()
	return caffeinateProcess.FindAllStringSubmatch(string(output), -1), err
}

// machineName is the name of the folder in machines/ that DevEx looks for.
func (m *machine) machineName() string {
	GinkgoHelper()
	name, err := os.Hostname()
	if runtime.GOOS == "darwin" {
		name, err = m.run("scutil", "--get", "LocalHostName")
	}
	Expect(err).NotTo(HaveOccurred())
	name, _, _ = strings.Cut(strings.TrimSpace(name), ".")
	return strings.ToLower(name)
}

// watchCaffeinate looks for DevEx's caffeinate until the returned function is
// called, which reports whether it ran and fails if it is still there.
func (m *machine) watchCaffeinate() func() bool {
	stop, seen := make(chan struct{}), make(chan bool)
	go func() {
		found := false
		for {
			select {
			case <-stop:
				seen <- found
				return
			case <-time.After(50 * time.Millisecond):
				running, _ := caffeinates()
				found = found || slices.ContainsFunc(running, func(process []string) bool { return process[1] == process[2] })
			}
		}
	}()
	return func() bool {
		GinkgoHelper()
		close(stop)
		found := <-seen
		left, err := caffeinates()
		Expect(err).NotTo(HaveOccurred())
		Expect(left).To(BeEmpty(), "caffeinate must end with the install")
		return found
	}
}

// loginShell is the shell DevEx writes startup lines for: zsh on a Mac, and Git
// Bash on Windows, which is what sets SHELL there.
func loginShell() string {
	if runtime.GOOS == "windows" {
		return "/usr/bin/bash"
	}
	return "/bin/zsh"
}

func startupFile() string {
	if runtime.GOOS == "windows" {
		return ".bashrc"
	}
	return ".zshrc"
}

// installedTools lists every package the native package manager has put on the
// machine, without asking DevEx.
func (m *machine) installedTools() []string {
	GinkgoHelper()
	if runtime.GOOS != "windows" {
		output, err := m.run("brew", "list", "--versions")
		Expect(err).NotTo(HaveOccurred())
		return strings.Split(strings.TrimSpace(output), "\n")
	}
	// winget keeps portable packages, and the commands it links, in these folders.
	var tools []string
	for _, root := range []string{os.Getenv("ProgramFiles"), filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft")} {
		for _, dir := range []string{"Packages", "Links"} {
			entries, err := os.ReadDir(filepath.Join(root, "WinGet", dir))
			if !os.IsNotExist(err) {
				Expect(err).NotTo(HaveOccurred())
			}
			for _, entry := range entries {
				tools = append(tools, filepath.Join(root, "WinGet", dir, entry.Name()))
			}
		}
	}
	return tools
}

// commandPath is where the package manager puts a tool's command.
func (m *machine) commandPath(name string) string {
	GinkgoHelper()
	if runtime.GOOS == "windows" {
		return filepath.Join(os.Getenv("ProgramFiles"), "WinGet", "Links", name+".exe")
	}
	prefix, err := m.run("brew", "--prefix")
	Expect(err).NotTo(HaveOccurred())
	return filepath.Join(strings.TrimSpace(prefix), "bin", name)
}

type record struct {
	Mode   fs.FileMode
	SHA256 string
	Mtime  int64
}

// snapshot records the user's files by their path below the home folder. It
// covers the folders this suite and DevEx write to, and every name directly in
// the home folder, so that the runner's own large trees stay out.
func (m *machine) snapshot(excluded ...string) map[string]record {
	GinkgoHelper()
	records := map[string]record{}
	add := func(path string, entry fs.DirEntry) {
		info, err := entry.Info()
		Expect(err).NotTo(HaveOccurred())
		rel, err := filepath.Rel(m.home, path)
		Expect(err).NotTo(HaveOccurred())
		rec := record{Mode: info.Mode()}
		if info.Mode().IsRegular() {
			rec.Mtime, rec.SHA256 = info.ModTime().UnixNano(), checksum(path)
		}
		records[filepath.ToSlash(rel)] = rec
	}
	entries, err := os.ReadDir(m.home)
	Expect(err).NotTo(HaveOccurred())
	for _, entry := range entries {
		// Windows holds its registry files, NTUSER.DAT and its logs, open.
		if !strings.HasPrefix(strings.ToLower(entry.Name()), "ntuser.") {
			add(filepath.Join(m.home, entry.Name()), entry)
		}
	}
	roots := []string{filepath.Join(m.home, ".config"), filepath.Join(m.home, ".local"), filepath.Join(m.home, "native-e2e"),
		m.dirs.Config, m.dirs.Data, m.dirs.State, m.dirs.Cache}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if os.IsNotExist(err) && path == root {
				return nil
			}
			if err != nil {
				return err
			}
			if slices.Contains(excluded, path) {
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			add(path, entry)
			return nil
		})
		Expect(err).NotTo(HaveOccurred(), "walk %s", root)
	}
	return records
}

// userFiles is the snapshot without DevEx's own folders.
func (m *machine) userFiles() map[string]record {
	GinkgoHelper()
	return m.snapshot(m.dirs.Config, m.dirs.Data, m.dirs.State, m.dirs.Cache)
}

// repeatable is the snapshot without DevEx's cache, logs and state database,
// which any command may write.
func (m *machine) repeatable() map[string]record {
	GinkgoHelper()
	records := m.snapshot(m.dirs.Cache, m.dirs.Logs())
	maps.DeleteFunc(records, func(path string, _ record) bool {
		return strings.HasPrefix(filepath.Base(path), "state.db")
	})
	return records
}

func withoutTimes(records map[string]record) map[string]record {
	records = maps.Clone(records)
	for path, rec := range records {
		rec.Mtime = 0
		records[path] = rec
	}
	return records
}

func haveContent(want string) types.GomegaMatcher {
	return WithTransform(func(path string) (string, error) {
		content, err := os.ReadFile(path)
		return string(content), err
	}, Equal(want))
}

// changes lists the paths that differ, with the changing part of backup names
// replaced.
func changes(before, after map[string]record) []string {
	changed := []string{}
	for path, rec := range after {
		if previous, ok := before[path]; !ok || previous != rec {
			changed = append(changed, path)
		}
	}
	for path := range before {
		if _, ok := after[path]; !ok {
			changed = append(changed, path+" (removed)")
		}
	}
	for i, path := range changed {
		changed[i] = timestamp.ReplaceAllString(path, "<time>")
	}
	slices.Sort(changed)
	return changed
}

func checksum(path string) string {
	GinkgoHelper()
	file, err := os.Open(path)
	Expect(err).NotTo(HaveOccurred())
	defer file.Close()
	hash := sha256.New()
	_, err = io.Copy(hash, file)
	Expect(err).NotTo(HaveOccurred(), "hash %s", path)
	return hex.EncodeToString(hash.Sum(nil))
}

// sourceRegistry serves the plugins built from this checkout, so a plugin change
// is tested before its release. The index comes from the public registry, with
// each built plugin's own catalog policy.
func sourceRegistry(directory string) *httptest.Server {
	GinkgoHelper()
	entries, err := os.ReadDir(directory)
	Expect(err).NotTo(HaveOccurred(), "DEVEX_E2E_PLUGINS must hold the plugins built from source")
	manifests, err := providers.ReadMetadataDir(filepath.Join(directory, "..", "metadata"))
	Expect(err).NotTo(HaveOccurred())
	platform := runtime.GOOS + "-" + runtime.GOARCH
	built, files := map[string]sdk.PluginMetadata{}, map[string]string{}
	for _, entry := range entries {
		path := filepath.Join(directory, entry.Name())
		output, err := exec.Command(path, "--plugin-info").Output()
		Expect(err).NotTo(HaveOccurred(), "read metadata of %s", path)
		var plugin sdk.PluginInfo
		Expect(json.Unmarshal(output, &plugin)).To(Succeed())
		info, ok := manifests[plugin.Name]
		Expect(ok).To(BeTrue(), "missing metadata.yaml for %s", plugin.Name)
		info.PluginInfo = plugin
		info.Supports.Catalog = plugin.Catalog
		stat, err := entry.Info()
		Expect(err).NotTo(HaveOccurred())
		info.Binaries = map[string]sdk.PlatformBinary{platform: {Checksum: checksum(path), Size: stat.Size(), OS: runtime.GOOS, Arch: runtime.GOARCH}}
		built[info.Name], files[info.Name] = info, path
	}
	target, err := url.Parse(publicRegistry)
	Expect(err).NotTo(HaveOccurred())
	upstream := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Header.Set("X-DevEx-CI", "1") // don't count these requests as downloads
			r.Out.Header.Del("Accept-Encoding")
		},
		ModifyResponse: func(response *http.Response) error { return useBuiltCatalogs(response, built) },
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/plugins/")
		if !ok {
			upstream.ServeHTTP(w, r)
			return
		}
		name, action, _ := strings.Cut(rest, "/")
		info, known := built[name]
		switch {
		case !known:
			// Fail instead of quietly testing the released plugin.
			http.Error(w, "not built from source by native-e2e.yml: "+r.URL.Path, http.StatusNotFound)
		case action == "download/"+platform:
			http.ServeFile(w, r, files[name])
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(info)
		}
	}))
	for name, info := range built {
		binary := info.Binaries[platform]
		binary.URL = fmt.Sprintf("http://%s/api/v1/plugins/%s/download/%s", server.Listener.Addr(), name, platform)
		info.Binaries[platform] = binary
	}
	server.Start()
	return server
}

func useBuiltCatalogs(response *http.Response, built map[string]sdk.PluginMetadata) error {
	if response.StatusCode != http.StatusOK || response.Request.URL.Path != "/api/v1/registry" {
		return nil
	}
	var index map[string]any
	if err := json.NewDecoder(response.Body).Decode(&index); err != nil {
		return err
	}
	data, _ := index["data"].(map[string]any)
	plugins, ok := data["plugins"].([]any)
	if !ok {
		return fmt.Errorf("registry response has no data.plugins array")
	}
	missing := maps.Clone(built)
	for _, entry := range plugins {
		plugin, _ := entry.(map[string]any)
		name, _ := plugin["name"].(string)
		delete(missing, name)
		if info := built[name]; info.Catalog != nil {
			supports, _ := plugin["supports"].(map[string]any)
			if supports == nil {
				supports = map[string]any{}
			}
			supports["catalog"] = info.Catalog
			plugin["supports"] = supports
		}
	}
	// Before a plugin's first release the public index has no entry to patch.
	if page := response.Request.URL.Query().Get("page"); page == "" || page == "1" {
		for _, name := range slices.Sorted(maps.Keys(missing)) {
			info := missing[name]
			// The public index carries the catalog under supports. Only a
			// probe of the executable should reveal commands and schemas.
			info.Catalog, info.Commands, info.Schemas = nil, nil, nil
			info.SupportsDescribe = false
			plugins = append(plugins, info)
		}
		data["plugins"] = plugins
	}
	body, err := json.Marshal(index)
	if err != nil {
		return err
	}
	_ = response.Body.Close()
	response.Body = io.NopCloser(bytes.NewReader(body))
	response.ContentLength = int64(len(body))
	response.Header.Set("Content-Length", fmt.Sprint(len(body)))
	return nil
}

var _ = Describe("Native plugin registry", func() {
	index := func(body string) *http.Response {
		recorder := httptest.NewRecorder()
		_, err := recorder.WriteString(body)
		Expect(err).NotTo(HaveOccurred())
		response := recorder.Result()
		response.Request = httptest.NewRequest(http.MethodGet, "/api/v1/registry?page=1", nil)
		return response
	}

	It("adds an unpublished provider and refreshes the catalog of a released one exactly once", func() {
		response := index(`{"data":{"plugins":[{"name":"released","supports":{"detect":["original"]}}]}}`)
		policy := &sdk.CatalogPolicy{Maintenance: []string{"update"}}
		built := map[string]sdk.PluginMetadata{
			"released": {PluginInfo: sdk.PluginInfo{Name: "released", Catalog: policy}},
			"new": {
				PluginInfo: sdk.PluginInfo{Name: "new", Provides: []string{"new"}, Catalog: policy},
				Supports:   sdk.PluginSupport{Catalog: policy},
				Type:       "package-manager", Platforms: []string{"windows"}, Priority: 20,
			},
		}
		Expect(useBuiltCatalogs(response, built)).To(Succeed())
		defer response.Body.Close()
		var result sdk.RegistryResponse
		Expect(json.NewDecoder(response.Body).Decode(&result)).To(Succeed())
		Expect(result.Data.Plugins).To(HaveLen(2))
		released, added := result.Data.Plugins[0], result.Data.Plugins[1]
		Expect(released.Supports.Detect).To(Equal([]string{"original"}))
		Expect(released.Supports.Catalog).To(Equal(policy))
		Expect(added.Supports.Catalog).To(Equal(policy))
		Expect(added.Provides).To(Equal([]string{"new"}))
		Expect(added.Platforms).To(Equal([]string{"windows"}))
		Expect(added.Priority).To(Equal(20))
	})

	It("rejects a malformed index instead of hiding it with the built plugins", func() {
		response := index(`{"data":{}}`)
		defer response.Body.Close()
		Expect(useBuiltCatalogs(response, nil)).To(MatchError("registry response has no data.plugins array"))
	})
})
