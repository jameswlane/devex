package commands

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/viper"
)

// maxPreviewedFiles is how many files of one kind a dry run names.
const maxPreviewedFiles = 20

// dryRunRequested reports whether the user asked for a dry run with --dry-run,
// DEVEX_DRY_RUN or dry-run in the configuration file. The root command resolves
// all three before a command runs, so no command needs a flag of its own.
func dryRunRequested() bool { return viper.GetBool("dry-run") }

// previewFile says that a command would write path. It fails where writing it
// is sure to fail.
func previewFile(out io.Writer, path string) error {
	verb := "write"
	switch info, err := os.Stat(path); {
	case err == nil && info.IsDir():
		return fmt.Errorf("can't write %s: it is a folder", path)
	case err == nil:
		verb = "replace"
	case !errors.Is(err, fs.ErrNotExist):
		return err
	default:
		if info, err := os.Stat(filepath.Dir(path)); err != nil {
			return fmt.Errorf("can't write %s: %w", path, err)
		} else if !info.IsDir() {
			return fmt.Errorf("can't write %s: %s is not a folder", path, filepath.Dir(path))
		}
	}
	_, err := fmt.Fprintf(out, "Would %s %s\n", verb, path)
	return err
}

// printFileList prints one line for each path after a title, and nothing
// without any.
func printFileList(out io.Writer, title string, paths []string) {
	if len(paths) == 0 {
		return
	}
	fmt.Fprintf(out, "%s %d file(s):\n", title, len(paths))
	for i, path := range paths {
		if i == maxPreviewedFiles {
			fmt.Fprintf(out, "  and %d more\n", len(paths)-i)
			return
		}
		fmt.Fprintf(out, "  %s\n", path)
	}
}

// previewTree prints what apply would change in dir. It runs apply on a copy of
// dir in a temporary folder, so a preview does the same work, and fails for the
// same reasons, as the command itself.
func previewTree(out io.Writer, dir string, apply func(dir string) error) error {
	staging, err := os.MkdirTemp("", "devex-dry-run-*")
	if err != nil {
		return fmt.Errorf("create a folder for the preview: %w", err)
	}
	defer func() { _ = os.RemoveAll(staging) }()
	copied := filepath.Join(staging, "copy")
	if err := os.Mkdir(copied, 0o700); err != nil {
		return err
	}
	if err := copyPreviewTree(dir, copied, nil); err != nil {
		return fmt.Errorf("copy %s for the preview: %w", dir, err)
	}
	before, err := readTree(copied)
	if err != nil {
		return err
	}
	if err := apply(copied); err != nil {
		return previewError{err, copied, dir}
	}
	after, err := readTree(copied)
	if err != nil {
		return err
	}
	var added, replaced, removed []string
	for name, data := range after {
		if old, existed := before[name]; !existed {
			added = append(added, filepath.Join(dir, name))
		} else if !bytes.Equal(old, data) {
			replaced = append(replaced, filepath.Join(dir, name))
		}
	}
	for name := range before {
		if _, kept := after[name]; !kept {
			removed = append(removed, filepath.Join(dir, name))
		}
	}
	for _, paths := range [][]string{added, replaced, removed} {
		slices.Sort(paths)
	}
	printFileList(out, "Would write", added)
	printFileList(out, "Would replace", replaced)
	printFileList(out, "Would delete", removed)
	if len(added)+len(replaced)+len(removed) == 0 {
		fmt.Fprintf(out, "Would change no files in %s\n", dir)
	}
	return nil
}

// previewError names the real folder where err names its copy.
type previewError struct {
	error
	copied, dir string
}

func (e previewError) Error() string {
	return strings.ReplaceAll(e.error.Error(), e.copied, e.dir)
}

func (e previewError) Unwrap() error { return e.error }

// copyPreviewTree copies the files of src into dst, which exists. It copies what
// a link points to, because writing through a copied link would change the real
// file. Git's own folder is left out: no command touches it. parents are the
// folders above src, to end links that lead back to one of them.
func copyPreviewTree(src, dst string, parents []os.FileInfo) error {
	info, err := os.Stat(src)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if slices.ContainsFunc(parents, func(parent os.FileInfo) bool { return os.SameFile(parent, info) }) {
		return nil
	}
	parents = append(slices.Clip(parents), info)
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		from, to := filepath.Join(src, entry.Name()), filepath.Join(dst, entry.Name())
		info, err := os.Stat(from)
		switch {
		case errors.Is(err, fs.ErrNotExist): // a broken link, or a file that is gone by now
			continue
		case err != nil:
			return err
		case info.IsDir():
			if entry.Name() == ".git" {
				continue
			}
			if err := os.Mkdir(to, 0o700); err != nil {
				return err
			}
			if err := copyPreviewTree(from, to, parents); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			if err := copyPreviewFile(from, to); err != nil {
				return err
			}
		}
	}
	return nil
}

// copyPreviewFile copies src to the new file dst, which only this user can read.
func copyPreviewFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

// readTree returns the content of every file in dir by its path in dir.
func readTree(dir string) (map[string][]byte, error) {
	files := map[string][]byte{}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(root.FS(), path)
		files[filepath.FromSlash(path)] = data
		return err
	})
	return files, err
}
