package templates_test

import (
	"archive/zip"
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/templates/customundo"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	"github.com/jameswlane/devex/apps/cli/internal/version"
)

var _ = Describe("Undoing custom template commands (#1589)", func() {
	const id = "my-template"
	var (
		base, configDir, source string
		manager                 *templates.CustomTemplateManager
		undoer                  *undo.UndoManager
	)

	read := func(dir, name string) string {
		GinkgoHelper()
		data, err := fs.ReadFile(os.DirFS(dir), name)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}
	installed := func(parts ...string) string {
		return filepath.Join(append([]string{configDir, "templates", "custom"}, parts...)...)
	}
	writeSource := func(content, organization string) {
		GinkgoHelper()
		data, err := yaml.Marshal(templates.CustomTemplateManifest{ID: id, Version: "1.0.0", Organization: organization, Files: []string{"app.yaml"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(source, "manifest.yaml"), data, 0600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(source, "app.yaml"), []byte(content), 0600)).To(Succeed())
	}
	installLocal := func() {
		GinkgoHelper()
		Expect(manager.InstallTemplateContext(context.Background(), source, &templates.TemplateSource{Type: "local", Path: source})).To(Succeed())
	}
	undoLast := func() *undo.UndoResult {
		GinkgoHelper()
		result, err := undoNewest(undoer, true)
		Expect(err).NotTo(HaveOccurred())
		return result
	}
	register := func(change func(*templates.CustomTemplateManifest)) {
		GinkgoHelper()
		manifest, err := manager.GetCustomTemplate(id)
		Expect(err).NotTo(HaveOccurred())
		change(manifest)
		Expect(manager.RegisterTemplateForTest(manifest)).To(Succeed())
	}

	BeforeEach(func() {
		root := GinkgoT().TempDir()
		base, configDir, source = filepath.Join(root, "base"), filepath.Join(root, "data"), filepath.Join(root, "source")
		for _, dir := range []string{base, configDir, source} {
			Expect(os.Mkdir(dir, 0700)).To(Succeed())
		}
		undoer = undo.NewUndoManager(base)
		var err error
		manager, err = templates.NewCustomTemplateManager(base, configDir, version.NewVersionManager(base), backup.NewBackupManager(base), undoer)
		Expect(err).NotTo(HaveOccurred())
		writeSource("one", "")
	})

	DescribeTable("removes the installed copy, leaves the source and can be undone", func(sourceFor func() *templates.TemplateSource) {
		from := sourceFor()
		Expect(manager.InstallTemplateContext(context.Background(), "ref", from)).To(Succeed())
		before, err := manager.GetCustomTemplate(id)
		Expect(err).NotTo(HaveOccurred())
		Expect(before.Source.Type).To(Equal(from.Type))

		Expect(manager.RemoveTemplate(id)).To(Succeed())
		Expect(installed("user", id)).NotTo(BeADirectory())
		Expect(manager.ListCustomTemplates()).To(BeEmpty())
		Expect(read(source, "app.yaml")).To(Equal("one"))

		undoLast()
		Expect(read(installed("user", id), "app.yaml")).To(Equal("one"))
		Expect(installed("user", id, "manifest.yaml")).To(BeARegularFile())
		Expect(manager.GetCustomTemplate(id)).To(Equal(before))
	},
		Entry("from a local folder", func() *templates.TemplateSource {
			return &templates.TemplateSource{Type: "local", Path: source}
		}),
		Entry("from Git", func() *templates.TemplateSource {
			for _, args := range [][]string{
				{"init", "-q"}, {"add", "."},
				{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-qm", "template"},
			} {
				output, err := exec.CommandContext(GinkgoT().Context(), "git", append([]string{"-C", source}, args...)...).CombinedOutput()
				Expect(err).NotTo(HaveOccurred(), string(output))
			}
			return &templates.TemplateSource{Type: "git", URL: source}
		}),
		Entry("from HTTP", func() *templates.TemplateSource {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				archive := zip.NewWriter(w)
				_ = archive.AddFS(os.DirFS(source))
				_ = archive.Close()
			}))
			DeferCleanup(server.Close)
			return &templates.TemplateSource{Type: "http", URL: server.URL}
		}),
	)

	It("keeps equal IDs separate through create, install, update, remove and undo", func() {
		installLocal()
		personal, err := manager.GetCustomTemplate(id)
		Expect(err).NotTo(HaveOccurred())
		ref := "acme/" + id
		Expect(manager.CreateTemplate(&templates.CustomTemplateManifest{ID: id, Organization: "acme", Version: "0.1.0"}, source)).To(Succeed())
		Expect(manager.ListCustomTemplates()).To(HaveLen(2))
		writeSource("team", "acme")
		installLocal()
		Expect(manager.UpdateTemplate(ref, "2.0.0")).To(Succeed())
		Expect(manager.ExportTemplate(ref, filepath.Join(base, "team.zip"))).To(Succeed())
		Expect(manager.RemoveTemplate(ref)).To(Succeed())
		Expect(manager.GetCustomTemplate(id)).To(Equal(personal))
		for _, version := range []string{"2.0.0", "1.0.0", "0.1.0"} {
			undoLast()
			Expect(manager.GetCustomTemplate(ref)).To(HaveField("Version", version))
			Expect(manager.GetCustomTemplate(id)).To(Equal(personal))
		}
		undoLast()
		Expect(manager.ListCustomTemplates()).To(ConsistOf(personal))
	})

	It("resolves a team by its manifest and names ambiguous choices", func() {
		writeSource("team", "acme")
		installLocal()
		old := strings.Replace(read(installed(), "registry.yaml"), "acme/"+id+":", id+":", 1)
		Expect(os.WriteFile(installed("registry.yaml"), []byte(old), 0600)).To(Succeed())
		Expect(manager.GetCustomTemplate(id)).To(HaveField("Organization", "acme"))
		Expect(manager.UpdateTemplate("acme/"+id, "2.0.0")).To(Succeed())
		undoLast()
		Expect(manager.GetCustomTemplate(id)).To(HaveField("Version", "1.0.0"))
		writeSource("other", "beta")
		installLocal()
		Expect(manager.RemoveTemplate(id)).To(MatchError(ContainSubstring("acme/" + id + ", beta/" + id)))
		Expect(manager.ListCustomTemplates()).To(HaveLen(2))
	})

	DescribeTable("restores an older team change with a bare ID", func(update bool) {
		installLocal()
		personal, err := manager.GetCustomTemplate(id)
		Expect(err).NotTo(HaveOccurred())
		writeSource("team", "acme")
		installLocal()
		if update {
			Expect(manager.UpdateTemplate("acme/"+id, "2.0.0")).To(Succeed())
		}
		op, err := undoer.Last()
		Expect(err).NotTo(HaveOccurred())
		change, err := customundo.Decode(op.Metadata[customundo.MetadataKey])
		Expect(err).NotTo(HaveOccurred())
		change.ID = id
		if !update {
			// The old install saved the personal entry under this bare ID.
			entry, err := yaml.Marshal(personal)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.WriteFile(installed(change.Kept, "entry.yaml"), entry, 0600)).To(Succeed())
			// It then listed the team's template there instead.
			team, err := manager.GetCustomTemplate("acme/" + id)
			Expect(err).NotTo(HaveOccurred())
			registry, err := yaml.Marshal(map[string]any{"templates": map[string]any{id: team}})
			Expect(err).NotTo(HaveOccurred())
			Expect(os.WriteFile(installed("registry.yaml"), registry, 0600)).To(Succeed())
		}
		_, err = change.Restore()
		Expect(err).NotTo(HaveOccurred())
		Expect(manager.GetCustomTemplate(id)).To(Equal(personal))
		if update {
			Expect(manager.GetCustomTemplate("acme/" + id)).To(HaveField("Version", "1.0.0"))
		} else {
			Expect(manager.ListCustomTemplates()).To(ConsistOf(personal))
		}
	}, Entry("update", true), Entry("install", false))

	It("names an invalid registry entry even when its manifest has no ID", func() {
		Expect(os.WriteFile(installed("registry.yaml"), []byte("templates:\n  broken-key: {}\n"), 0600)).To(Succeed())
		_, err := manager.ListCustomTemplates()
		Expect(err).To(MatchError(ContainSubstring("broken-key")))
	})

	It("removes a team template from its team folder and can undo that", func() {
		writeSource("one", "acme")
		installLocal()
		Expect(installed("team", "acme", id)).To(BeADirectory())

		Expect(manager.RemoveTemplate(id)).To(Succeed())
		Expect(installed("team", "acme", id)).NotTo(BeADirectory())

		undoLast()
		Expect(read(installed("team", "acme", id), "app.yaml")).To(Equal("one"))
	})

	DescribeTable("refuses a template registered with any other folder", func(path func() string) {
		installLocal()
		Expect(os.Mkdir(installed("user", "other"), 0700)).To(Succeed())
		register(func(manifest *templates.CustomTemplateManifest) { manifest.Source.Path = path() })

		Expect(manager.RemoveTemplate(id)).To(MatchError(ContainSubstring("nothing was changed")))
		Expect(manager.UpdateTemplate(id, "2.0.0")).To(MatchError(ContainSubstring("nothing was changed")))
		archive := filepath.Join(base, "export.zip")
		Expect(manager.ExportTemplate(id, archive)).To(MatchError(ContainSubstring("nothing was changed")))
		Expect(archive).NotTo(BeAnExistingFile())
		Expect(manager.ListCustomTemplates()).To(HaveLen(1))
		Expect(read(source, "app.yaml")).To(Equal("one"))
		Expect(read(source, "manifest.yaml")).To(ContainSubstring("version: 1.0.0"))
		Expect(installed("user", id)).To(BeADirectory())
		Expect(installed("user", "other")).To(BeADirectory())
	},
		Entry("the folder it came from", func() string { return source }),
		Entry("the folder of all user templates", func() string { return installed("user") }),
		Entry("another template's folder", func() string { return installed("user", "other") }),
		Entry("a path that leaves the folder", func() string { return installed("user", id) + "/../../../../../source" }),
	)

	It("refuses an entry that has the ID of another template", func() {
		installLocal()
		Expect(os.Mkdir(installed("user", "other-template"), 0700)).To(Succeed())
		registry := strings.Replace(read(installed(), "registry.yaml"), "id: "+id, "id: other-template", 1)
		Expect(os.WriteFile(installed("registry.yaml"), []byte(registry), 0600)).To(Succeed())

		Expect(manager.RemoveTemplate(id)).To(MatchError(ContainSubstring("not found")))
		Expect(installed("user", id)).To(BeADirectory())
		Expect(installed("user", "other-template")).To(BeADirectory())
	})

	It("removes only the link when the template's folder is one", func() {
		installLocal()
		Expect(os.RemoveAll(installed("user", id))).To(Succeed())
		Expect(testhelper.Symlink(source, installed("user", id))).To(Succeed())

		Expect(manager.RemoveTemplate(id)).To(Succeed())
		_, err := os.Lstat(installed("user", id))
		Expect(err).To(MatchError(fs.ErrNotExist))
		Expect(read(source, "app.yaml")).To(Equal("one"))
	})

	It("removes the entry of a template whose folder is gone", func() {
		installLocal()
		Expect(os.RemoveAll(installed("user", id))).To(Succeed())
		Expect(manager.RemoveTemplate(id)).To(Succeed())
		Expect(manager.ListCustomTemplates()).To(BeEmpty())
	})

	It("undoes an installation, and a second one back to the first", func() {
		installLocal()
		writeSource("two", "")
		installLocal()
		Expect(read(installed("user", id), "app.yaml")).To(Equal("two"))

		result := undoLast()
		Expect(read(installed("user", id), "app.yaml")).To(Equal("one"))
		Expect(result.Message).To(ContainSubstring("The files from before this undo are in"))

		undoLast()
		Expect(installed("user", id)).NotTo(BeADirectory())
		Expect(manager.ListCustomTemplates()).To(BeEmpty())
	})

	It("keeps edits made after the command that is undone", func() {
		installLocal()
		Expect(os.WriteFile(installed("user", id, "app.yaml"), []byte("edited"), 0600)).To(Succeed())
		undoLast()
		kept, err := fs.Glob(os.DirFS(installed()), ".undo/*/after/app.yaml")
		Expect(err).NotTo(HaveOccurred())
		Expect(kept).To(HaveLen(1))
		Expect(read(installed(), kept[0])).To(Equal("edited"))
	})

	It("undoes a creation, an update and a removal of a created template", func() {
		Expect(os.WriteFile(filepath.Join(source, "applications.yaml"), []byte("apps: []"), 0600)).To(Succeed())
		Expect(manager.CreateTemplate(&templates.CustomTemplateManifest{ID: id, Version: "1.0.0"}, source)).To(Succeed())
		Expect(manager.UpdateTemplate(id, "2.0.0")).To(Succeed())
		Expect(manager.RemoveTemplate(id)).To(Succeed())
		Expect(installed("user", id)).NotTo(BeADirectory())

		undoLast()
		Expect(read(installed("user", id), "manifest.yaml")).To(ContainSubstring("version: 2.0.0"))
		undoLast()
		Expect(read(installed("user", id), "manifest.yaml")).To(ContainSubstring("version: 1.0.0"))
		template, err := manager.GetCustomTemplate(id)
		Expect(err).NotTo(HaveOccurred())
		Expect(template.Version).To(Equal("1.0.0"))
		undoLast()
		Expect(installed("user", id)).NotTo(BeADirectory())
	})

	It("keeps every manifest edited after an update when the update is undone", func() {
		installLocal()
		Expect(manager.UpdateTemplate(id, "2.0.0")).To(Succeed())
		update, err := undoer.Last()
		Expect(err).NotTo(HaveOccurred())
		change, err := customundo.Decode(update.Metadata[customundo.MetadataKey])
		Expect(err).NotTo(HaveOccurred())
		manifest := installed("user", id, "manifest.yaml")

		Expect(os.WriteFile(manifest, []byte("first edit"), 0600)).To(Succeed())
		result := undoLast()
		Expect(read(installed("user", id), "manifest.yaml")).To(ContainSubstring("version: 1.0.0"))
		kept := installed(change.Kept, "after")
		Expect(result.Message).To(ContainSubstring(kept))
		Expect(read(filepath.Dir(kept), "after")).To(Equal("first edit"))

		// As when the first undo stopped halfway and the user edited again.
		Expect(os.WriteFile(manifest, []byte("second edit"), 0600)).To(Succeed())
		Expect(change.Restore()).To(Equal(kept + "-2"))
		Expect(read(filepath.Dir(kept), "after")).To(Equal("first edit"))
		Expect(read(filepath.Dir(kept), "after-2")).To(Equal("second edit"))

		// The manifest is back, so nothing moves, but the edit's place is named.
		Expect(change.Restore()).To(Equal(kept + "-2"))
	})

	It("names the kept manifest when an undo fails after moving it", func() {
		installLocal()
		Expect(manager.UpdateTemplate(id, "2.0.0")).To(Succeed())
		update, err := undoer.Last()
		Expect(err).NotTo(HaveOccurred())
		change, err := customundo.Decode(update.Metadata[customundo.MetadataKey])
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(installed("user", id, "manifest.yaml"), []byte("my edit"), 0600)).To(Succeed())
		kept := installed(change.Kept, "after")
		blocker := installed(customundo.RegistryFile + ".tmp")
		Expect(os.Mkdir(blocker, 0700)).To(Succeed())

		_, err = undoNewest(undoer, true)
		Expect(err).To(MatchError(ContainSubstring(kept)))

		Expect(os.Remove(blocker)).To(Succeed())
		Expect(undoLast().Message).To(ContainSubstring(kept))
		Expect(read(filepath.Dir(kept), "after")).To(Equal("my edit"))
	})

	It("leaves other templates and the configuration alone", func() {
		installLocal()
		Expect(manager.RemoveTemplate(id)).To(Succeed())
		Expect(manager.RegisterTemplateForTest(&templates.CustomTemplateManifest{ID: "later", UpdatedAt: time.Now().UTC()})).To(Succeed())
		Expect(os.MkdirAll(filepath.Join(base, "config"), 0700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(base, "config", "system.yaml"), []byte("later: true"), 0600)).To(Succeed())

		undoLast()
		Expect(manager.ListCustomTemplates()).To(HaveLen(2))
		Expect(read(base, "config/system.yaml")).To(Equal("later: true"))
	})

	It("puts the template back when the command can't be recorded for undo", func() {
		installLocal()
		history := filepath.Join(version.StateDir(base), undo.UndoHistoryFile)
		Expect(os.WriteFile(history, []byte("broken"), 0600)).To(Succeed())
		writeSource("two", "")

		Expect(manager.RemoveTemplate(id)).To(MatchError(ContainSubstring("failed to record undo operation")))
		Expect(manager.InstallTemplateContext(context.Background(), source, &templates.TemplateSource{Type: "local", Path: source})).To(MatchError(ContainSubstring("failed to record undo operation")))
		Expect(read(installed("user", id), "app.yaml")).To(Equal("one"))
		Expect(manager.ListCustomTemplates()).To(HaveLen(1))
		Expect(fs.Glob(os.DirFS(installed()), ".undo/*")).To(HaveLen(1))
	})

	It("can finish an undo that stopped halfway, and keeps both folders", func() {
		installLocal()
		Expect(manager.RemoveTemplate(id)).To(Succeed())
		Expect(os.Mkdir(installed("user", id), 0700)).To(Succeed())
		Expect(os.WriteFile(installed("user", id, "app.yaml"), []byte("own"), 0600)).To(Succeed())
		// The list can't be written, which is the last thing undo does.
		Expect(os.Mkdir(installed("registry.yaml.tmp"), 0700)).To(Succeed())
		_, err := undoNewest(undoer, true)
		Expect(err).To(HaveOccurred())
		Expect(os.Remove(installed("registry.yaml.tmp"))).To(Succeed())

		result := undoLast()
		Expect(read(installed("user", id), "app.yaml")).To(Equal("one"))
		Expect(manager.ListCustomTemplates()).To(HaveLen(1))
		kept, err := fs.Glob(os.DirFS(installed()), ".undo/*/after")
		Expect(err).NotTo(HaveOccurred())
		Expect(kept).To(HaveLen(1))
		Expect(result.Message).To(ContainSubstring(filepath.FromSlash(kept[0])))
		Expect(read(installed(kept[0]), "app.yaml")).To(Equal("own"))
	})

	It("doesn't update a manifest through a link", func() {
		installLocal()
		Expect(os.RemoveAll(installed("user", id))).To(Succeed())
		Expect(testhelper.Symlink(source, installed("user", id))).To(Succeed())
		Expect(manager.UpdateTemplate(id, "2.0.0")).NotTo(Succeed())
		Expect(read(source, "manifest.yaml")).To(ContainSubstring("version: 1.0.0"))
	})

	DescribeTable("refuses a saved change with a path outside its folder", func(change customundo.Change) {
		change.CustomDir, change.ID, change.Folder = installed(), id, true
		installLocal()
		operation, err := undoer.RecordOperation(customundo.Remove, "Remove", id, map[string]interface{}{customundo.MetadataKey: change})
		Expect(err).NotTo(HaveOccurred())
		_, err = undoer.UndoOperation(operation.ID, true)
		Expect(err).To(MatchError(ContainSubstring("invalid path")))
		Expect(installed("user", id)).To(BeADirectory())
	},
		Entry("the template's folder", customundo.Change{Dir: "../../source", Kept: ".undo/1"}),
		Entry("the copy", customundo.Change{Dir: "user/" + id, Kept: ".undo/../../x"}),
		Entry("a copy that is no copy", customundo.Change{Dir: "user/" + id, Kept: ".undo/../user"}),
		Entry("no copy", customundo.Change{Dir: "user/" + id}),
	)

	It("says that a command of an older version can't be undone", func() {
		operation, err := undoer.RecordOperation("template-remove", "Remove custom template old", "old", map[string]interface{}{"template_id": "old"})
		Expect(err).NotTo(HaveOccurred())
		_, err = undoer.UndoOperation(operation.ID, true)
		Expect(err).To(MatchError(ContainSubstring("kept no copy of the template")))
		Expect(undoer.GetUndoableOperations(1)).To(BeEmpty())
		summary, err := undoer.GetUndoSummary()
		Expect(err).NotTo(HaveOccurred())
		Expect(summary.UndoableOperations).To(BeZero())
	})

	It("keeps the copies of the last 20 commands", func() {
		installLocal()
		for range 22 {
			Expect(manager.RemoveTemplate(id)).To(Succeed())
			undoLast()
		}
		Expect(fs.Glob(os.DirFS(installed()), ".undo/*")).To(HaveLen(20))

		// A command that fails doesn't cost the oldest one its copy.
		before, err := fs.Glob(os.DirFS(installed()), ".undo/*")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(version.StateDir(base), undo.UndoHistoryFile), []byte("broken"), 0600)).To(Succeed())
		Expect(manager.RemoveTemplate(id)).NotTo(Succeed())
		Expect(fs.Glob(os.DirFS(installed()), ".undo/*")).To(Equal(before))
	})

	It("previews every change without making it (#1695)", func() {
		preview := templates.NewCustomTemplatePreview(configDir)
		local := &templates.TemplateSource{Type: "local", Path: source}
		folder := installed("user", id)

		unused := filepath.Join(base, "unused")
		plan, err := templates.NewCustomTemplatePreview(unused).PreviewInstall(local)
		Expect(err).NotTo(HaveOccurred())
		Expect(*plan).To(And(HaveField("Folder", HavePrefix(unused)), HaveField("Replaces", false)))
		Expect(unused).NotTo(BeADirectory())
		_, err = preview.PreviewCreate(&templates.CustomTemplateManifest{ID: id, Version: "1.0.0"}, source)
		Expect(err).NotTo(HaveOccurred())
		Expect(preview.PreviewInstall(&templates.TemplateSource{Type: "git", URL: "https://example.com/x.git"})).To(BeNil())
		Expect(folder).NotTo(BeADirectory())

		installLocal()
		plan, err = preview.PreviewInstall(local)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Replaces).To(BeTrue())
		plan, err = preview.PreviewUpdate(id, "2.0.0")
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Folder).To(Equal(folder))
		Expect(manager.GetCustomTemplate(id)).To(HaveField("Version", "1.0.0"))
		plan, err = preview.PreviewInstalled(id)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Folder).To(BeADirectory())

		// A preview fails where the command would.
		_, err = preview.PreviewUpdate(id, "0.9.0")
		Expect(err).To(MatchError(ContainSubstring("must be greater")))
		_, err = preview.PreviewInstalled("missing")
		Expect(err).To(HaveOccurred())
		_, err = preview.PreviewCreate(&templates.CustomTemplateManifest{ID: id, Version: "one"}, source)
		Expect(err).To(MatchError(ContainSubstring("invalid version")))
		Expect(os.Remove(filepath.Join(source, "app.yaml"))).To(Succeed())
		_, err = preview.PreviewInstall(local)
		Expect(err).To(HaveOccurred())
	})

	It("previews undoing a change, and says when its copy is gone", func() {
		installLocal()
		Expect(manager.RemoveTemplate(id)).To(Succeed())
		history, err := undoer.GetUndoableOperations(1)
		Expect(err).NotTo(HaveOccurred())
		Expect(undoer.Preview(history[0].ID)).To(ContainSubstring("Put back template " + id))
		Expect(installed("user", id)).NotTo(BeADirectory())
		Expect(os.RemoveAll(installed(".undo"))).To(Succeed())
		_, err = undoer.Preview(history[0].ID)
		Expect(err).To(MatchError(ContainSubstring("is gone, so nothing was changed")))
	})
})

// undoNewest undoes the newest operation, as `devex undo` does.
func undoNewest(manager *undo.UndoManager, force bool) (*undo.UndoResult, error) {
	last, err := manager.Last()
	if err != nil {
		return nil, err
	}
	return manager.UndoOperation(last.ID, force)
}
