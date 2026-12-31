package cache

import (
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// StoreForTest copies source into the cache and lists it in the index, like
// the entries that earlier versions left behind.
func (cm *CacheManager) StoreForTest(key string, cacheType CacheType, source string, ttl time.Duration) *CacheEntry {
	GinkgoHelper()
	data, err := os.ReadFile(source)
	Expect(err).NotTo(HaveOccurred())
	dir := map[CacheType]string{CacheTypeDownload: cm.downloadDir, CacheTypeInstallation: cm.installDir, CacheTypeMetadata: cm.metadataDir}[cacheType]
	path := filepath.Join(dir, key)
	Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
	Expect(os.WriteFile(path, data, 0o600)).To(Succeed())

	index, err := cm.loadIndex()
	Expect(err).NotTo(HaveOccurred())
	now := time.Now()
	entry := &CacheEntry{Key: key, Type: cacheType, Path: path, Size: int64(len(data)), CreatedAt: now, LastUsed: now, UsageCount: 1, TTL: ttl, Verified: true}
	index.Entries[key] = entry
	index.TotalCount = len(index.Entries)
	index.TotalSize = 0
	for _, listed := range index.Entries {
		index.TotalSize += listed.Size
	}
	Expect(cm.saveIndex(index)).To(Succeed())
	return entry
}

// UseForTest records that the entry was used now.
func (cm *CacheManager) UseForTest(key string) {
	GinkgoHelper()
	index, err := cm.loadIndex()
	Expect(err).NotTo(HaveOccurred())
	index.Entries[key].LastUsed = time.Now()
	Expect(cm.saveIndex(index)).To(Succeed())
}
