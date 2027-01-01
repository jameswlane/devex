package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
)

// vendorSite serves a vendor's files and the checksum file beside them.
type vendorSite struct {
	files     map[string]string
	redirects map[string]string
	requested []string
	// onRequest runs during a download.
	onRequest func(address string)
}

func newVendorSite() *vendorSite {
	site := &vendorSite{files: map[string]string{}, redirects: map[string]string{}}
	previous := http.DefaultTransport
	http.DefaultTransport = site
	DeferCleanup(func() { http.DefaultTransport = previous })
	DeferCleanup(sdk.SetArtifactDirsForTesting(GinkgoT().TempDir(), GinkgoT().TempDir()))
	return site
}

const sums = "https://vendor.test/app/checksums.txt"

// publish serves content at address and lists it in the checksum file.
func (s *vendorSite) publish(address, content string) {
	s.files[address] = content
	name, _ := url.PathUnescape(path.Base(address))
	s.files[sums] = fmt.Sprintf("%x *%s\n", sha256.Sum256([]byte(content)), name)
}

func (s *vendorSite) RoundTrip(r *http.Request) (*http.Response, error) {
	address := r.URL.String()
	s.requested = append(s.requested, address)
	if s.onRequest != nil {
		s.onRequest(address)
	}
	content, ok := s.files[address]
	response := &http.Response{Status: "200 OK", StatusCode: http.StatusOK, Header: http.Header{}, ContentLength: int64(len(content)), Body: io.NopCloser(bytes.NewReader([]byte(content))), Request: r}
	if !ok {
		response.Status, response.StatusCode = "404 Not Found", http.StatusNotFound
	}
	if location, ok := s.redirects[address]; ok {
		response.Status, response.StatusCode = "302 Found", http.StatusFound
		response.Header.Set("Location", location)
	}
	return response, nil
}

func send(plugin sdk.RequestHandler, command, scope string, items ...VendorItem) (sdk.Response, error) {
	request := sdktest.NewRequest(command).Scope(scope)
	for _, item := range items {
		request.Item(item)
	}
	return sdktest.RunProvider(context.Background(), plugin, request.Build())
}

func describe(plugin sdk.RequestHandler, command, scope string, item VendorItem) (sdk.Description, error) {
	return sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest(command).Scope(scope).Item(item).DryRun(true).Build())
}
