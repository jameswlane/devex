# Test Helper Package

This package provides utilities for managing test logging and output during Ginkgo test runs.

## Purpose

The testhelper package standardizes log suppression across all test suites to:
- Reduce test noise and improve readability
- Make it easier to spot actual test failures
- Provide consistent test output formatting

## Usage

### Isolating profiles and template inputs

Call `testhelper.GuardProfile(t)` once in the suite's test function after
`ResolveTempDir` (if used) and before `RunSpecs`. It redirects inherited
profile paths to a temporary directory and reports unexpected writes after
each spec. In `BeforeEach`, call `testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())`
**before** setting any XDG or DevEx directory overrides for the spec.

For template suites, call `testhelper.ClearTemplateInputs(GinkgoT())` in
`BeforeEach`. It unsets inherited `DEVEX_INPUT_*` answers, including empty
values, and restores them at spec cleanup.

### Suppressing Logs in Test Suites

In your `*_suite_test.go` files, add the following:

```go
import (
    "testing"
    
    "github.com/jameswlane/devex/pkg/testhelper"
    . "github.com/onsi/ginkgo/v2"
    . "github.com/onsi/gomega"
)

func TestYourPackage(t *testing.T) {
    RegisterFailHandler(Fail)
    RunSpecs(t, "Your Package Suite")
}

// Set up test logging suppression for all tests in this suite
var _ = BeforeEach(func() {
    testhelper.SuppressLogs()
})
```

## Implementation Details

- Uses the charmbracelet/log package's writer interface
- Redirects all log output to `io.Discard` by default
- Thread-safe for parallel test execution

## Migration Guide

To migrate existing test suites:

1. Add the testhelper import
2. Add the BeforeEach block with `testhelper.SuppressLogs()`
3. Remove any manual log suppression code
4. Test suites will now run with clean output

## Benefits

- **Cleaner test output**: Only see test results, not application logs
- **Faster test runs**: No I/O overhead from logging
- **Better CI/CD integration**: Cleaner logs in CI pipelines
