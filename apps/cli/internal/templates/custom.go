package templates

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Masterminds/semver/v3"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/templates/customundo"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	"github.com/jameswlane/devex/apps/cli/internal/version"
)

// CustomTemplateManager manages team and user-created templates
type CustomTemplateManager struct {
	baseDir        string
	configDir      string
	customDir      string
	teamDir        string
	userDir        string
	registryFile   string
	versionManager *version.VersionManager
	backupManager  *backup.BackupManager
	undoManager    *undo.UndoManager
	// preview makes reading the registry write nothing, for a dry run.
	preview bool
}

// CustomTemplateManifest represents a custom template's metadata
type CustomTemplateManifest struct {
	ID              string                 `yaml:"id" json:"id"`
	Name            string                 `yaml:"name" json:"name"`
	Version         string                 `yaml:"version" json:"version"`
	Description     string                 `yaml:"description" json:"description"`
	Author          string                 `yaml:"author" json:"author"`
	Organization    string                 `yaml:"organization,omitempty" json:"organization,omitempty"`
	Homepage        string                 `yaml:"homepage,omitempty" json:"homepage,omitempty"`
	Repository      string                 `yaml:"repository,omitempty" json:"repository,omitempty"`
	License         string                 `yaml:"license,omitempty" json:"license,omitempty"`
	MinDevexVersion string                 `yaml:"min_devex_version" json:"min_devex_version"`
	Categories      []string               `yaml:"categories" json:"categories"`
	Tags            []string               `yaml:"tags" json:"tags"`
	Files           []string               `yaml:"files" json:"files"`
	Dependencies    []string               `yaml:"dependencies,omitempty" json:"dependencies,omitempty"`
	Metadata        map[string]interface{} `yaml:"metadata,omitempty" json:"metadata,omitempty"`
	CreatedAt       time.Time              `yaml:"created_at" json:"created_at"`
	UpdatedAt       time.Time              `yaml:"updated_at" json:"updated_at"`
	Source          TemplateSource         `yaml:"source" json:"source"`
	Checksum        string                 `yaml:"checksum,omitempty" json:"checksum,omitempty"`

	// change undoes the publication of this template.
	change customundo.Change
}

// TemplateSource defines where a template comes from
type TemplateSource struct {
	Type    string `yaml:"type" json:"type"` // local, git, http, registry
	URL     string `yaml:"url,omitempty" json:"url,omitempty"`
	Branch  string `yaml:"branch,omitempty" json:"branch,omitempty"`
	Tag     string `yaml:"tag,omitempty" json:"tag,omitempty"`
	Path    string `yaml:"path,omitempty" json:"path,omitempty"`
	Token   string `yaml:"-" json:"-"`
	Private bool   `yaml:"private,omitempty" json:"private,omitempty"`
}

// TemplateAuthEnv passes the token to Git's credential helper, because other users can read command arguments.
// Users can set it for the same reason, instead of --token.
const TemplateAuthEnv = "DEVEX_TEMPLATE_TOKEN"

// templateUserEnv passes the username that goes with the token.
const templateUserEnv = "DEVEX_TEMPLATE_USER"

// AcceptsToken reports whether the source is reached over HTTP. Local paths and Git over SSH have no use for a token.
func (s *TemplateSource) AcceptsToken() bool {
	scheme, _, _ := strings.Cut(strings.ToLower(s.URL), ":")
	return s.Type == "http" || s.Type == "git" && (scheme == "https" || scheme == "http")
}

// validateToken refuses a token that would travel unencrypted or be saved with the URL. Its errors never show the URL.
func (s *TemplateSource) validateToken() error {
	if s.Token == "" || !s.AcceptsToken() {
		return nil
	}
	if strings.ContainsFunc(s.Token, unicode.IsControl) {
		return fmt.Errorf("the token contains a line break or another control character")
	}
	parsed, err := url.Parse(s.URL)
	decoded, decodeErr := url.PathUnescape(s.URL)
	if err != nil || decodeErr != nil {
		return fmt.Errorf("the template URL is not valid")
	}
	if tokenOrigin(parsed) == "" {
		return fmt.Errorf("refusing to send the token without encryption: use an https:// URL, or leave out the token")
	}
	if _, hasPassword := parsed.User.Password(); hasPassword || strings.Contains(s.URL+"\n"+decoded, s.Token) {
		return fmt.Errorf("the template URL contains a password or the token, and DevEx saves that URL: remove it from the URL")
	}
	return nil
}

// tokenOrigin names the only server that may receive the token for u, or is empty when u isn't encrypted.
func tokenOrigin(u *url.URL) string {
	if u.Scheme != "https" || u.Host == "" {
		return ""
	}
	// Only A to Z: lowercasing other letters can turn one international name into another.
	host := strings.Map(func(letter rune) rune {
		if letter >= 'A' && letter <= 'Z' {
			return unicode.ToLower(letter)
		}
		return letter
	}, u.Host)
	return "https://" + strings.TrimSuffix(host, ":443")
}

// tokenTransport adds the token per request, so a redirect to another server can't carry it along.
type tokenTransport struct {
	token  string
	origin string
}

func (t tokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.token != "" && t.origin != "" && tokenOrigin(req.URL) == t.origin {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+t.token)
	}
	return http.DefaultTransport.RoundTrip(req)
}

// gitUsername is the name Git sends with the token. Most servers accept any name.
func (s *TemplateSource) gitUsername() string {
	if parsed, err := url.Parse(s.URL); err == nil && parsed.User.Username() != "" {
		return parsed.User.Username()
	}
	return "x-access-token"
}

// redactToken covers servers and Git, which can repeat the token or the header with it in their messages.
func redactToken(err error, source *TemplateSource) error {
	header := base64.StdEncoding.EncodeToString([]byte(source.gitUsername() + ":" + source.Token))
	redacted := strings.NewReplacer(source.Token, "[REDACTED]", header, "[REDACTED]").Replace(err.Error())
	if source.Token == "" || redacted == err.Error() {
		return err
	}
	return errors.New(redacted)
}

// CustomTemplateRegistry manages available custom templates
type CustomTemplateRegistry struct {
	Version   string                             `yaml:"version" json:"version"`
	UpdatedAt time.Time                          `yaml:"updated_at" json:"updated_at"`
	Templates map[string]*CustomTemplateManifest `yaml:"templates" json:"templates"`
}

// NewCustomTemplateManager creates a new custom template manager
func NewCustomTemplateManager(baseDir, configDir string, versionManager *version.VersionManager, backupManager *backup.BackupManager, undoManager *undo.UndoManager) (*CustomTemplateManager, error) {
	ctm := newCustomTemplateManager(configDir)
	ctm.baseDir, ctm.versionManager, ctm.backupManager, ctm.undoManager = baseDir, versionManager, backupManager, undoManager
	for _, dir := range []string{ctm.customDir, ctm.teamDir, ctm.userDir} {
		if err := os.MkdirAll(dir, 0750); err != nil {
			return nil, fmt.Errorf("failed to create custom templates directory %s: %w", dir, err)
		}
	}
	return ctm, nil
}

func newCustomTemplateManager(configDir string) *CustomTemplateManager {
	customDir := filepath.Join(configDir, "templates", "custom")
	return &CustomTemplateManager{
		configDir:    configDir,
		customDir:    customDir,
		teamDir:      filepath.Join(customDir, "team"),
		userDir:      filepath.Join(customDir, "user"),
		registryFile: filepath.Join(customDir, customundo.RegistryFile),
	}
}

// CreateTemplate creates a new custom template from current configuration
func (ctm *CustomTemplateManager) CreateTemplate(manifest *CustomTemplateManifest, sourceConfigDir string) error {
	if err := ctm.checkNewTemplate(manifest); err != nil {
		return err
	}

	// Create backup before making changes
	backupMetadata, err := ctm.backupManager.CreateBackup(backup.BackupOptions{
		Description: fmt.Sprintf("Before creating template %s", manifest.ID),
		Type:        "custom-template-create",
		Tags:        []string{"template", "create"},
		Compress:    true,
	})
	if err != nil {
		return fmt.Errorf("failed to create backup: %w", err)
	}

	// Set timestamps
	now := time.Now()
	manifest.CreatedAt = now
	manifest.UpdatedAt = now
	manifest.Source = TemplateSource{Type: "local"}

	stage, err := os.MkdirTemp("", "devex-template-create-*")
	if err != nil {
		return fmt.Errorf("failed to create template staging directory: %w", err)
	}
	defer os.RemoveAll(stage)
	manifest.Files, err = config.ConfigurationFiles(sourceConfigDir)
	if err != nil {
		return err
	}
	for _, fileName := range manifest.Files {
		targetPath := filepath.Join(stage, fileName)
		if err := os.MkdirAll(filepath.Dir(targetPath), 0750); err != nil {
			return err
		}
		if err := ctm.copyFile(filepath.Join(sourceConfigDir, fileName), targetPath); err != nil {
			return fmt.Errorf("copy configuration %s: %w", fileName, err)
		}
	}

	// Calculate checksum
	manifest.Checksum, err = ctm.calculateTemplateChecksum(stage, manifest.Files)
	if err != nil {
		return fmt.Errorf("failed to calculate checksum: %w", err)
	}

	if _, err := ctm.publishTemplate(stage, manifest); err != nil {
		return err
	}
	return ctm.finish(manifest, customundo.Create,
		fmt.Sprintf("Create custom template %s v%s", manifest.Reference(), manifest.Version),
		manifest.Reference(),
		map[string]interface{}{
			"backup_id":   backupMetadata.ID,
			"template_id": manifest.Reference(),
			"version":     manifest.Version,
		},
	)
}

func (ctm *CustomTemplateManager) checkNewTemplate(manifest *CustomTemplateManifest) error {
	if err := ctm.validateTemplateID(manifest.ID); err != nil {
		return fmt.Errorf("invalid template ID: %w", err)
	}
	if _, err := semver.NewVersion(manifest.Version); err != nil {
		return fmt.Errorf("invalid version format: %w", err)
	}
	_, err := ctm.templateDirectory(manifest)
	return err
}

// finish registers a template whose files are in place and records how to undo
// that. If either fails, it puts back what was there before.
func (ctm *CustomTemplateManager) finish(manifest *CustomTemplateManifest, operation, description, target string, metadata map[string]interface{}) error {
	if err := ctm.registerTemplate(manifest); err != nil {
		return manifest.change.Cancel(fmt.Errorf("failed to register template: %w", err))
	}
	return ctm.recordChange(manifest.change, operation, description, target, metadata)
}

func (ctm *CustomTemplateManager) recordChange(change customundo.Change, operation, description, target string, metadata map[string]interface{}) error {
	metadata[customundo.MetadataKey] = change
	if _, err := ctm.undoManager.RecordOperation(operation, description, target, metadata); err != nil {
		return change.Cancel(fmt.Errorf("failed to record undo operation: %w", err))
	}
	if err := customundo.Prune(ctm.customDir); err != nil {
		log.Warn("Failed to delete old copies of custom templates", "error", err)
	}
	return nil
}

// InstallTemplateContext installs a template with cancellation for network and Git operations.
func (ctm *CustomTemplateManager) InstallTemplateContext(ctx context.Context, templateRef string, source *TemplateSource) error {
	if source == nil {
		return fmt.Errorf("template source is required; specify a local path, Git URL, or HTTP URL")
	}
	if err := source.validateToken(); err != nil {
		return err
	}
	// Create backup before making changes
	backupMetadata, err := ctm.backupManager.CreateBackup(backup.BackupOptions{
		Description: fmt.Sprintf("Before installing template %s", templateRef),
		Type:        "custom-template-install",
		Tags:        []string{"template", "install"},
		Compress:    true,
	})
	if err != nil {
		return fmt.Errorf("failed to create backup: %w", err)
	}

	var manifest *CustomTemplateManifest
	var templateDir string

	switch source.Type {
	case "git":
		manifest, templateDir, err = ctm.installFromGit(ctx, templateRef, source)
	case "http":
		manifest, templateDir, err = ctm.installFromHTTP(ctx, templateRef, source)
	case "local":
		manifest, templateDir, err = ctm.installFromLocal(templateRef, source)
	case "registry":
		manifest, templateDir, err = ctm.installFromRegistry(ctx, templateRef)
	default:
		return fmt.Errorf("unsupported source type: %s", source.Type)
	}

	if err != nil {
		return fmt.Errorf("failed to install template from %s: %w", source.Type, redactToken(err, source))
	}

	// Validate template structure
	if err := ctm.validateTemplateStructure(templateDir, manifest); err != nil {
		return manifest.change.Cancel(fmt.Errorf("template validation failed: %w", err))
	}
	return ctm.finish(manifest, customundo.Install,
		fmt.Sprintf("Install custom template %s", templateRef),
		templateRef,
		map[string]interface{}{
			"backup_id":    backupMetadata.ID,
			"template_id":  manifest.Reference(),
			"template_ref": templateRef,
			"source_type":  source.Type,
		},
	)
}

// ListCustomTemplates returns all available custom templates
func (ctm *CustomTemplateManager) ListCustomTemplates() ([]*CustomTemplateManifest, error) {
	registry, err := ctm.loadRegistry()
	if err != nil {
		return nil, fmt.Errorf("failed to load registry: %w", err)
	}

	templates := make([]*CustomTemplateManifest, 0, len(registry.Templates))
	for _, template := range registry.Templates {
		templates = append(templates, template)
	}

	return templates, nil
}

// Reference names a template unambiguously, even when teams share an ID.
func (m *CustomTemplateManifest) Reference() string {
	return customundo.Reference(m.Organization, m.ID)
}

func (r *CustomTemplateRegistry) resolve(ref string) (*CustomTemplateManifest, error) {
	if exact := r.Templates[ref]; exact != nil {
		return exact, nil
	}
	var choices []string
	for key, item := range r.Templates {
		if item.ID == ref {
			choices = append(choices, key)
		}
	}
	switch len(choices) {
	case 0:
		return nil, fmt.Errorf("template %s not found", ref)
	case 1:
		return r.Templates[choices[0]], nil
	default:
		slices.Sort(choices)
		return nil, fmt.Errorf("template %s is ambiguous, choose one of: %s", ref, strings.Join(choices, ", "))
	}
}

// GetCustomTemplate retrieves a specific custom template
func (ctm *CustomTemplateManager) GetCustomTemplate(templateID string) (*CustomTemplateManifest, error) {
	registry, err := ctm.loadRegistry()
	if err != nil {
		return nil, fmt.Errorf("failed to load registry: %w", err)
	}

	return registry.resolve(templateID)
}

// UpdateTemplate updates an existing custom template
func (ctm *CustomTemplateManager) UpdateTemplate(templateID string, newVersion string) error {
	template, templateDir, err := ctm.planUpdate(templateID, newVersion)
	if err != nil {
		return err
	}
	templateID = template.Reference()

	// Create backup before making changes
	backupMetadata, err := ctm.backupManager.CreateBackup(backup.BackupOptions{
		Description: fmt.Sprintf("Before updating template %s", templateID),
		Type:        "custom-template-update",
		Tags:        []string{"template", "update"},
		Compress:    true,
	})
	if err != nil {
		return fmt.Errorf("failed to create backup: %w", err)
	}

	oldVersion := template.Version
	template.change, err = ctm.beginChange(templateID, templateDir, false)
	if err != nil {
		return err
	}

	// Update template
	template.Version = newVersion
	template.UpdatedAt = time.Now()

	// Recalculate checksum if template has files
	if len(template.Files) > 0 {
		template.Checksum, err = ctm.calculateTemplateChecksum(templateDir, template.Files)
		if err != nil {
			return template.change.Cancel(fmt.Errorf("failed to recalculate checksum: %w", err))
		}
	}

	// Save updated manifest
	if err := ctm.updateManifest(template); err != nil {
		return template.change.Cancel(fmt.Errorf("failed to save updated manifest: %w", err))
	}
	return ctm.finish(template, customundo.Update,
		fmt.Sprintf("Update custom template %s to v%s", templateID, newVersion),
		templateID,
		map[string]interface{}{
			"backup_id":   backupMetadata.ID,
			"template_id": templateID,
			"old_version": oldVersion,
			"new_version": newVersion,
		},
	)
}

// planUpdate returns the template to update and its folder.
func (ctm *CustomTemplateManager) planUpdate(templateID, newVersion string) (*CustomTemplateManifest, string, error) {
	template, err := ctm.GetCustomTemplate(templateID)
	if err != nil {
		return nil, "", err
	}
	currentVer, err := semver.NewVersion(template.Version)
	if err != nil {
		return nil, "", fmt.Errorf("invalid current version: %w", err)
	}
	newVer, err := semver.NewVersion(newVersion)
	if err != nil {
		return nil, "", fmt.Errorf("invalid new version: %w", err)
	}
	if !newVer.GreaterThan(currentVer) {
		return nil, "", fmt.Errorf("new version %s must be greater than current version %s", newVersion, template.Version)
	}
	dir, err := ctm.installedDirectory(template.Reference(), template)
	return template, dir, err
}

// RemoveTemplate removes a custom template and the folder DevEx installed it in.
// The folder it was installed from is never touched.
func (ctm *CustomTemplateManager) RemoveTemplate(templateID string) error {
	registry, err := ctm.loadRegistry()
	if err != nil {
		return fmt.Errorf("failed to load registry: %w", err)
	}

	template, err := registry.resolve(templateID)
	if err != nil {
		return err
	}
	templateID = template.Reference()

	templateDir, err := ctm.installedDirectory(templateID, template)
	if err != nil {
		return err
	}

	// Create backup before making changes
	backupMetadata, err := ctm.backupManager.CreateBackup(backup.BackupOptions{
		Description: fmt.Sprintf("Before removing template %s", templateID),
		Type:        "custom-template-remove",
		Tags:        []string{"template", "remove"},
		Compress:    true,
	})
	if err != nil {
		return fmt.Errorf("failed to create backup: %w", err)
	}

	change, err := ctm.beginChange(templateID, templateDir, true)
	if err != nil {
		return err
	}

	// Remove from registry
	delete(registry.Templates, templateID)
	if err := ctm.saveRegistry(registry); err != nil {
		return change.Cancel(fmt.Errorf("failed to update registry: %w", err))
	}
	return ctm.recordChange(change, customundo.Remove,
		fmt.Sprintf("Remove custom template %s", templateID),
		templateID,
		map[string]interface{}{
			"backup_id":     backupMetadata.ID,
			"template_id":   templateID,
			"template_path": templateDir,
		},
	)
}

// installedDirectory returns the folder DevEx installed the template in. It
// refuses a template that is registered with any other folder, which may be the
// user's own.
func (ctm *CustomTemplateManager) installedDirectory(templateID string, template *CustomTemplateManifest) (string, error) {
	if template == nil || template.Reference() != templateID {
		return "", fmt.Errorf("the entry of template %s in %s is not valid", templateID, ctm.registryFile)
	}
	dir, err := ctm.templateDirectory(template)
	if err != nil {
		return "", err
	}
	if path := template.Source.Path; path != "" && !samePath(path, dir) {
		return "", fmt.Errorf("template %s is registered in %s, not in its folder %s, so nothing was changed", templateID, path, dir)
	}
	return dir, nil
}

// samePath compares the parents as folders, because the way to them can contain
// links. The last part can be a link itself and has to match by name.
func samePath(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	parentA, errA := os.Stat(filepath.Dir(a))
	parentB, errB := os.Stat(filepath.Dir(b))
	return errA == nil && errB == nil && os.SameFile(parentA, parentB) && filepath.Base(a) == filepath.Base(b)
}

// beginChange keeps what undoing a change of the template in dir needs.
func (ctm *CustomTemplateManager) beginChange(templateID, dir string, folder bool) (customundo.Change, error) {
	// Loading removes tokens that old versions saved, so the copy has none.
	if _, err := ctm.loadRegistry(); err != nil {
		return customundo.Change{}, fmt.Errorf("failed to load registry: %w", err)
	}
	rel, err := filepath.Rel(ctm.customDir, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return customundo.Change{}, fmt.Errorf("template folder %s must stay inside %s", dir, ctm.customDir)
	}
	return customundo.Begin(ctm.customDir, templateID, rel, folder)
}

// ExportTemplate exports a template as a distributable package
func (ctm *CustomTemplateManager) ExportTemplate(templateID string, outputPath string) error {
	template, err := ctm.GetCustomTemplate(templateID)
	if err != nil {
		return fmt.Errorf("failed to get template: %w", err)
	}
	templateDir, err := ctm.installedDirectory(template.Reference(), template)
	if err != nil {
		return err
	}

	// Create zip file
	zipFile, err := os.Create(outputPath)
	if err != nil {
		return fmt.Errorf("failed to create output file: %w", err)
	}
	defer zipFile.Close()

	zipWriter := zip.NewWriter(zipFile)
	defer zipWriter.Close()

	// Files are opened through os.Root so a symlink cannot pull content from outside the template
	root, err := os.OpenRoot(templateDir)
	if err != nil {
		return fmt.Errorf("failed to open template directory: %w", err)
	}
	defer root.Close()

	// Add all template files to zip
	err = filepath.Walk(templateDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// Skip directories, symlinks and other non-regular files
		if !info.Mode().IsRegular() {
			return nil
		}

		relPath, err := filepath.Rel(templateDir, path)
		if err != nil {
			return err
		}

		zipEntry, err := zipWriter.Create(relPath)
		if err != nil {
			return err
		}

		file, err := root.Open(relPath)
		if err != nil {
			return err
		}
		defer file.Close()

		_, err = io.Copy(zipEntry, file)
		return err
	})

	if err != nil {
		return fmt.Errorf("failed to create template archive: %w", err)
	}

	return nil
}

// Helper methods

func (ctm *CustomTemplateManager) validateTemplateID(id string) error {
	// Template ID must be lowercase alphanumeric with hyphens
	pattern := regexp.MustCompile(`^[a-z0-9-]+$`)
	if !pattern.MatchString(id) {
		return fmt.Errorf("template ID must contain only lowercase letters, numbers, and hyphens")
	}

	if len(id) < 3 || len(id) > 50 {
		return fmt.Errorf("template ID must be between 3 and 50 characters")
	}

	return nil
}

func (ctm *CustomTemplateManager) copyFile(src, dst string) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	dstFile, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer dstFile.Close()

	_, err = io.Copy(dstFile, srcFile)
	return err
}

func (ctm *CustomTemplateManager) calculateTemplateChecksum(templateDir string, files []string) (string, error) {
	hasher := sha256.New()

	for _, fileName := range files {
		filePath := filepath.Join(templateDir, fileName)
		file, err := os.Open(filePath)
		if err != nil {
			continue // Skip missing files
		}

		_, err = io.Copy(hasher, file)
		_ = file.Close() // Ignore close error on read-only file
		if err != nil {
			return "", err
		}
	}

	return fmt.Sprintf("%x", hasher.Sum(nil)), nil
}

func (ctm *CustomTemplateManager) saveManifest(manifest *CustomTemplateManifest, path string) error {
	data, err := yaml.Marshal(manifest)
	if err != nil {
		return err
	}

	return os.WriteFile(path, data, 0600)
}

// updateManifest saves the manifest in the template's folder without following
// a link out of the custom templates folder.
func (ctm *CustomTemplateManager) updateManifest(manifest *CustomTemplateManifest) error {
	data, err := yaml.Marshal(manifest)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(ctm.customDir)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.WriteFile(filepath.Join(manifest.change.Dir, customundo.ManifestFile), data, 0600)
}

func (ctm *CustomTemplateManager) loadManifest(path string) (*CustomTemplateManifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var manifest CustomTemplateManifest
	if err := yaml.Unmarshal(data, &manifest); err != nil {
		return nil, err
	}

	if _, err := ctm.templateDirectory(&manifest); err != nil {
		return nil, err
	}
	return &manifest, nil
}

func (ctm *CustomTemplateManager) loadRegistry() (*CustomTemplateRegistry, error) {
	if _, err := os.Stat(ctm.registryFile); os.IsNotExist(err) {
		// Create empty registry
		registry := &CustomTemplateRegistry{
			Version:   "1.0.0",
			UpdatedAt: time.Now(),
			Templates: make(map[string]*CustomTemplateManifest),
		}
		if ctm.preview {
			return registry, nil
		}
		if err := ctm.saveRegistry(registry); err != nil {
			return nil, err
		}
		return registry, nil
	}

	data, err := os.ReadFile(ctm.registryFile)
	if err != nil {
		return nil, err
	}

	var registry CustomTemplateRegistry
	if err := yaml.Unmarshal(data, &registry); err != nil {
		return nil, err
	}

	registry.Templates, err = customundo.Index(registry.Templates, func(m *CustomTemplateManifest) (string, string) {
		if m == nil {
			return "", ""
		}
		return m.Organization, m.ID
	})
	if err != nil {
		return nil, err
	}

	var legacy struct {
		Templates map[string]struct {
			Source map[string]interface{} `yaml:"source"`
		} `yaml:"templates"`
	}
	if err := yaml.Unmarshal(data, &legacy); err != nil {
		return nil, err
	}
	hasStoredToken := false
	for _, template := range legacy.Templates {
		if _, exists := template.Source["token"]; exists {
			hasStoredToken = true
		}
	}
	if hasStoredToken && !ctm.preview {
		if err := ctm.saveRegistry(&registry); err != nil {
			return nil, fmt.Errorf("failed to scrub legacy template credentials: %w", err)
		}
	}
	return &registry, nil
}

func (ctm *CustomTemplateManager) saveRegistry(registry *CustomTemplateRegistry) error {
	registry.UpdatedAt = time.Now()
	data, err := yaml.Marshal(registry)
	if err != nil {
		return err
	}

	return os.WriteFile(ctm.registryFile, data, 0600)
}

func (ctm *CustomTemplateManager) registerTemplate(manifest *CustomTemplateManifest) error {
	registry, err := ctm.loadRegistry()
	if err != nil {
		return err
	}

	registry.Templates[manifest.Reference()] = manifest
	return ctm.saveRegistry(registry)
}

func (ctm *CustomTemplateManager) validateTemplateStructure(templateDir string, manifest *CustomTemplateManifest) error {
	// Check if manifest.yaml exists
	manifestPath := filepath.Join(templateDir, "manifest.yaml")
	if _, err := os.Stat(manifestPath); os.IsNotExist(err) {
		return fmt.Errorf("manifest.yaml not found in template")
	}

	// Check if all declared files exist
	for _, fileName := range manifest.Files {
		filePath, err := containedTemplatePath(templateDir, fileName)
		if err != nil {
			return fmt.Errorf("invalid declared file %q: %w", fileName, err)
		}
		if _, err := os.Stat(filePath); os.IsNotExist(err) {
			return fmt.Errorf("declared file %s not found in template", fileName)
		}
	}

	return nil
}

// gitTokenHelper answers Git's credential request from the environment.
const gitTokenHelper = `!f() { test "$1" != get || printf 'username=%s\npassword=%s\n' "$` +
	templateUserEnv + `" "$` + TemplateAuthEnv + `"; }; f`

// addGitToken lets command authenticate at the source's server, when the source has a token.
func addGitToken(command *exec.Cmd, source *TemplateSource) {
	parsed, err := url.Parse(source.URL)
	if err != nil || source.Token == "" || tokenOrigin(parsed) == "" {
		return
	}
	origin := tokenOrigin(parsed)
	command.Args = slices.Insert(command.Args, 1,
		// Limited to this server, so Git doesn't use it after a redirect to another one.
		// The empty value drops the user's own helpers, which would save the token.
		"-c", "credential."+origin+".helper=",
		"-c", "credential."+origin+".helper="+gitTokenHelper,
		// With "true", Git reuses the token for object stores on other servers.
		"-c", "http."+origin+".followRedirects=initial")
	command.Env = append(os.Environ(), TemplateAuthEnv+"="+source.Token, templateUserEnv+"="+source.gitUsername(),
		"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=",
		// Git's logs can show the token: the curl trace after a redirect, trace2 when it lists the variable.
		"GIT_TRACE_CURL=0", "GIT_TRACE2_ENV_VARS=PATH")
}

// Git-based template installation implementation
func (ctm *CustomTemplateManager) installFromGit(ctx context.Context, templateRef string, source *TemplateSource) (*CustomTemplateManifest, string, error) {
	if source.URL == "" {
		return nil, "", fmt.Errorf("git URL is required for git-based installation")
	}

	// Create temporary directory for cloning
	tempDir, err := os.MkdirTemp("", "devex-template-*")
	if err != nil {
		return nil, "", fmt.Errorf("failed to create private staging directory: %w", err)
	}
	defer os.RemoveAll(tempDir) // Cleanup temp directory

	// Build git clone command
	cloneArgs := []string{"clone", source.URL, tempDir}
	if source.Branch != "" {
		cloneArgs = []string{"clone", "--branch", source.Branch, source.URL, tempDir}
	}
	if source.Tag != "" {
		cloneArgs = []string{"clone", "--branch", source.Tag, source.URL, tempDir}
	}

	// Execute git clone
	gitCmd := exec.CommandContext(ctx, "git", cloneArgs...)
	addGitToken(gitCmd, source)

	if output, err := gitCmd.CombinedOutput(); err != nil {
		return nil, "", fmt.Errorf("git clone failed: %w, output: %s", err, string(output))
	}

	// Navigate to subdirectory if specified
	sourceDir := tempDir
	if source.Path != "" {
		sourceDir, err = containedTemplatePath(tempDir, source.Path)
		if err != nil {
			return nil, "", fmt.Errorf("invalid source subdirectory: %w", err)
		}
		if _, err := os.Stat(sourceDir); os.IsNotExist(err) {
			return nil, "", fmt.Errorf("specified path %s not found in git repository", source.Path)
		}
	}

	// Load manifest from the git repository
	manifestPath := filepath.Join(sourceDir, "manifest.yaml")
	manifest, err := ctm.loadManifest(manifestPath)
	if err != nil {
		return nil, "", fmt.Errorf("failed to load manifest from git repository: %w", err)
	}

	manifest.Source = *source
	targetDir, err := ctm.stageTemplate(sourceDir, manifest)
	if err != nil {
		return nil, "", err
	}

	// Update source information
	manifest.Source = *source
	manifest.Source.Path = targetDir

	return manifest, targetDir, nil
}

func (ctm *CustomTemplateManager) installFromHTTP(ctx context.Context, templateRef string, source *TemplateSource) (*CustomTemplateManifest, string, error) {
	if source.URL == "" {
		return nil, "", fmt.Errorf("HTTP URL is required for http-based installation")
	}

	// Create temporary directory for download
	tempDir, err := os.MkdirTemp("", "devex-template-*")
	if err != nil {
		return nil, "", fmt.Errorf("failed to create private staging directory: %w", err)
	}
	defer os.RemoveAll(tempDir) // Cleanup temp directory

	// Create request
	req, err := http.NewRequestWithContext(ctx, "GET", source.URL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("failed to create HTTP request: %w", err)
	}

	// Download the template archive
	client := &http.Client{
		Timeout:   30 * time.Second,
		Transport: tokenTransport{token: source.Token, origin: tokenOrigin(req.URL)},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("failed to download template: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("HTTP request failed with status: %d", resp.StatusCode)
	}

	// Create temporary zip file
	zipFile, err := os.CreateTemp(tempDir, "download-*.zip")
	if err != nil {
		return nil, "", fmt.Errorf("failed to create temporary zip file: %w", err)
	}
	zipPath := zipFile.Name()
	defer os.Remove(zipPath) // Cleanup zip file

	// Copy response body to file
	if _, err := copyTemplateArchive(zipFile, resp.Body); err != nil {
		_ = zipFile.Close() // #nosec G104 - error already handled above
		return nil, "", fmt.Errorf("failed to save downloaded template: %w", err)
	}
	_ = zipFile.Close() // #nosec G104 - file close error not critical here

	// Extract zip file
	if err := ctm.extractZip(zipPath, tempDir); err != nil {
		return nil, "", fmt.Errorf("failed to extract template archive: %w", err)
	}
	if err := os.Remove(zipPath); err != nil {
		return nil, "", err
	}

	// Navigate to subdirectory if specified
	sourceDir := tempDir
	if source.Path != "" {
		sourceDir, err = containedTemplatePath(tempDir, source.Path)
		if err != nil {
			return nil, "", fmt.Errorf("invalid source subdirectory: %w", err)
		}
		if _, err := os.Stat(sourceDir); os.IsNotExist(err) {
			return nil, "", fmt.Errorf("specified path %s not found in downloaded template", source.Path)
		}
	}

	// Load manifest from the downloaded template
	manifestPath := filepath.Join(sourceDir, "manifest.yaml")
	manifest, err := ctm.loadManifest(manifestPath)
	if err != nil {
		return nil, "", fmt.Errorf("failed to load manifest from downloaded template: %w", err)
	}

	manifest.Source = *source
	targetDir, err := ctm.stageTemplate(sourceDir, manifest)
	if err != nil {
		return nil, "", err
	}

	// Update source information
	manifest.Source = *source
	manifest.Source.Path = targetDir

	return manifest, targetDir, nil
}

func (ctm *CustomTemplateManager) installFromLocal(templateRef string, source *TemplateSource) (*CustomTemplateManifest, string, error) {
	sourcePath := source.Path
	if sourcePath == "" {
		sourcePath = templateRef
	}

	// Load manifest from source
	manifestPath := filepath.Join(sourcePath, "manifest.yaml")
	manifest, err := ctm.loadManifest(manifestPath)
	if err != nil {
		return nil, "", fmt.Errorf("failed to load manifest: %w", err)
	}

	manifest.Source = TemplateSource{Type: "local"}
	targetDir, err := ctm.stageTemplate(sourcePath, manifest)
	if err != nil {
		return nil, "", err
	}

	return manifest, targetDir, nil
}

func (ctm *CustomTemplateManager) installFromRegistry(ctx context.Context, templateRef string) (*CustomTemplateManifest, string, error) {
	// For now, this implements a simple registry system using HTTP
	// In the future, this could be enhanced with a dedicated registry service

	// Default registry URL - in production this should be configurable
	registryURL := "https://registry.devex.sh/templates/" + templateRef + ".json"

	// Create HTTP client
	client := &http.Client{
		Timeout: 30 * time.Second,
	}

	// Fetch template metadata from registry
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, registryURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("failed to create registry request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("failed to fetch template from registry: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, "", fmt.Errorf("template %s not found in registry", templateRef)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("registry request failed with status: %d", resp.StatusCode)
	}

	// Parse registry response to get template source information
	var registryInfo struct {
		ID          string         `json:"id"`
		Name        string         `json:"name"`
		Version     string         `json:"version"`
		Description string         `json:"description"`
		Source      TemplateSource `json:"source"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&registryInfo); err != nil {
		return nil, "", fmt.Errorf("failed to parse registry response: %w", err)
	}

	// Install template based on source type from registry
	switch registryInfo.Source.Type {
	case "git":
		return ctm.installFromGit(ctx, templateRef, &registryInfo.Source)
	case "http":
		return ctm.installFromHTTP(ctx, templateRef, &registryInfo.Source)
	default:
		return nil, "", fmt.Errorf("unsupported source type from registry: %s", registryInfo.Source.Type)
	}
}

func (ctm *CustomTemplateManager) copyDirectory(src, dst string) error {
	root, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer root.Close()
	return copyTemplateToRoot(src, root, ".")
}

func (ctm *CustomTemplateManager) extractZip(zipPath, destDir string) error {
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer reader.Close()

	// Create destination directory
	if err := os.MkdirAll(destDir, 0750); err != nil {
		return err
	}

	// Extract files
	for _, file := range reader.File {
		// Validate file path to prevent zip slip attacks
		destPath := filepath.Join(destDir, file.Name) // #nosec G305 - path validation is implemented below
		if !strings.HasPrefix(destPath, filepath.Clean(destDir)+string(os.PathSeparator)) {
			return fmt.Errorf("invalid file path in zip: %s", file.Name)
		}

		if file.FileInfo().IsDir() {
			if err := os.MkdirAll(destPath, file.FileInfo().Mode()); err != nil {
				return err
			}
			continue
		}

		// Create parent directory
		if err := os.MkdirAll(filepath.Dir(destPath), 0750); err != nil {
			return err
		}

		// Extract file
		fileReader, err := file.Open()
		if err != nil {
			return err
		}

		targetFile, err := os.Create(destPath)
		if err != nil {
			_ = fileReader.Close() // #nosec G104 - error already handled above
			return err
		}

		// Copy with a sentinel byte so oversized entries cannot be silently truncated.
		_, err = copyTemplateArchive(targetFile, fileReader)
		if err != nil {
			_ = fileReader.Close() // #nosec G104 - error already handled above
			_ = targetFile.Close() // #nosec G104 - error already handled above
			return err
		}
		_ = fileReader.Close() // #nosec G104 - file close error not critical here
		_ = targetFile.Close() // #nosec G104 - file close error not critical here

		// Set file permissions
		if err := os.Chmod(destPath, file.FileInfo().Mode()); err != nil {
			return err
		}
	}

	return nil
}

const maxTemplateArchiveSize int64 = 100 * 1024 * 1024

func copyTemplateArchive(dst io.Writer, src io.Reader) (int64, error) {
	n, err := io.Copy(dst, io.LimitReader(src, maxTemplateArchiveSize+1))
	if err != nil {
		return n, err
	}
	if n > maxTemplateArchiveSize {
		return n, fmt.Errorf("template archive exceeds the 100 MiB size limit; reduce the template size")
	}
	return n, nil
}

func validateTemplateComponent(value, field string) error {
	if strings.TrimSpace(value) == "" || value == "." || value == ".." || strings.ContainsAny(value, "/\\:\x00") || !filepath.IsLocal(value) {
		return fmt.Errorf("invalid template %s %q: use a single safe path component", field, value)
	}
	return nil
}

func containedTemplatePath(root, name string) (string, error) {
	if !filepath.IsLocal(name) || strings.ContainsAny(name, "\\\x00") {
		return "", fmt.Errorf("path %q must stay inside the template directory", name)
	}
	path := filepath.Join(root, name)
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(resolvedRoot, resolved)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("path %q escapes the template directory", name)
	}
	return path, nil
}

func (ctm *CustomTemplateManager) templateDirectory(manifest *CustomTemplateManifest) (string, error) {
	if err := validateTemplateComponent(manifest.ID, "ID"); err != nil {
		return "", err
	}
	if manifest.Organization != "" {
		if err := validateTemplateComponent(manifest.Organization, "organization"); err != nil {
			return "", err
		}
		return filepath.Join(ctm.teamDir, manifest.Organization, manifest.ID), nil
	}
	return filepath.Join(ctm.userDir, manifest.ID), nil
}

// stageTemplate validates a private snapshot before publishing through a confined root.
func (ctm *CustomTemplateManager) stageTemplate(src string, manifest *CustomTemplateManifest) (string, error) {
	stage, err := ctm.snapshotTemplate(src, manifest)
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	return ctm.publishTemplate(stage, manifest)
}

// snapshotTemplate returns a validated copy of src, which the caller removes.
func (ctm *CustomTemplateManager) snapshotTemplate(src string, manifest *CustomTemplateManifest) (string, error) {
	stage, err := os.MkdirTemp("", "devex-template-stage-*")
	if err != nil {
		return "", fmt.Errorf("failed to create template staging directory: %w", err)
	}
	if err = ctm.copyDirectory(src, stage); err != nil {
		err = fmt.Errorf("failed to stage template: %w", err)
	} else {
		err = ctm.validateTemplateStructure(stage, manifest)
	}
	if err != nil {
		_ = os.RemoveAll(stage)
		return "", err
	}
	return stage, nil
}

// publishTemplate puts the staged files in the template's folder. A folder that
// is there already is set aside, so undo can bring it back.
func (ctm *CustomTemplateManager) publishTemplate(stage string, manifest *CustomTemplateManifest) (string, error) {
	target, err := ctm.templateDirectory(manifest)
	if err != nil {
		return "", err
	}
	manifest.Source.Path = target
	if err := ctm.saveManifest(manifest, filepath.Join(stage, customundo.ManifestFile)); err != nil {
		return "", fmt.Errorf("failed to save manifest: %w", err)
	}
	root, err := os.OpenRoot(ctm.customDir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	rel, err := filepath.Rel(ctm.customDir, target)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("template target must stay inside %s", ctm.customDir)
	}
	if info, err := root.Lstat(rel); err == nil && !info.IsDir() {
		return "", notAFolderError(target)
	}
	manifest.change, err = ctm.beginChange(manifest.Reference(), target, true)
	if err != nil {
		return "", err
	}
	if err := copyTemplateToRoot(stage, root, rel); err != nil {
		return "", manifest.change.Cancel(fmt.Errorf("failed to publish template: %w", err))
	}
	return target, nil
}

func notAFolderError(target string) error {
	return fmt.Errorf("%s is a link or a file, not a folder; move it away and try again", target)
}

func mkdirTemplateRoot(root *os.Root, path string) error {
	if path == "." {
		return nil
	}
	if err := mkdirTemplateRoot(root, filepath.Dir(path)); err != nil {
		return err
	}
	if err := root.Mkdir(path, 0750); err != nil && !os.IsExist(err) {
		return err
	}
	return nil
}

func copyTemplateToRoot(src string, root *os.Root, prefix string) error {
	sourceRoot, err := os.OpenRoot(src)
	if err != nil {
		return err
	}
	defer sourceRoot.Close()
	return filepath.Walk(src, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(prefix, rel)
		if info.IsDir() {
			return mkdirTemplateRoot(root, target)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("template file %s must be a regular file; remove symlinks and special files", rel)
		}
		input, err := sourceRoot.Open(rel)
		if err != nil {
			return err
		}
		defer input.Close()
		output, err := root.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(output, input)
		closeErr := output.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}
