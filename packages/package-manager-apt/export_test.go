package main

import "crypto/x509"

// SetSystemCertPoolForTest replaces the CA-root lookup and returns a restore
// function; x509 caches the real lookup per process, so tests cannot unset it.
func SetSystemCertPoolForTest(f func() (*x509.CertPool, error)) func() {
	prev := systemCertPool
	systemCertPool = f
	return func() { systemCertPool = prev }
}

// The specs in package main_test reach these functions through here.
var (
	PinnedAPTKey        = pinnedAptKey
	ValidateDebconfLine = validateDebconfLine
)
