package setup

import (
	"regexp"
)

// Compile regex patterns once at package initialization
var (
	emailRegex = regexp.MustCompile(`^[a-zA-Z0-9._%+\-]+@[a-zA-Z0-9.\-]+\.[a-zA-Z]{2,}$`)
)

// isValidEmail validates email format using regex
// This provides better validation than basic string checking while remaining practical
// Returns true if email matches standard email format
func isValidEmail(email string) bool {
	// Uses pre-compiled regex for better performance
	return emailRegex.MatchString(email)
}
