package config

import (
	"testing"
)

// BenchmarkFileValidation tests filename validation performance
func BenchmarkFileValidation(b *testing.B) {
	testCases := []struct {
		name     string
		filename string
	}{
		{"Valid_Simple", "config.yaml"},
		{"Valid_Complex", "00-priority-application-config-v2.0.yaml"},
		{"Invalid_Traversal", "../../../etc/passwd.yaml"},
		{"Invalid_Dangerous", "config;rm -rf /.yaml"},
	}

	for _, tc := range testCases {
		b.Run(tc.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				isValidFilename(tc.filename)
			}
		})
	}
}
