package installers

import (
	"context"
	"errors"
	"os/user"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type timedHookAdapter struct {
	events []string
	times  []time.Time
}

func (a *timedHookAdapter) Run(_ context.Context, plan sdk.ExecutionPlan, _ sdk.OperationIO) error {
	a.events = append(a.events, plan.Args[len(plan.Args)-1])
	a.times = append(a.times, time.Now())
	return nil
}

var _ = Describe("Plain install hook runner (#1171)", func() {
	var adapter *timedHookAdapter

	BeforeEach(func() {
		origResolver, origAdapter := sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter
		DeferCleanup(func() {
			sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter = origResolver, origAdapter
		})
		home := GinkgoT().TempDir()
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				CurrentUser: func() (*user.User, error) {
					return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: home}, nil
				},
				LookupUser: func(string) (*user.User, error) {
					return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: home}, nil
				},
				Getenv: func(string) string { return "" },
			}
		}
		adapter = &timedHookAdapter{}
		sdk.DefaultPrivilegeAdapter = adapter
	})

	It("runs sleep hooks in order during plain installs", func() {
		app := types.AppConfig{
			BaseConfig:    types.BaseConfig{Name: "sleep-order"},
			InstallMethod: "curlpipe",
			PostInstall: []types.InstallCommand{
				{Shell: "first"},
				{Sleep: 1},
				{Shell: "second"},
			},
		}
		Expect(InstallApp(context.Background(), app, config.CrossPlatformSettings{}, nil)).To(Succeed())
		Expect(adapter.events).To(Equal([]string{"first", "second"}))
		Expect(adapter.times).To(HaveLen(2))
		Expect(adapter.times[1].Sub(adapter.times[0])).To(BeNumerically(">=", 900*time.Millisecond))
	})

	It("interrupts a sleep hook when the context is cancelled", func() {
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(50 * time.Millisecond)
			cancel()
		}()
		app := types.AppConfig{
			BaseConfig:    types.BaseConfig{Name: "sleep-cancel"},
			InstallMethod: "curlpipe",
			PostInstall: []types.InstallCommand{
				{Sleep: 5},
				{Shell: "after-cancel"},
			},
		}
		start := time.Now()
		err := InstallApp(ctx, app, config.CrossPlatformSettings{}, nil)
		Expect(errors.Is(err, context.Canceled)).To(BeTrue(), "expected context.Canceled, got: %v", err)
		Expect(time.Since(start)).To(BeNumerically("<", 2*time.Second))
		Expect(adapter.events).To(BeEmpty())
	})
})
