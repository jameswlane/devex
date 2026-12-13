package vcshost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"
)

// errKeyScope reports a GitHub token without the admin:public_key scope.
var errKeyScope = errors.New("missing admin:public_key scope")

func (h account) refreshCommand() string {
	return "gh auth refresh --hostname " + h.host + " --scopes admin:public_key"
}

type publicKey struct {
	ID    int64  `json:"id"`
	Key   string `json:"key"`
	Usage string `json:"usage_type"`
}

func (h account) listKeys(ctx context.Context) ([]publicKey, error) {
	var keys []publicKey
	if h.service == GitLab {
		for page := 1; ; page++ {
			data, err := h.command(ctx, "ssh-key", "list", "--output", "json", "--per-page", "100", "--page", strconv.Itoa(page)).Output()
			if err != nil {
				return nil, fmt.Errorf("glab ssh-key list failed: %w", err)
			}
			var batch []publicKey
			if json.Unmarshal(data, &batch) != nil {
				return nil, errors.New("invalid glab ssh-key list response")
			}
			keys = append(keys, batch...)
			if len(batch) < 100 {
				return keys, nil
			}
		}
	}
	// gh's non-TTY output is tab-separated: title, full public key,
	// creation time, numeric ID, key type. TTY output truncates key bodies.
	// gh only warns when one of its two key lists fails, and can still exit
	// 0, so a missing scope is detected from its scope suggestion.
	var warnings bytes.Buffer
	cmd := h.command(ctx, "ssh-key", "list")
	cmd.Stderr = &warnings
	data, err := cmd.Output()
	if strings.Contains(warnings.String(), `"admin:public_key" scope`) || strings.Contains(warnings.String(), `"read:public_key" scope`) {
		return nil, errKeyScope
	}
	if err != nil {
		return nil, fmt.Errorf("gh ssh-key list failed: %w", err)
	}
	for line := range strings.SplitSeq(strings.TrimRight(string(data), "\r\n"), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(strings.TrimSuffix(line, "\r"), "\t")
		if len(fields) < 5 {
			return nil, errors.New("unexpected gh ssh-key list output")
		}
		tail := fields[len(fields)-4:]
		id, err := strconv.ParseInt(tail[2], 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid gh SSH key ID")
		}
		keys = append(keys, publicKey{ID: id, Key: tail[0], Usage: tail[3]})
	}
	return keys, nil
}

func keyBody(key string) string {
	fields := strings.Fields(key)
	if len(fields) < 2 {
		return ""
	}
	return fields[1]
}

func (h account) findKey(ctx context.Context, body string) (int64, error) {
	keys, err := h.listKeys(ctx)
	if err != nil {
		return 0, err
	}
	for _, key := range keys {
		if keyBody(key.Key) == body && !strings.EqualFold(key.Usage, "signing") {
			if key.ID <= 0 {
				return 0, errors.New("invalid SSH key ID")
			}
			return key.ID, nil
		}
	}
	return 0, nil
}

func (h account) upload(ctx context.Context, path, title string, report *Report) error {
	if !filepath.IsAbs(path) || !strings.HasSuffix(path, ".pub") {
		return errors.New("expected an absolute .pub path")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 65536 {
		return errors.New("expected a regular public key file")
	}
	data, err := os.ReadFile(path) //nolint:gosec // validated public key selected by tool-git
	if err != nil {
		return errors.New("cannot read selected public key")
	}
	key, _, options, rest, err := ssh.ParseAuthorizedKey(data)
	if err != nil || len(options) != 0 || len(rest) != 0 || strings.ContainsAny(strings.TrimSpace(string(data)), "\r\n") {
		return errors.New("expected a single SSH public key")
	}
	body := keyBody(string(ssh.MarshalAuthorizedKey(key)))
	id, err := h.findKey(ctx, body)
	if errors.Is(err, errKeyScope) {
		return fmt.Errorf("gh on %s cannot manage SSH keys: run `%s`, then rerun devex setup", h.host, h.refreshCommand())
	}
	if err != nil {
		return err
	}
	if id != 0 {
		report.Changes = append(report.Changes, h.host+": SSH key already uploaded (unchanged)")
		return nil
	}
	if title == "" {
		title = "DevEx"
	}
	cmd := h.command(ctx, "ssh-key", "add", path, "--title", title)
	// gh exits successfully even if another client added the key after
	// our list call. Never claim ownership of that key for undo.
	var diagnostic bytes.Buffer
	if h.service == GitHub {
		cmd.Stderr = &diagnostic
	}
	if err := cmd.Run(); err != nil {
		// A session that can only read keys lists them but cannot add one.
		if strings.Contains(diagnostic.String(), `public_key" scope`) {
			return fmt.Errorf("gh on %s cannot upload SSH keys: run `%s`, then rerun devex setup", h.host, h.refreshCommand())
		}
		return fmt.Errorf("upload SSH key to %s: %w", h.host, err)
	}
	if strings.Contains(diagnostic.String(), "Public key already exists") {
		report.Changes = append(report.Changes, h.host+": SSH key already uploaded (unchanged)")
		return nil
	}
	report.Changes = append(report.Changes, "Uploaded SSH public key to "+h.host)
	id, err = h.findKey(ctx, body)
	if err != nil || id == 0 {
		return fmt.Errorf("cannot verify uploaded key ID on %s; remove it manually if needed", h.host)
	}
	report.Undo = append(report.Undo, Undo{Service: h.service, Host: h.host, KeyID: id, Digest: digest(body)})
	return nil
}

func (h account) removeKey(ctx context.Context, u Undo) error {
	keys, err := h.listKeys(ctx)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if key.ID != u.KeyID || strings.EqualFold(key.Usage, "signing") {
			continue
		}
		if digest(keyBody(key.Key)) != u.Digest {
			return errors.New("SSH key changed since setup; refusing deletion")
		}
		args := []string{"ssh-key", "delete", strconv.FormatInt(key.ID, 10)}
		if h.service == GitHub {
			args = append(args, "--yes")
		}
		return h.command(ctx, args...).Run()
	}
	return nil
}
