package templates

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/config"
)

// NewCustomTemplatePreview creates a manager for a dry run. It creates no
// folders, and reading the registry with it writes nothing.
func NewCustomTemplatePreview(configDir string) *CustomTemplateManager {
	ctm := newCustomTemplateManager(configDir)
	ctm.preview = true
	return ctm
}

// CustomTemplatePreview says what a command would do to one template.
type CustomTemplatePreview struct {
	Manifest *CustomTemplateManifest
	// Folder is the folder in which DevEx keeps the template.
	Folder string
	// Replaces reports whether Folder is there already.
	Replaces bool
}

// PreviewCreate previews CreateTemplate.
func (ctm *CustomTemplateManager) PreviewCreate(manifest *CustomTemplateManifest, sourceConfigDir string) (*CustomTemplatePreview, error) {
	if err := ctm.checkNewTemplate(manifest); err != nil {
		return nil, err
	}
	var err error
	if manifest.Files, err = config.ConfigurationFiles(sourceConfigDir); err != nil {
		return nil, err
	}
	return ctm.previewPublish(manifest)
}

// PreviewInstall previews InstallTemplateContext. A local template gets the same
// checks as an install. Another one isn't fetched, so there the preview is nil.
func (ctm *CustomTemplateManager) PreviewInstall(source *TemplateSource) (*CustomTemplatePreview, error) {
	if err := source.validateToken(); err != nil {
		return nil, err
	}
	if source.Type != "local" {
		return nil, nil
	}
	manifest, err := ctm.loadManifest(filepath.Join(source.Path, "manifest.yaml"))
	if err != nil {
		return nil, err
	}
	stage, err := ctm.snapshotTemplate(source.Path, manifest)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stage)
	return ctm.previewPublish(manifest)
}

// PreviewUpdate previews UpdateTemplate.
func (ctm *CustomTemplateManager) PreviewUpdate(templateID, newVersion string) (*CustomTemplatePreview, error) {
	template, dir, err := ctm.planUpdate(templateID, newVersion)
	if err != nil {
		return nil, err
	}
	return &CustomTemplatePreview{Manifest: template, Folder: dir, Replaces: true}, nil
}

// PreviewInstalled returns an installed template and the folder it is in, for a
// preview of removing or exporting it.
func (ctm *CustomTemplateManager) PreviewInstalled(templateID string) (*CustomTemplatePreview, error) {
	template, err := ctm.GetCustomTemplate(templateID)
	if err != nil {
		return nil, err
	}
	dir, err := ctm.installedDirectory(template.Reference(), template)
	if err != nil {
		return nil, err
	}
	return &CustomTemplatePreview{Manifest: template, Folder: dir, Replaces: true}, nil
}

func (ctm *CustomTemplateManager) previewPublish(manifest *CustomTemplateManifest) (*CustomTemplatePreview, error) {
	target, err := ctm.templateDirectory(manifest)
	if err != nil {
		return nil, err
	}
	if _, err := ctm.loadRegistry(); err != nil {
		return nil, err
	}
	info, err := os.Lstat(target)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err == nil && !info.IsDir() {
		return nil, notAFolderError(target)
	}
	return &CustomTemplatePreview{Manifest: manifest, Folder: target, Replaces: err == nil}, nil
}
