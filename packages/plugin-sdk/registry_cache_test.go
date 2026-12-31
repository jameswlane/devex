package sdk_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Registry Caching", func() {
	var (
		server       *httptest.Server
		client       *sdk.RegistryClient
		ctx          context.Context
		requestCount int32
	)

	BeforeEach(func() {
		ctx = context.Background()
		atomic.StoreInt32(&requestCount, 0)

		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&requestCount, 1)

			switch r.URL.Path {
			case "/api/v1/registry":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = fmt.Fprint(w, `{
					"base_url": "https://registry.example.com",
					"version": "1.0",
					"last_updated": "2023-01-01T00:00:00Z",
					"plugins": {
						"test-plugin": {
							"name": "test-plugin",
							"version": "1.0.0",
							"description": "A test plugin"
						}
					}
				}`)
			case "/api/v1/plugins/test-plugin":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = fmt.Fprint(w, `{
					"name": "test-plugin",
					"version": "1.0.0",
					"description": "A test plugin",
					"author": "Test Author"
				}`)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))

		config := sdk.RegistryConfig{
			BaseURL:  server.URL,
			Timeout:  30 * time.Second,
			CacheTTL: 100 * time.Millisecond,
			Logger:   NewSilentLogger(),
		}
		var err error
		client, err = sdk.NewRegistryClient(config)
		Expect(err).ToNot(HaveOccurred())
	})

	AfterEach(func() {
		if server != nil {
			server.Close()
		}
	})

	Describe("Registry Caching", func() {
		It("should cache GetRegistry responses", func() {
			// First call should hit the server
			registry1, err := client.GetRegistry(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(registry1).ToNot(BeNil())
			Expect(atomic.LoadInt32(&requestCount)).To(Equal(int32(1)))

			// Second call should use cache
			registry2, err := client.GetRegistry(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(registry2).To(Equal(registry1))
			Expect(atomic.LoadInt32(&requestCount)).To(Equal(int32(1))) // No additional request

			// Wait for cache to expire
			time.Sleep(150 * time.Millisecond)

			// Third call should hit the server again
			registry3, err := client.GetRegistry(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(registry3).ToNot(BeNil())
			Expect(atomic.LoadInt32(&requestCount)).To(Equal(int32(2)))
		})

	})

	Describe("Context Cancellation", func() {
		It("should respect context cancellation", func() {
			// Create a slow server
			slowServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				time.Sleep(1 * time.Second)
				w.WriteHeader(http.StatusOK)
				_, _ = fmt.Fprint(w, `{"name": "test"}`)
			}))
			defer slowServer.Close()

			config := sdk.RegistryConfig{
				BaseURL: slowServer.URL,
				Timeout: 5 * time.Second,
				Logger:  NewSilentLogger(),
			}
			slowClient, err := sdk.NewRegistryClient(config)
			Expect(err).ToNot(HaveOccurred())

			// Create a context with timeout
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()

			// Should fail due to context cancellation
			_, err = slowClient.GetRegistry(ctx)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("context"))
		})

		It("should handle already cancelled context", func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel() // Cancel immediately

			_, err := client.GetRegistry(ctx)
			Expect(err).To(HaveOccurred())
		})
	})
})
