package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStateRoundTripAndMode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sluice")
	want := State{
		MicrovmID: "microvm-test",
		Region:    "us-east-1",
		Endpoint:  "ep.example",
		AgentPort: 8080,
		StartedAt: time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC),
		ExpiresAt: time.Date(2026, 12, 17, 10, 30, 0, 0, time.UTC),
		PID:       1234,
	}
	if err := SaveState(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadState(dir)
	if err != nil || got == nil {
		t.Fatalf("got %v, err %v", got, err)
	}
	if got.MicrovmID != want.MicrovmID || !got.ExpiresAt.Equal(want.ExpiresAt) || got.PID != want.PID {
		t.Errorf("got %+v", *got)
	}

	fi, err := os.Stat(filepath.Join(dir, stateFile))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode %v, want 0600", fi.Mode().Perm())
	}
	di, _ := os.Stat(dir)
	if di.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %v, want 0700", di.Mode().Perm())
	}
}

func TestLoadStateMissingIsNoSession(t *testing.T) {
	st, err := LoadState(t.TempDir())
	if st != nil || err != nil {
		t.Errorf("got %v, %v; want nil, nil", st, err)
	}
}

func TestRemoveStateIfKeepsNewerSession(t *testing.T) {
	dir := t.TempDir()
	if err := SaveState(dir, State{MicrovmID: "microvm-new"}); err != nil {
		t.Fatal(err)
	}
	if err := RemoveStateIf(dir, "microvm-old"); err != nil {
		t.Fatal(err)
	}
	if st, _ := LoadState(dir); st == nil || st.MicrovmID != "microvm-new" {
		t.Errorf("the newer record was removed: %v", st)
	}
	if err := RemoveStateIf(dir, "microvm-new"); err != nil {
		t.Fatal(err)
	}
	if st, _ := LoadState(dir); st != nil {
		t.Errorf("record still there: %+v", *st)
	}
	if err := RemoveStateIf(dir, "microvm-new"); err != nil {
		t.Errorf("second remove: %v", err)
	}
}
