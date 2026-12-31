package help

import (
	"bytes"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func topicIDs(topics []*HelpTopic) []string {
	ids := make([]string, len(topics))
	for i, t := range topics {
		ids[i] = t.ID
	}
	return ids
}

var _ = Describe("Help rendering", func() {
	It("keeps buffer output plain without probing the terminal, including after resizing", func() {
		var out bytes.Buffer
		Expect(isTerminalWriter(&out)).To(BeFalse())
		manager, err := NewHelpManager(&out)
		Expect(err).NotTo(HaveOccurred())

		checkPlain := func() {
			content, err := manager.RenderTopic("overview")
			Expect(err).NotTo(HaveOccurred())
			Expect(content).To(ContainSubstring("DevEx"))
			Expect(content).NotTo(ContainSubstring("\x1b"))
		}
		checkPlain()
		manager.SetWidth(50)
		checkPlain()
	})
})

var _ = Describe("Help ordering", func() {
	expectedBuiltInCategories := []string{
		"Getting Started",
		"Commands",
		"Configuration",
		"Reference",
		"Help",
	}
	expectedBuiltInTopics := []string{
		"overview",
		"installation",
		"quick-start",
		"init",
		"install",
		"config",
		"recover",
		"templates",
		"commands",
		"troubleshooting",
		"faq",
	}

	It("orders built-in categories and puts unknown categories alphabetically after them", func() {
		var out bytes.Buffer
		manager, err := NewHelpManager(&out)
		Expect(err).NotTo(HaveOccurred())

		for range 20 {
			Expect(manager.GetCategories()).To(Equal(expectedBuiltInCategories))
		}

		manager.topics["custom-z"] = &HelpTopic{ID: "custom-z", Title: "Z", Category: "Zebra", Priority: 2}
		manager.topics["custom-a2"] = &HelpTopic{ID: "custom-a2", Title: "A2", Category: "Alpha", Priority: 2}
		manager.topics["custom-a1"] = &HelpTopic{ID: "custom-a1", Title: "A1", Category: "Alpha", Priority: 1}
		manager.topics["custom-m"] = &HelpTopic{ID: "custom-m", Title: "M", Category: "Middle"}

		expectedWithUnknown := append(append([]string(nil), expectedBuiltInCategories...), "Alpha", "Middle", "Zebra")
		for range 20 {
			Expect(manager.GetCategories()).To(Equal(expectedWithUnknown))
			Expect(topicIDs(manager.GetTopicsByCategory("Alpha"))).To(Equal([]string{"custom-a1", "custom-a2"}))
		}
	})

	It("orders ListTopics, context topics, and search results deterministically", func() {
		var out bytes.Buffer
		manager, err := NewHelpManager(&out)
		Expect(err).NotTo(HaveOccurred())

		for range 20 {
			Expect(topicIDs(manager.ListTopics())).To(Equal(expectedBuiltInTopics))
			Expect(topicIDs(manager.GetTopicsByContext(ContextCommand))).To(Equal([]string{
				"commands", "init", "install", "config", "recover",
			}))
			Expect(topicIDs(manager.SearchTopics("troubleshoot"))).To(Equal([]string{
				"troubleshooting", "recover",
			}))
			Expect(topicIDs(manager.SearchTopics("install"))).To(Equal([]string{
				"installation", "install",
			}))
		}
	})

	It("orders topics and search results deterministically in the interactive browser", func() {
		for range 10 {
			model, err := NewViewerModel()
			Expect(err).NotTo(HaveOccurred())

			items := model.topicList.Items()
			ids := make([]string, len(items))
			for i, item := range items {
				ids[i] = item.(TopicItem).topic.ID
			}
			Expect(ids).To(Equal(expectedBuiltInTopics))

			model.searchQuery = "troubleshoot"
			updated, _ := model.performSearch()
			searchItems := updated.topicList.Items()
			searchIDs := make([]string, len(searchItems))
			for i, item := range searchItems {
				searchIDs[i] = item.(TopicItem).topic.ID
			}
			Expect(searchIDs).To(Equal([]string{"troubleshooting", "recover"}))
		}
	})
})
