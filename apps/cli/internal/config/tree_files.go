package config

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// ConfigurationFiles lists relative YAML paths in the tree and supported legacy files.
// Backups, templates, and repository metadata are deliberately excluded.
// A symbolic link in the tree is an error.
func ConfigurationFiles(dir string) ([]string, error) {
	files, links, err := configurationFiles(dir)
	if err != nil {
		return nil, err
	}
	if len(links) > 0 {
		return nil, fmt.Errorf("list configuration in %s: configuration path %s is a symbolic link", dir, filepath.Join(dir, links[0]))
	}
	return files, nil
}

// configurationFiles also returns the relative paths of the symbolic links in
// the tree, whatever their name or target.
func configurationFiles(dir string) (files, links []string, err error) {
	for _, root := range ConfigDirectories {
		err := filepath.WalkDir(filepath.Join(dir, root), func(path string, entry fs.DirEntry, err error) error {
			if os.IsNotExist(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if entry.Type()&os.ModeSymlink != 0 {
				relative, err := filepath.Rel(dir, path)
				if err != nil {
					return err
				}
				links = append(links, relative)
				return nil
			}
			if entry.IsDir() {
				return nil
			}
			if strings.HasSuffix(entry.Name(), ".yaml") || strings.HasSuffix(entry.Name(), ".yml") {
				relative, err := filepath.Rel(dir, path)
				if err != nil {
					return err
				}
				files = append(files, filepath.ToSlash(relative))
			}
			return nil
		})
		if err != nil {
			return nil, nil, fmt.Errorf("list configuration in %s: %w", dir, err)
		}
	}
	for _, name := range append(append([]string{}, CrossPlatformFiles...), "devex.yaml") {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			files = append(files, name)
		} else if !os.IsNotExist(err) {
			return nil, nil, err
		}
	}
	sort.Strings(files)
	return files, links, nil
}

// TierFiles lists the slash-separated paths of the files in dir that belong to
// this tier. Unlike ConfigurationFiles, it leaves out the folders of profiles,
// which are tiers themselves, and accepts links, which the loader follows.
func TierFiles(dir string) ([]string, error) {
	files, links, err := configurationFiles(dir)
	if err != nil {
		return nil, err
	}
	for _, link := range links {
		if isYamlFile(link) {
			files = append(files, filepath.ToSlash(link))
		}
	}
	files = slices.DeleteFunc(files, func(file string) bool {
		parts := strings.Split(file, "/")
		return len(parts) > 2 && parts[0] == "environments" && !IsReservedProfile(parts[1])
	})
	sort.Strings(files)
	return files, nil
}

// LoadApplicationConfigs reads only the applications configured in a single tier.
func LoadApplicationConfigs(dir string) ([]types.CrossPlatformApp, error) {
	legacy, err := loadLegacyInitApplications([]string{dir})
	if err != nil {
		return nil, err
	}
	canonical, err := (FileApplicationLoader{}).LoadApplications([]string{dir})
	if err != nil {
		return nil, err
	}
	return mergeApplications(legacy, canonical), nil
}

// DecodeApplicationConfigs accepts a legacy application list, category map, or wrapper.
func DecodeApplicationConfigs(data []byte) ([]types.CrossPlatformApp, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	if len(document.Content) == 0 {
		return nil, nil
	}
	node := document.Content[0]
	if node.Kind == yaml.MappingNode {
		for i := 0; i < len(node.Content); i += 2 {
			if node.Content[i].Value == "applications" {
				node = node.Content[i+1]
				break
			}
		}
	}
	return decodeLegacyApplicationNode(node)
}
