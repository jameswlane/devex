package status_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("HTTP status probes without curl (#1191)", func() {
	BeforeEach(func() {
		// Ensure none of the HTTP probes shell out to curl.
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
	})

	Describe("Jenkins health check", func() {
		It("reports healthy on 200 OK", func() {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			DeferCleanup(srv.Close)
			DeferCleanup(status.SetJenkinsHealthURLForTesting(srv.URL))

			Expect(status.RunHealthCheck(context.Background(), &types.AppConfig{BaseConfig: types.BaseConfig{Name: "jenkins"}})).To(Equal("healthy"))
		})

		It("does not follow redirects and reports healthy on 3xx", func() {
			followed := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/redirected" {
					followed = true
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				http.Redirect(w, r, "/redirected", http.StatusFound)
			}))
			DeferCleanup(srv.Close)
			DeferCleanup(status.SetJenkinsHealthURLForTesting(srv.URL + "/login"))

			Expect(status.RunHealthCheck(context.Background(), &types.AppConfig{BaseConfig: types.BaseConfig{Name: "jenkins"}})).To(Equal("healthy"))
			Expect(followed).To(BeFalse())
		})

		It("reports inaccessible on status >= 400", func() {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			DeferCleanup(srv.Close)
			DeferCleanup(status.SetJenkinsHealthURLForTesting(srv.URL))

			Expect(status.RunHealthCheck(context.Background(), &types.AppConfig{BaseConfig: types.BaseConfig{Name: "jenkins"}})).To(Equal("Jenkins web interface not accessible"))
		})

		It("respects a cancelled context", func() {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			DeferCleanup(srv.Close)
			DeferCleanup(status.SetJenkinsHealthURLForTesting(srv.URL))

			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			Expect(status.RunHealthCheck(ctx, &types.AppConfig{BaseConfig: types.BaseConfig{Name: "jenkins"}})).To(Equal("Jenkins web interface not accessible"))
		})
	})

	Describe("Elasticsearch health check", func() {
		It("reports healthy on green cluster status", func() {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"status":"green"}`))
			}))
			DeferCleanup(srv.Close)
			DeferCleanup(status.SetElasticsearchHealthURLForTesting(srv.URL))

			Expect(status.RunHealthCheck(context.Background(), &types.AppConfig{BaseConfig: types.BaseConfig{Name: "elasticsearch"}})).To(Equal("healthy"))
		})

		It("inspects the body even on non-2xx status and reports red", func() {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"cluster_name":"dev","status":"red"}`))
			}))
			DeferCleanup(srv.Close)
			DeferCleanup(status.SetElasticsearchHealthURLForTesting(srv.URL))

			Expect(status.RunHealthCheck(context.Background(), &types.AppConfig{BaseConfig: types.BaseConfig{Name: "elasticsearch"}})).To(Equal("Elasticsearch cluster status is red"))
		})

		It("does not follow redirects and ignores non-red status codes", func() {
			followed := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/red" {
					followed = true
					_, _ = w.Write([]byte(`{"status":"red"}`))
					return
				}
				w.Header().Set("Location", "/red")
				w.WriteHeader(http.StatusFound)
				_, _ = w.Write([]byte(`{"status":"yellow"}`))
			}))
			DeferCleanup(srv.Close)
			DeferCleanup(status.SetElasticsearchHealthURLForTesting(srv.URL + "/_cluster/health"))

			Expect(status.RunHealthCheck(context.Background(), &types.AppConfig{BaseConfig: types.BaseConfig{Name: "elasticsearch"}})).To(Equal("healthy"))
			Expect(followed).To(BeFalse())
		})

		It("bounds the response body read", func() {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(strings.Repeat("a", 2<<20) + `{"status":"red"}`))
			}))
			DeferCleanup(srv.Close)
			DeferCleanup(status.SetElasticsearchHealthURLForTesting(srv.URL))

			Expect(status.RunHealthCheck(context.Background(), &types.AppConfig{BaseConfig: types.BaseConfig{Name: "elasticsearch"}})).To(Equal("healthy"))
		})

		It("reports inaccessible when the endpoint cannot be reached", func() {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
			url := srv.URL
			srv.Close()
			DeferCleanup(status.SetElasticsearchHealthURLForTesting(url))

			Expect(status.RunHealthCheck(context.Background(), &types.AppConfig{BaseConfig: types.BaseConfig{Name: "elasticsearch"}})).To(Equal("Elasticsearch cluster not accessible"))
		})
	})

	Describe("Nginx metrics probe", func() {
		It("returns metrics when the status endpoint responds", func() {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("Active connections: 2 \n"))
			}))
			DeferCleanup(srv.Close)
			DeferCleanup(status.SetNginxStatusURLForTesting(srv.URL))

			Expect(status.GetNginxMetricsForTesting(context.Background())).NotTo(BeNil())
		})

		It("returns nil when the status endpoint is unreachable", func() {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
			url := srv.URL
			srv.Close()
			DeferCleanup(status.SetNginxStatusURLForTesting(url))

			Expect(status.GetNginxMetricsForTesting(context.Background())).To(BeNil())
		})
	})
})
