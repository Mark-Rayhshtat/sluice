package main

import (
	"fmt"
	"runtime"
)

// versionString describes this build: the release version (set with
// -ldflags "-X main.version=v0.1.0", "dev" otherwise) and the platform.
func versionString() string {
	return fmt.Sprintf("sluice %s (%s %s/%s)", version, runtime.Version(), runtime.GOOS, runtime.GOARCH)
}
