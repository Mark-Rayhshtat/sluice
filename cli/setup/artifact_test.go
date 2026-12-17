package setup

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"sluice/cli/agentpack"
)

// The agent artifact embedded in the binary must match the agent sources in
// the repository, or a release would build an image from stale code. Fix a
// failure with: cd cli && go generate ./setup
func TestEmbeddedAgentMatchesSources(t *testing.T) {
	const dir = "../../agent"

	want, err := agentpack.Files(dir)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(embeddedAgent), int64(len(embeddedAgent)))
	if err != nil {
		t.Fatalf("embedded agent.zip: %v", err)
	}
	got := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		got[f.Name] = data
	}

	if len(got) != len(want) {
		t.Errorf("agent.zip has %d files, agent/ has %d; run: cd cli && go generate ./setup", len(got), len(want))
	}
	for _, name := range want {
		src, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		data, ok := got[name]
		if !ok {
			t.Errorf("agent.zip lacks %s; run: cd cli && go generate ./setup", name)
			continue
		}
		if !bytes.Equal(data, src) {
			t.Errorf("agent.zip is stale for %s; run: cd cli && go generate ./setup", name)
		}
	}
}
