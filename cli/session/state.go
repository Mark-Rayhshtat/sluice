package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// State is the record of a running session, kept in <dir>/session.json.
// It holds no secrets: the auth token lives only in the memory of "sluice up".
type State struct {
	MicrovmID string    `json:"microvm_id"`
	Region    string    `json:"region"`
	Profile   string    `json:"profile,omitempty"`
	Endpoint  string    `json:"endpoint"`
	AgentPort int       `json:"agent_port"`
	StartedAt time.Time `json:"started_at"`
	ExpiresAt time.Time `json:"expires_at"`
	PID       int       `json:"pid"` // the "sluice up" process
}

const stateFile = "session.json"

// Dir returns the state directory: $SLUICE_STATE_DIR if set, else ~/.sluice.
func Dir() (string, error) {
	if d := os.Getenv("SLUICE_STATE_DIR"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("state directory: %w", err)
	}
	return filepath.Join(home, ".sluice"), nil
}

// SaveState writes the state file (mode 0600, directory 0700). It writes a
// temporary file and renames it, so a crash never leaves half a file.
func SaveState(dir string, st State) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".session-*.json") // created with mode 0600
	if err != nil {
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, stateFile))
}

// LoadState reads the state file. No file means no session: (nil, nil).
func LoadState(dir string) (*State, error) {
	data, err := os.ReadFile(filepath.Join(dir, stateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("state file %s: %w", filepath.Join(dir, stateFile), err)
	}
	return &st, nil
}

// RemoveStateIf removes the state file only if it still records microvmID.
// A newer session started meanwhile keeps its record.
func RemoveStateIf(dir, microvmID string) error {
	st, err := LoadState(dir)
	if err != nil || st == nil || st.MicrovmID != microvmID {
		return err
	}
	err = os.Remove(filepath.Join(dir, stateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
