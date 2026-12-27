package dotfiles

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
)

const fetchHelperArg = "__devex-dotfiles-fetch"

type fetchRequest struct {
	Repository string `json:"repository"`
	Ref        string `json:"ref,omitempty"`
}

// fetchAsUser fetches in a child process of the invoking user and unpacks what
// it sends into a directory only root can change. Root never touches the
// child's own checkout, where the user could swap a file for a symlink.
func fetchAsUser(ctx context.Context, repository, ref string) (Checkout, error) {
	output, err := homeowner.RunSelf(ctx, fetchHelperArg, fetchRequest{Repository: repository, Ref: ref})
	if err != nil {
		return Checkout{}, err
	}
	commit, archive, ok := bytes.Cut(output, []byte("\n"))
	if !ok {
		return Checkout{}, errors.New("read fetched repository: no commit received")
	}
	dir, err := os.MkdirTemp("", "devex-dotfiles-*")
	if err != nil {
		return Checkout{}, err
	}
	checkout := Checkout{Dir: dir, Commit: string(commit)}
	if err := unpack(dir, bytes.NewReader(archive)); err != nil {
		_ = checkout.Remove()
		return Checkout{}, fmt.Errorf("read fetched repository: %w", err)
	}
	return checkout, nil
}

func unpack(dir string, archive io.Reader) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	reader := tar.NewReader(archive)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		switch header.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(filepath.FromSlash(header.Name), 0o700)
		case tar.TypeSymlink:
			err = root.Symlink(header.Linkname, filepath.FromSlash(header.Name))
		case tar.TypeReg:
			var file *os.File
			file, err = root.OpenFile(filepath.FromSlash(header.Name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err == nil {
				_, copyErr := io.CopyN(file, reader, header.Size)
				err = errors.Join(copyErr, file.Close())
			}
		default:
			err = fmt.Errorf("unexpected entry %q", header.Name)
		}
		if err != nil {
			return err
		}
	}
}

// RunFetchHelper handles the private subprocess entry point that fetches a
// repository as the invoking user. It writes the commit and a newline, then the
// files as a tar archive.
func RunFetchHelper(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (bool, error) {
	if len(args) == 0 || args[0] != fetchHelperArg {
		return false, nil
	}
	// Remove the checkout when interrupted, or when the parent stops reading.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGPIPE)
	defer stop()
	err := sendCheckout(ctx, stdin, stdout)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
	}
	return true, err
}

func sendCheckout(ctx context.Context, stdin io.Reader, stdout io.Writer) error {
	var request fetchRequest
	if err := json.NewDecoder(stdin).Decode(&request); err != nil {
		return err
	}
	checkout, err := Fetch(ctx, request.Repository, request.Ref)
	if err != nil {
		return err
	}
	defer func() { _ = checkout.Remove() }()
	if err := os.RemoveAll(filepath.Join(checkout.Dir, ".git")); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(stdout, checkout.Commit); err != nil {
		return err
	}
	archive := tar.NewWriter(stdout)
	if err := archive.AddFS(os.DirFS(checkout.Dir)); err != nil {
		return err
	}
	return archive.Close()
}
