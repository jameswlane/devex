package sdk_test

import (
	"context"
	"errors"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("SettingsBatch", func() {
	var (
		batch   sdk.SettingsBatch
		changes []sdk.Change
		failure = errors.New("native failure")
	)

	apply := func(ctx context.Context, set func(key string) error) string {
		batch, changes = sdk.SettingsBatch{}, nil
		settings := []sdk.GSetting{{"org.x", "a", "1"}, {"org.x", "b", "2"}, {"org.x", "c", ""}}
		return sdktest.CaptureStdout(GinkgoT(), func() {
			changes = batch.Apply(ctx, sdk.GSettingWrites(settings, func(_ context.Context, _, key, _ string) error { return set(key) }))
		})
	}

	It("keeps writing after a failure and reports each write", func() {
		output := apply(context.Background(), func(key string) error {
			if key == "a" {
				return failure
			}
			return nil
		})
		Expect(output).To(Equal("Warning: Failed to set org.x.a: native failure\n✓ Set org.x.b to 2\n✓ Set org.x.c\n"))
		Expect(batch.Err(context.Background(), "x")).To(Succeed())
		Expect(changes).To(HaveLen(2))
		Expect(changes[0]).To(Equal(sdk.Change{Kind: "gsetting", Action: "set", Name: "org.x.b", Detail: map[string]any{"value": "2"}}))
	})

	It("fails when no write works", func() {
		apply(context.Background(), func(string) error { return failure })
		err := batch.Err(context.Background(), "x")
		Expect(err).To(MatchError("x applied no settings: all 3 writes failed: native failure"))
		Expect(err).To(MatchError(failure))
	})

	It("stops at a cancellation and reports it", func() {
		ctx, cancel := context.WithCancel(context.Background())
		output := apply(ctx, func(string) error { cancel(); return nil })
		Expect(output).To(Equal("✓ Set org.x.a to 1\n"))
		Expect(batch.Err(ctx, "x")).To(MatchError("x stopped after 1 settings: context canceled"))
		_, err := sdk.ThemeApplied(ctx, "Arc", "gsetting", "org.x.theme")
		Expect(err).To(MatchError(context.Canceled))
		_, err = sdk.WallpaperSet(ctx, "/wall.png", "gsetting", "org.x.uri")
		Expect(err).To(MatchError(context.Canceled))
	})
})
