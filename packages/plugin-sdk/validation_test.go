package sdk_test

import (
	"context"
	"errors"
	"runtime"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("sdk.TimeoutConfig", func() {
	Describe("DefaultTimeouts", func() {
		It("should return sensible default values", func() {
			defaults := sdk.DefaultTimeouts()

			Expect(defaults.Default).To(Equal(5 * time.Minute))
			Expect(defaults.Install).To(Equal(10 * time.Minute))
			Expect(defaults.Update).To(Equal(2 * time.Minute))
			Expect(defaults.Upgrade).To(Equal(15 * time.Minute))
			Expect(defaults.Search).To(Equal(30 * time.Second))
			Expect(defaults.Network).To(Equal(1 * time.Minute))
			Expect(defaults.Build).To(Equal(30 * time.Minute))
			Expect(defaults.Shell).To(Equal(5 * time.Minute))
		})
	})

	Describe("GetTimeout", func() {
		var config sdk.TimeoutConfig

		BeforeEach(func() {
			config = sdk.TimeoutConfig{
				Default: 1 * time.Minute,
				Install: 5 * time.Minute,
				Update:  30 * time.Second,
				Upgrade: 10 * time.Minute,
				Search:  10 * time.Second,
				Network: 45 * time.Second,
				Build:   20 * time.Minute,
				Shell:   2 * time.Minute,
			}
		})

		It("should return specific timeout for known operations", func() {
			Expect(config.GetTimeout("install")).To(Equal(5 * time.Minute))
			Expect(config.GetTimeout("update")).To(Equal(30 * time.Second))
			Expect(config.GetTimeout("upgrade")).To(Equal(10 * time.Minute))
			Expect(config.GetTimeout("search")).To(Equal(10 * time.Second))
			Expect(config.GetTimeout("network")).To(Equal(45 * time.Second))
			Expect(config.GetTimeout("build")).To(Equal(20 * time.Minute))
			Expect(config.GetTimeout("shell")).To(Equal(2 * time.Minute))
		})

		It("should be case insensitive", func() {
			Expect(config.GetTimeout("INSTALL")).To(Equal(5 * time.Minute))
			Expect(config.GetTimeout("Install")).To(Equal(5 * time.Minute))
			Expect(config.GetTimeout("iNsTaLl")).To(Equal(5 * time.Minute))
		})

		It("should return default timeout for unknown operations", func() {
			Expect(config.GetTimeout("unknown")).To(Equal(1 * time.Minute))
			Expect(config.GetTimeout("")).To(Equal(1 * time.Minute))
		})

		It("should fallback to system defaults when specific timeout is zero", func() {
			config.Install = 0
			Expect(config.GetTimeout("install")).To(Equal(1 * time.Minute)) // falls back to config default

			config.Default = 0
			Expect(config.GetTimeout("install")).To(Equal(sdk.DefaultTimeouts().Default))
		})
	})

})

var _ = Describe("sdk.TimeoutError", func() {
	Describe("Error", func() {
		It("should format error message without operation", func() {
			err := &sdk.TimeoutError{
				Command: "apt",
				Args:    []string{"install", "package"},
				Timeout: 5 * time.Minute,
			}

			expected := "command 'apt install package' timed out after 5m0s"
			Expect(err.Error()).To(Equal(expected))
		})

		It("should format error message with operation", func() {
			err := &sdk.TimeoutError{
				Command:   "apt",
				Args:      []string{"install", "package"},
				Timeout:   5 * time.Minute,
				Operation: "install",
			}

			expected := "command 'apt install package' timed out after 5m0s during install operation"
			Expect(err.Error()).To(Equal(expected))
		})

		It("should handle empty args", func() {
			err := &sdk.TimeoutError{
				Command: "apt",
				Args:    []string{},
				Timeout: 5 * time.Minute,
			}

			expected := "command 'apt ' timed out after 5m0s"
			Expect(err.Error()).To(Equal(expected))
		})
	})
})

var _ = Describe("sdk.ExecCommandOutputWithTimeoutAndOperation", func() {
	query := func(callerTimeout, timeout time.Duration) error {
		if runtime.GOOS == "windows" {
			Skip("needs the sleep command")
		}
		ctx, cancel := context.WithTimeout(context.Background(), callerTimeout)
		defer cancel()
		_, err := sdk.ExecCommandOutputWithTimeoutAndOperation(ctx, timeout, "search", "sleep", "10")
		return err
	}

	It("names the operation that ran out of time", func() {
		var timeoutErr *sdk.TimeoutError
		Expect(errors.As(query(time.Minute, 50*time.Millisecond), &timeoutErr)).To(BeTrue())
		Expect(timeoutErr.Operation).To(Equal("search"))
	})

	It("reports the caller's own deadline as such", func() {
		Expect(query(50*time.Millisecond, time.Minute)).To(MatchError(context.DeadlineExceeded))
	})
})
