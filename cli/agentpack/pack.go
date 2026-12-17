// Package agentpack builds the sluice-agent code artifact: a zip of the
// agent's Dockerfile and Go sources. AWS builds the image from it (the
// Dockerfile compiles the agent), so no Docker or Go toolchain for linux is
// needed on the laptop.
//
// The same function serves two callers: the go:generate step that embeds the
// artifact into the sluice binary, and "sluice init -agent-src <dir>" for
// development.
package agentpack

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// fixedTime is written as every file's modification time, so packing the
// same sources twice gives the same bytes (stable diffs of the embedded zip).
var fixedTime = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// required files must exist in the agent directory.
var required = []string{"Dockerfile", ".dockerignore", "go.mod", "go.sum"}

// Files lists the agent files that go into the artifact: the required files
// and every non-test .go file in dir (not in subdirectories), sorted.
func Files(dir string) ([]string, error) {
	files := append([]string(nil), required...)
	for _, f := range required {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			return nil, fmt.Errorf("agent source %s: %w", dir, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("agent source %s: %w", dir, err)
	}
	var sources []string
	for _, e := range entries {
		n := e.Name()
		if e.Type().IsRegular() && strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, "_test.go") {
			sources = append(sources, n)
		}
	}
	if len(sources) == 0 {
		return nil, fmt.Errorf("agent source %s: no .go files", dir)
	}
	sort.Strings(sources)
	return append(files, sources...), nil
}

// Pack returns the zip of Files(dir).
func Pack(dir string) ([]byte, error) {
	files, err := Files(dir)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range files {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		w, err := zw.CreateHeader(&zip.FileHeader{
			Name:     name,
			Method:   zip.Deflate,
			Modified: fixedTime,
		})
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
