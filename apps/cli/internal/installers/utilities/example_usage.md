# Installer error handling

### Creating Structured Errors

#### System Errors
```go
// For system validation failures
err := utilities.NewSystemError("apt", "APT not available", underlyingErr)
// Automatically includes suggestions like:
// - "Ensure apt is installed and available in PATH"
// - "Check system requirements and dependencies"
// - "Verify user has necessary permissions"
```

#### Package Errors
```go
// For package operation failures
err := utilities.NewPackageError("install", "nginx", "apt", underlyingErr)
// Automatically includes install-specific suggestions like:
// - "Update package metadata/cache"
// - "Check package name spelling"
// - "Verify package exists in configured repositories"
// - "Check available disk space"

err := utilities.NewPackageError("uninstall", "nginx", "apt", underlyingErr)
// Includes uninstall-specific suggestions like:
// - "Verify package is actually installed"
// - "Check for dependent packages that prevent removal"
```

#### Repository Errors
```go
// For database/repository operations
err := utilities.NewRepositoryError("add", "nginx", "apt", underlyingErr)
// Includes suggestions like:
// - "Check database connectivity"
// - "Verify repository configuration"
// - "Try operation again after a short delay"
```

#### Network Errors
```go
// For download/connectivity issues
err := utilities.NewNetworkError("download", "package.deb", "apt", underlyingErr)
// Includes suggestions like:
// - "Check internet connectivity"
// - "Verify repository URLs are accessible"
// - "Try again later if servers are temporarily unavailable"
// - "Check firewall and proxy settings"
```

### Error Wrapping
```go
// Wrap existing errors with installer context
err := utilities.WrapError(originalErr, utilities.ErrorTypePackage, "install", packageName, "apt")
```

### Error Checking
```go
// Check error types
if errors.Is(err, utilities.ErrPackageNotFound) {
    // Handle package not found specifically
}

if errors.Is(err, utilities.ErrSystemValidation) {
    // Handle system validation failures
}

// Check if error is recoverable
if installerErr, ok := err.(*utilities.InstallerError); ok {
    if installerErr.Recoverable {
        // Suggest retry or alternative approach
        log.Info("Operation failed but may succeed on retry", "suggestions", installerErr.Suggestions)
    }
}
```
