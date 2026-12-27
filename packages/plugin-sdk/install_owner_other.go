//go:build !unix

package sdk

import (
	"errors"
	"fmt"
	"os"
)

var errUnixOwnership = fmt.Errorf("plugin ownership requires Unix: %w", errors.ErrUnsupported)

func checkDirectoryOwner(_ os.FileInfo, _ int) error {
	return errUnixOwnership
}
