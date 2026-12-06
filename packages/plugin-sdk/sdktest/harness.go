package sdktest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// RequestBuilder builds a v2 sdk.Request for testing providers and binaries.
type RequestBuilder struct {
	req sdk.Request
	err error
}

// NewRequest starts building a v2 Request for command.
func NewRequest(command string) *RequestBuilder {
	return &RequestBuilder{
		req: sdk.NewRequest(command),
	}
}

// APIVersion overrides api_version (for testing version refusal).
func (b *RequestBuilder) APIVersion(version int) *RequestBuilder {
	b.req.APIVersion = version
	return b
}

// TargetCommand sets target_command (used with command "describe").
func (b *RequestBuilder) TargetCommand(command string) *RequestBuilder {
	b.req.TargetCommand = command
	return b
}

// Item appends one typed item to the request.
func (b *RequestBuilder) Item(item any) *RequestBuilder {
	if b.err != nil {
		return b
	}
	raw, err := sdk.MarshalItem(item)
	if err != nil {
		b.err = err
		return b
	}
	b.req.Items = append(b.req.Items, raw)
	return b
}

// Items appends several typed items to the request.
func (b *RequestBuilder) Items(items ...any) *RequestBuilder {
	for _, item := range items {
		b.Item(item)
	}
	return b
}

// Settings sets the provider-wide settings object on the request.
func (b *RequestBuilder) Settings(settings any) *RequestBuilder {
	if b.err != nil {
		return b
	}
	raw, err := sdk.MarshalSettings(settings)
	if err != nil {
		b.err = err
		return b
	}
	b.req.Settings = raw
	return b
}

// Environment sets the host environment metadata on the request.
func (b *RequestBuilder) Environment(env sdk.Environment) *RequestBuilder {
	b.req.Environment = env
	return b
}

// Options sets the request options struct.
func (b *RequestBuilder) Options(opts sdk.RequestOptions) *RequestBuilder {
	b.req.Options = opts
	return b
}

// DryRun sets options.dry_run.
func (b *RequestBuilder) DryRun(enabled bool) *RequestBuilder {
	b.req.Options.DryRun = enabled
	return b
}

// Unattended sets options.unattended.
func (b *RequestBuilder) Unattended(enabled bool) *RequestBuilder {
	b.req.Options.Unattended = enabled
	return b
}

// Scope sets options.scope ("user", "system", "machine", or "").
func (b *RequestBuilder) Scope(scope string) *RequestBuilder {
	b.req.Options.Scope = scope
	return b
}

// Build returns the constructed sdk.Request. Panics if an item or settings value could not be marshaled.
func (b *RequestBuilder) Build() sdk.Request {
	if b.err != nil {
		panic(fmt.Sprintf("sdktest.RequestBuilder: %v", b.err))
	}
	return b.req
}

// RunProvider executes handler in-process over a real per-run request/response
// file pair, returning the parsed Response and any failure error.
func RunProvider(ctx context.Context, handler sdk.RequestHandler, req sdk.Request) (sdk.Response, error) {
	var stdout, stderr bytes.Buffer
	resp, exitCode, err := RunProviderWithIO(ctx, handler, req, &stdout, &stderr)
	if err != nil {
		return resp, err
	}
	if exitCode != 0 {
		if resErr := resp.Err(); resErr != nil {
			return resp, resErr
		}
		if tail := strings.TrimSpace(stderr.String()); tail != "" {
			return resp, fmt.Errorf("plugin exited with code %d: %s", exitCode, tail)
		}
		return resp, fmt.Errorf("plugin exited with code %d", exitCode)
	}
	return resp, nil
}

// RunProviderWithIO executes handler in-process over a real per-run request/response
// file pair, returning the parsed Response, the process exit code, and any harness error.
func RunProviderWithIO(ctx context.Context, handler sdk.RequestHandler, req sdk.Request, stdout, stderr io.Writer) (sdk.Response, int, error) {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}

	reqBytes, err := json.Marshal(req)
	if err != nil {
		return sdk.Response{}, 1, fmt.Errorf("marshal request: %w", err)
	}

	runDir, err := os.MkdirTemp("", "devex-sdktest-*")
	if err != nil {
		return sdk.Response{}, 1, fmt.Errorf("create temp run dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(runDir) }()

	reqPath := filepath.Join(runDir, "request.json")
	if err := os.WriteFile(reqPath, reqBytes, 0o600); err != nil {
		return sdk.Response{}, 1, fmt.Errorf("write request file: %w", err)
	}
	respPath := filepath.Join(runDir, "events.ndjson")
	if err := os.WriteFile(respPath, nil, 0o600); err != nil {
		return sdk.Response{}, 1, fmt.Errorf("create response file: %w", err)
	}

	exitCode := sdk.RunWithContext(ctx, handler, []string{"--request", reqPath, "--response", respPath}, stdout, stderr)

	file, err := os.Open(respPath)
	if err != nil {
		return sdk.Response{}, exitCode, fmt.Errorf("open response file: %w", err)
	}
	defer func() { _ = file.Close() }()

	resp, parseErr := sdk.ParseEvents(file, nil)
	if parseErr != nil {
		return resp, exitCode, parseErr
	}
	return resp, exitCode, nil
}

// DescribeProvider invokes handler's describe command in-process and validates the returned Description.
func DescribeProvider(ctx context.Context, handler sdk.RequestHandler, req sdk.Request) (sdk.Description, error) {
	target := strings.TrimSpace(req.TargetCommand)
	if target == "" {
		target = strings.TrimSpace(req.Command)
	}
	describeReq := req
	describeReq.Command = sdk.CommandDescribe
	describeReq.TargetCommand = target
	describeReq.Options.DryRun = true
	describeReq.Options.Unattended = true

	var stdout, stderr bytes.Buffer
	resp, exitCode, err := RunProviderWithIO(ctx, handler, describeReq, &stdout, &stderr)
	if err != nil {
		return sdk.Description{}, err
	}
	if exitCode == sdk.DescribeUnsupportedExitCode {
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
	if exitCode != 0 {
		if tail := strings.TrimSpace(stderr.String()); tail != "" {
			return sdk.Description{}, fmt.Errorf("describe failed (exit %d): %s", exitCode, tail)
		}
		return sdk.Description{}, fmt.Errorf("describe failed (exit %d)", exitCode)
	}
	return sdk.ExtractDescription(handler.Info().Name, target, resp)
}

// RunBinary executes a compiled plugin binary out-of-process using the v2 file transport.
func RunBinary(ctx context.Context, binaryPath string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Response, error) {
	return sdk.RunBinary(ctx, binaryPath, req, nil, opts)
}

// PluginInfo runs a compiled plugin binary with --plugin-info and decodes its manifest.
func PluginInfo(ctx context.Context, binaryPath string) (sdk.PluginInfo, error) {
	output, err := exec.CommandContext(ctx, binaryPath, "--plugin-info").Output()
	if err != nil {
		return sdk.PluginInfo{}, fmt.Errorf("run --plugin-info on %s: %w", binaryPath, err)
	}
	var info sdk.PluginInfo
	if err := json.Unmarshal(output, &info); err != nil {
		return sdk.PluginInfo{}, fmt.Errorf("decode --plugin-info from %s: %w", binaryPath, err)
	}
	return info, nil
}
