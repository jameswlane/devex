package sdk

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// ErrRestoreConfirmationRequired is returned when a settings restore cannot
// read a typed confirmation from an interactive terminal.
var ErrRestoreConfirmationRequired = errors.New("restore needs a typed confirmation. Run it in a terminal without --non-interactive")

// ConfirmRestore prompts on stdout and reads a single confirmation line from
// stdin before restoring backupFile. It returns ErrRestoreConfirmationRequired
// in unattended mode or when stdin is closed or empty, (false, nil) for a typed
// decline or blank line, and (true, nil) for "y" (case-insensitive).
func ConfirmRestore(ctx context.Context, backupFile, warning string) (bool, error) {
	if IsUnattended(ctx) {
		return false, ErrRestoreConfirmationRequired
	}
	fmt.Printf("Restoring from backup: %s\n", backupFile)
	if warning != "" {
		fmt.Println(warning)
	}
	fmt.Print("Continue? [y/N]: ")
	response, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || response == "") {
		return false, ErrRestoreConfirmationRequired
	}
	return strings.EqualFold(strings.TrimSpace(response), "y"), nil
}
