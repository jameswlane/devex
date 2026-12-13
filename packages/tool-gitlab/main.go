package main

import (
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/vcshost"
)

var version = "dev"

func newPlugin() *vcshost.Plugin {
	return vcshost.New(vcshost.GitLab, version)
}

func main() {
	sdk.Serve(newPlugin())
}
