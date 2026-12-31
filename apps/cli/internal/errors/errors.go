package errors

import (
	"errors"
)

// New creates a new error.
func New(message string) error {
	return errors.New(message)
}

// Is checks if an error matches a target error.
func Is(err, target error) bool {
	return errors.Is(err, target)
}

var (
	ErrKeyNotFound = New("key not found")
)
