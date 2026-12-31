package main

import (
	"fmt"
	"strings"
)

// settingsBatch tracks a multi-part configure operation where every part runs
// even if an earlier part fails. Any failed part causes the operation to fail
// and names every part that failed, while preserving the first error.
type settingsBatch struct {
	parts []string
	first error
}

// record tracks one part's result and returns err unchanged.
func (b *settingsBatch) record(part string, err error) error {
	if err == nil {
		return nil
	}
	b.parts = append(b.parts, part)
	if b.first == nil {
		b.first = err
	}
	return err
}

// err returns an error naming every failed part, or nil when all parts succeeded.
func (b *settingsBatch) err(operation string) error {
	if len(b.parts) == 0 {
		return nil
	}
	return fmt.Errorf("%s failed (%s): %w", operation, strings.Join(b.parts, ", "), b.first)
}
