package agentpack

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func agentDir(t *testing.T) string {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"Dockerfile": "FROM x", ".dockerignore": "*", "go.mod": "module a", "go.sum": "",
		"main.go": "package main", "allow.go": "package main", "main_test.go": "package main",
		"README.md": "#", "build.sh": "#!/bin/sh",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.Mkdir(filepath.Join(dir, "tests"), 0o755)
	os.WriteFile(filepath.Join(dir, "tests", "x.go"), []byte("package x"), 0o644)
	return dir
}

func TestFilesTakesSourcesOnly(t *testing.T) {
	got, err := Files(agentDir(t))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Dockerfile", ".dockerignore", "go.mod", "go.sum", "allow.go", "main.go"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("files = %v, want %v", got, want)
	}
}

func TestPackIsReproducible(t *testing.T) {
	dir := agentDir(t)
	a, err := Pack(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Pack(dir)
	if !bytes.Equal(a, b) {
		t.Error("two packs of the same sources differ")
	}
	zr, err := zip.NewReader(bytes.NewReader(a), int64(len(a)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	if strings.Join(names, " ") != "Dockerfile .dockerignore go.mod go.sum allow.go main.go" {
		t.Errorf("zip = %v", names)
	}
}

func TestPackNeedsDockerfile(t *testing.T) {
	dir := agentDir(t)
	os.Remove(filepath.Join(dir, "Dockerfile"))
	if _, err := Pack(dir); err == nil || !strings.Contains(err.Error(), "Dockerfile") {
		t.Fatalf("err = %v", err)
	}
}
