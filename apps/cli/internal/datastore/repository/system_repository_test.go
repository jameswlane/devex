package repository_test

import (
	"bytes"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/datastore"
	"github.com/jameswlane/devex/apps/cli/internal/datastore/repository"
	"github.com/jameswlane/devex/apps/cli/internal/errors"
	"github.com/jameswlane/devex/apps/cli/internal/log"
)

var _ = Describe("Repository Get", func() {
	It("returns ErrKeyNotFound without logging an error for a missing key", func() {
		db := datastore.NewInMemorySQLite()
		DeferCleanup(func() {
			Expect(db.Close()).To(Succeed())
		})

		var buffer bytes.Buffer
		log.InitDefaultLogger(&buffer)
		DeferCleanup(log.InitTestLogger)

		repo := repository.NewRepository(db)
		key := "installed-app-receipt:git"

		value, err := repo.Get(key)

		Expect(value).To(BeEmpty())
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, errors.ErrKeyNotFound)).To(BeTrue())
		Expect(err.Error()).To(ContainSubstring("not found"))
		Expect(err.Error()).To(ContainSubstring(key))
		Expect(buffer.String()).NotTo(ContainSubstring("ERRO"))
	})

	It("keeps stored values out of the log", func() {
		const secret = "token=hunter2"
		db := datastore.NewInMemorySQLite()
		var buffer bytes.Buffer
		log.InitDefaultLogger(&buffer)
		log.SetLevel(log.DebugLevel)
		DeferCleanup(log.InitTestLogger)

		repo := repository.NewRepository(db)
		Expect(repo.Set("installed-app-definition:demo", secret)).To(Succeed())
		Expect(repo.Get("installed-app-definition:demo")).To(Equal(secret))
		Expect(db.Close()).To(Succeed())
		Expect(repo.Set("installed-app-definition:demo", secret)).NotTo(Succeed())
		Expect(buffer.String()).To(ContainSubstring("installed-app-definition:demo"))
		Expect(buffer.String()).NotTo(ContainSubstring("hunter2"))
	})

	It("logs an error on a real database failure", func() {
		db := datastore.NewInMemorySQLite()
		Expect(db.Close()).To(Succeed())

		var buffer bytes.Buffer
		log.InitDefaultLogger(&buffer)
		DeferCleanup(log.InitTestLogger)

		repo := repository.NewRepository(db)

		value, err := repo.Get("installed-app-receipt:git")

		Expect(value).To(BeEmpty())
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, errors.ErrKeyNotFound)).To(BeFalse())
		Expect(buffer.String()).To(ContainSubstring("ERRO"))
		Expect(buffer.String()).To(ContainSubstring("Failed to retrieve system configuration"))
	})

	It("logs routine reads and missing apps at debug level (#1723)", func() {
		db := datastore.NewInMemorySQLite()
		DeferCleanup(func() {
			Expect(db.Close()).To(Succeed())
		})

		repo := repository.NewRepository(db)
		sysRepo := repository.NewSystemRepository(db)
		Expect(repo.Set("installed-app-definition:git", `{"name":"git"}`)).To(Succeed())
		Expect(repo.AddApp("git")).To(Succeed())

		var buffer bytes.Buffer
		log.InitDefaultLogger(&buffer)
		DeferCleanup(log.InitTestLogger)

		_, err := repo.Get("installed-app-definition:git")
		Expect(err).NotTo(HaveOccurred())
		_, err = repo.Get("installed-app-receipt:ripgrep")
		Expect(errors.Is(err, errors.ErrKeyNotFound)).To(BeTrue())
		_, err = sysRepo.GetAll()
		Expect(err).NotTo(HaveOccurred())
		app, err := repo.GetApp("git")
		Expect(err).NotTo(HaveOccurred())
		Expect(app).NotTo(BeNil())
		missing, err := repo.GetApp("ripgrep")
		Expect(err).NotTo(HaveOccurred())
		Expect(missing).To(BeNil())
		apps, err := repo.ListApps()
		Expect(err).NotTo(HaveOccurred())
		Expect(apps).To(HaveLen(1))

		Expect(buffer.String()).To(BeEmpty())

		log.SetLevel(log.DebugLevel)

		_, err = repo.Get("installed-app-definition:git")
		Expect(err).NotTo(HaveOccurred())
		_, err = sysRepo.GetAll()
		Expect(err).NotTo(HaveOccurred())
		_, err = repo.GetApp("ripgrep")
		Expect(err).NotTo(HaveOccurred())
		_, err = repo.ListApps()
		Expect(err).NotTo(HaveOccurred())

		debugLogs := buffer.String()
		Expect(debugLogs).To(ContainSubstring("DEBU"))
		Expect(debugLogs).To(ContainSubstring("Retrieving system configuration"))
		Expect(debugLogs).To(ContainSubstring("Retrieving all system configurations"))
		Expect(debugLogs).To(ContainSubstring("Retrieving app via repository"))
		Expect(debugLogs).To(ContainSubstring("App not found"))
		Expect(debugLogs).To(ContainSubstring("Listing all apps from repository"))
		Expect(debugLogs).To(ContainSubstring("Retrieving all apps from the database"))
		Expect(debugLogs).NotTo(ContainSubstring("INFO"))
		Expect(debugLogs).NotTo(ContainSubstring("WARN"))
	})
})
