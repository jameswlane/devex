package commands

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

var _ = Describe("init --templates picker order (#1516)", func() {
	var (
		homeDir string
		manager *templates.TemplateManager
	)

	writeMultiCategoryTemplates := func(home string) {
		GinkgoHelper()
		dir := filepath.Join(devexpaths.ForHome(home).Config, "templates")
		Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
		entries := []struct {
			name, category, desc string
		}{
			{"gamma-one", "gamma", "Gamma template"},
			{"alpha-two", "alpha", "Second alpha template"},
			{"alpha-one", "alpha", "First alpha template"},
			{"beta-one", "beta", "Beta template"},
		}
		for _, entry := range entries {
			body := fmt.Sprintf(`metadata:
  name: %s
  version: "1.0.0"
  description: %s
  category: %s
  icon: "*"
  platforms: [linux]
  difficulty: beginner
  estimated_time: "5 minutes"
`, entry.name, entry.desc, entry.category)
			Expect(os.WriteFile(filepath.Join(dir, entry.name+".yaml"), []byte(body), 0o600)).To(Succeed())
		}
	}

	highlightedName := func(view string) string {
		for _, line := range strings.Split(view, "\n") {
			trimmed := strings.TrimSpace(ansi.Strip(line))
			if !strings.HasPrefix(trimmed, ">") {
				continue
			}
			// Line format: "> <icon> <name> - <description>"
			beforeDesc, _, _ := strings.Cut(trimmed, " - ")
			fields := strings.Fields(beforeDesc)
			if len(fields) >= 2 {
				return fields[len(fields)-1]
			}
		}
		return ""
	}

	BeforeEach(func() {
		homeDir = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)
		writeMultiCategoryTemplates(homeDir)
		manager = templates.NewTemplateManager(homeDir)
	})

	It("highlights and selects the exact same template at every cursor position across many renders", func() {
		model, err := NewTemplateSelectionModel(manager)
		Expect(err).NotTo(HaveOccurred())
		Expect(len(model.templates)).To(BeNumerically(">=", 4))

		baseline := model.View().Content
		for render := range 40 {
			Expect(model.View().Content).To(Equal(baseline), "render %d changed order", render)
		}

		cur := *model
		for pos := range model.templates {
			if pos > 0 {
				next, _ := cur.Update(tea.KeyPressMsg{Code: tea.KeyDown})
				cur = next.(TemplateSelectionModel)
			}
			for render := range 20 {
				view := cur.View().Content
				shown := highlightedName(view)
				Expect(shown).NotTo(BeEmpty(), "cursor %d render %d had no highlighted line", pos, render)

				pickedModel, _ := cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
				picked := pickedModel.(TemplateSelectionModel)
				Expect(picked.choice).NotTo(BeNil())
				Expect(picked.choice.Metadata.Name).To(Equal(shown),
					"cursor %d render %d highlighted %q but Enter selected %q", pos, render, shown, picked.choice.Metadata.Name)
			}
		}
	})

	It("numbers the simple list in the same deterministic order and selects the printed number", func() {
		plain := func(args ...interface{}) string { return fmt.Sprint(args...) }
		itemRe := regexp.MustCompile(`^\s*(\d+)\.\s+(.+?)\s+-\s+`)

		runSimpleList := func(choice string) (string, *templates.Template) {
			GinkgoHelper()
			oldIn, oldOut := os.Stdin, os.Stdout
			inR, inW, err := os.Pipe()
			Expect(err).NotTo(HaveOccurred())
			outR, outW, err := os.Pipe()
			Expect(err).NotTo(HaveOccurred())
			os.Stdin, os.Stdout = inR, outW
			defer func() {
				os.Stdin, os.Stdout = oldIn, oldOut
				_ = inR.Close()
				_ = outR.Close()
			}()

			_, err = io.WriteString(inW, choice+"\n")
			Expect(err).NotTo(HaveOccurred())
			Expect(inW.Close()).To(Succeed())

			var buf bytes.Buffer
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = io.Copy(&buf, outR)
			}()

			selected, selErr := selectTemplateFromList(context.Background(), manager, plain, plain)
			Expect(outW.Close()).To(Succeed())
			<-done
			Expect(selErr).NotTo(HaveOccurred())
			return buf.String(), selected
		}

		var baselineList []string
		for run := range 20 {
			out, selected := runSimpleList("1")
			var listed []string
			for _, line := range strings.Split(out, "\n") {
				if m := itemRe.FindStringSubmatch(line); len(m) == 3 {
					fields := strings.Fields(m[2])
					listed = append(listed, m[1]+":"+fields[len(fields)-1])
				}
			}
			Expect(len(listed)).To(BeNumerically(">=", 4))
			Expect(listed[0]).To(Equal("1:"+selected.Metadata.Name), "run %d number 1 mismatch", run)
			if run == 0 {
				baselineList = listed
			} else {
				Expect(listed).To(Equal(baselineList), "run %d changed list order", run)
			}
		}

		// Verify every listed number selects its corresponding template.
		for idx, item := range baselineList {
			num, wantName, _ := strings.Cut(item, ":")
			_, selected := runSimpleList(num)
			Expect(selected).NotTo(BeNil())
			Expect(selected.Metadata.Name).To(Equal(wantName), "choice %d (%s) selected wrong template", idx+1, num)
		}
	})
})
