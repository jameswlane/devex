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
// decline or blank line, and (true, nil) for "y" (case-insensitive). When ctx is
// cancelled before the answer is used, it returns the context's error.
func ConfirmRestore(ctx context.Context, backupFile, warning string) (bool, error) {
	if IsUnattended(ctx) {
		return false, ErrRestoreConfirmationRequired
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	fmt.Printf("Restoring from backup: %s\n", backupFile)
	if warning != "" {
		fmt.Println(warning)
	}
	fmt.Print("Continue? [y/N]: ")

	type answer struct {
		text string
		err  error
	}
	// A read from a terminal can't be interrupted, so a cancelled prompt leaves
	// it behind. The plugin process ends soon after.
	answers := make(chan answer, 1)
	stdin := os.Stdin
	go func() {
		text, err := bufio.NewReader(stdin).ReadString('\n')
		answers <- answer{text, err}
	}()
	var response answer
	select {
	case <-ctx.Done():
	case response = <-answers:
	}
	// Both can be ready at once, and a cancelled restore must not go on.
	if err := ctx.Err(); err != nil {
		fmt.Println()
		return false, err
	}
	if response.err != nil && (!errors.Is(response.err, io.EOF) || response.text == "") {
		return false, ErrRestoreConfirmationRequired
	}
	return strings.EqualFold(strings.TrimSpace(response.text), "y"), nil
}
