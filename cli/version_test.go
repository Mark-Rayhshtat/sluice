package main

import (
	"runtime"
	"strings"
	"testing"
)

func TestVersionString(t *testing.T) {
	old := version
	defer func() { version = old }()

	version = "v1.2.3"
	got := versionString()
	for _, want := range []string{"sluice v1.2.3", runtime.GOOS + "/" + runtime.GOARCH} {
		if !strings.Contains(got, want) {
			t.Errorf("versionString() = %q, want it to contain %q", got, want)
		}
	}
}
