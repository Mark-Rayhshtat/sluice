package setup

import (
	_ "embed"
	"errors"

	"sluice/cli/agentpack"
)

// agent.zip is the sluice-agent code artifact (Dockerfile + Go sources).
// Regenerate it after changing the agent:
//
//	cd cli && go generate ./setup
//
//go:generate go run ../agentpack/cmd -src ../../agent -out agent.zip
//go:embed agent.zip
var embeddedAgent []byte

// ArtifactSource returns the function that gives the agent artifact and a
// short description of where it came from. An empty dir means the artifact
// embedded in this binary; otherwise dir is packed now (for development).
func ArtifactSource(dir string) func() ([]byte, string, error) {
	if dir == "" {
		return func() ([]byte, string, error) {
			if len(embeddedAgent) == 0 {
				return nil, "", errors.New("no agent artifact embedded in this build; run go generate ./setup or use -agent-src")
			}
			return embeddedAgent, "embedded agent", nil
		}
	}
	return func() ([]byte, string, error) {
		data, err := agentpack.Pack(dir)
		return data, "agent source " + dir, err
	}
}
