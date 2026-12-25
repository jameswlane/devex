package installers

import (
	"context"
	"os"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type pluginStreamsKey struct{}

// WithPluginStreams directs plugin calls executed under ctx to streams opened
// by open instead of the process terminal. open is called once per plugin call
// and returns that call's streams and a finish func that flushes and closes
// them after the call returns.
func WithPluginStreams(ctx context.Context, open func() (sdk.OperationIO, func())) context.Context {
	if open == nil {
		return ctx
	}
	return context.WithValue(ctx, pluginStreamsKey{}, open)
}

func pluginStreamOpener(ctx context.Context) func() (sdk.OperationIO, func()) {
	if ctx == nil {
		return nil
	}
	open, _ := ctx.Value(pluginStreamsKey{}).(func() (sdk.OperationIO, func()))
	return open
}

// PluginStreamsForTesting opens the plugin streams attached to ctx with
// WithPluginStreams, if any.
func PluginStreamsForTesting(ctx context.Context) (sdk.OperationIO, func(), bool) {
	open := pluginStreamOpener(ctx)
	if open == nil {
		return sdk.OperationIO{}, nil, false
	}
	streams, finish := open()
	return streams, finish, true
}

func quietPluginIO() sdk.OperationIO {
	return sdk.OperationIO{Stdout: os.Stderr, Stderr: os.Stderr}
}

type pluginInstalledExecutor interface {
	RunInstalledPlugin(context.Context, string, sdk.Request, sdk.PluginRunOptions) (sdk.Response, error)
}

// runPlugin dispatches req to executor, honouring streams attached to ctx with
// WithPluginStreams. Without them, defaultIO selects RunPluginWithIO when
// non-nil and RunPlugin otherwise.
func runPlugin(ctx context.Context, executor pluginExecutor, pluginName string, req sdk.Request, defaultIO *sdk.OperationIO) (sdk.Response, error) {
	if ioExec, ok := executor.(pluginIOExecutor); ok {
		if open := pluginStreamOpener(ctx); open != nil {
			streams, finish := open()
			if finish != nil {
				defer finish()
			}
			return ioExec.RunPluginWithIO(ctx, pluginName, req, streams)
		}
		if defaultIO != nil {
			return ioExec.RunPluginWithIO(ctx, pluginName, req, *defaultIO)
		}
	}
	return executor.RunPlugin(ctx, pluginName, req)
}

// runInstalledPlugin dispatches req to an already installed plugin, honouring
// streams attached to ctx with WithPluginStreams.
func runInstalledPlugin(ctx context.Context, executor pluginInstalledExecutor, pluginName string, req sdk.Request, defaultIO sdk.OperationIO) (sdk.Response, error) {
	streams := defaultIO
	if open := pluginStreamOpener(ctx); open != nil {
		var finish func()
		streams, finish = open()
		if finish != nil {
			defer finish()
		}
	}
	return executor.RunInstalledPlugin(ctx, pluginName, req, sdk.PluginRunOptions{IO: streams})
}
