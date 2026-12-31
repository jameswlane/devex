package help

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/agentskills"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

type docYAMLBlock struct {
	source    string
	startLine int
	content   string
}

type appExample struct {
	source string
	label  string
	node   *yaml.Node
}

func extractYAMLBlocks(source, markdown string) []docYAMLBlock {
	var blocks []docYAMLBlock
	scanner := bufio.NewScanner(strings.NewReader(markdown))
	inYAML := false
	startLine := 0
	var lines []string
	lineNum := 0

	for scanner.Scan() {
		lineNum++
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)
		if !inYAML {
			if trimmed == "```yaml" || trimmed == "```yml" {
				inYAML = true
				startLine = lineNum
				lines = nil
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") {
			blocks = append(blocks, docYAMLBlock{
				source:    source,
				startLine: startLine,
				content:   strings.Join(lines, "\n") + "\n",
			})
			inYAML = false
			continue
		}
		lines = append(lines, line)
	}
	return blocks
}

func mappingKeys(node *yaml.Node) map[string]*yaml.Node {
	keys := make(map[string]*yaml.Node, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		keys[node.Content[i].Value] = node.Content[i+1]
	}
	return keys
}

func hasAnyKey(keys map[string]*yaml.Node, names ...string) bool {
	for _, name := range names {
		if _, ok := keys[name]; ok {
			return true
		}
	}
	return false
}

func extractAppExamples(block docYAMLBlock) ([]appExample, error) {
	dec := yaml.NewDecoder(strings.NewReader(block.content))
	var examples []appExample
	docIdx := 0

	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%s:%d: decode YAML: %w", block.source, block.startLine, err)
		}
		docIdx++
		if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
			continue
		}
		root := doc.Content[0]
		if root.Kind != yaml.MappingNode {
			continue
		}
		keys := mappingKeys(root)
		// Skip lifecycle templates and CI step snippets.
		if hasAnyKey(keys, "schema_version", "run", "steps") {
			continue
		}

		if appsNode, ok := keys["applications"]; ok {
			switch appsNode.Kind {
			case yaml.SequenceNode:
				for i, entry := range appsNode.Content {
					if entry.Kind != yaml.MappingNode {
						continue
					}
					examples = append(examples, appExample{
						source: block.source,
						label:  fmt.Sprintf("%s:%d applications[%d]", block.source, block.startLine, i),
						node:   entry,
					})
				}
			case yaml.MappingNode:
				examples = append(examples, appExample{
					source: block.source,
					label:  fmt.Sprintf("%s:%d (doc %d)", block.source, block.startLine, docIdx),
					node:   root,
				})
			}
			continue
		}

		if _, ok := keys["categories"]; ok {
			examples = append(examples, appExample{
				source: block.source,
				label:  fmt.Sprintf("%s:%d (doc %d)", block.source, block.startLine, docIdx),
				node:   root,
			})
			continue
		}

		if _, hasName := keys["name"]; hasName && hasAnyKey(keys,
			"install", "category", "linux", "macos", "windows",
			"all_platforms", "install_method", "install_command",
			"installer", "installers",
		) {
			examples = append(examples, appExample{
				source: block.source,
				label:  fmt.Sprintf("%s:%d (doc %d)", block.source, block.startLine, docIdx),
				node:   root,
			})
		}
	}
	return examples, nil
}

var _ = Describe("Embedded documentation application examples", func() {
	var home string

	BeforeEach(func() {
		testhelper.SuppressLogs()
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", filepath.Join(home, "team"))
		previousPolicy := security.SystemOrgPolicyPath
		security.SystemOrgPolicyPath = filepath.Join(home, "system-policy.yaml")
		DeferCleanup(func() { security.SystemOrgPolicyPath = previousPolicy })
		DeferCleanup(testhelper.PinFirstPartyProviders())
	})

	It("validates every application YAML example in embedded help docs and SKILL.md with strict v2 validation", func(ctx SpecContext) {
		type docSource struct {
			name    string
			content string
		}
		var docs []docSource

		err := fs.WalkDir(helpFiles, "docs", func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || !strings.HasSuffix(path, ".md") {
				return nil
			}
			data, readErr := helpFiles.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			docs = append(docs, docSource{name: path, content: string(data)})
			return nil
		})
		Expect(err).NotTo(HaveOccurred())

		bundle, err := agentskills.Bundle()
		Expect(err).NotTo(HaveOccurred())
		skill, err := fs.ReadFile(bundle, "SKILL.md")
		Expect(err).NotTo(HaveOccurred())
		docs = append(docs, docSource{name: "agentskills/devex/SKILL.md", content: string(skill)})

		checked := 0
		sources := map[string]int{}
		for _, doc := range docs {
			for _, block := range extractYAMLBlocks(doc.name, doc.content) {
				examples, parseErr := extractAppExamples(block)
				Expect(parseErr).NotTo(HaveOccurred())
				for _, example := range examples {
					encoded, marshalErr := yaml.Marshal(example.node)
					Expect(marshalErr).NotTo(HaveOccurred(), example.label)

					dir := GinkgoT().TempDir()
					appPath := filepath.Join(dir, "applications", "example.yaml")
					Expect(os.MkdirAll(filepath.Dir(appPath), 0o750)).To(Succeed())
					Expect(os.WriteFile(appPath, encoded, 0o600)).To(Succeed())

					result, valErr := config.ValidateConfigDirs(ctx, config.CrossPlatformSettings{HomeDir: home}, []string{dir}, true)
					Expect(valErr).NotTo(HaveOccurred(), example.label)
					Expect(result.Valid).To(BeTrue(), "%s failed strict v2 validation: %+v", example.label, result.Diagnostics)

					checked++
					sources[example.source]++
				}
			}
		}

		Expect(checked).To(BeNumerically(">=", 5), "guard must validate real application examples, found %d", checked)
		Expect(sources).To(HaveKey("docs/commands/install.md"))
		Expect(sources).To(HaveKey("docs/commands/config.md"))
		Expect(sources).To(HaveKey("docs/commands/init.md"))
		Expect(sources).To(HaveKey("agentskills/devex/SKILL.md"))
	})
})
