// Package session starts, watches and stops the Lambda MicroVM behind a
// Sluice session. It keeps a small state file so that a session left behind
// by a crashed CLI can be found and ended later with "sluice down".
package session

import (
	"errors"
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	// DefaultAgentPort is the port sluice-agent listens on inside the MicroVM.
	DefaultAgentPort = 8080
	// maxDurationLimit is the upper bound of RunMicrovm MaximumDurationInSeconds.
	maxDurationLimit = 8 * time.Hour
)

// Config is the "session:" section of sluice.yaml: what "sluice up" starts.
type Config struct {
	Region            string
	Profile           string // AWS profile; empty means the default credential chain
	Image             string // MicroVM image ARN or name
	ImageVersion      string // empty means the latest active version
	ExecutionRole     string // optional; the agent makes no AWS calls
	NetworkConnectors []string
	AgentPort         int
	MaxDuration       time.Duration // hard end of the session
	IdleSuspend       time.Duration // idle time before AWS suspends the MicroVM
	SuspendedTimeout  time.Duration // suspended time before AWS terminates it
}

type fileSession struct {
	Region            string   `yaml:"region"`
	Profile           string   `yaml:"profile"`
	Image             string   `yaml:"image"`
	ImageVersion      string   `yaml:"image_version"`
	ExecutionRole     string   `yaml:"execution_role"`
	NetworkConnectors []string `yaml:"network_connectors"`
	AgentPort         int      `yaml:"agent_port"`
	MaxDuration       string   `yaml:"max_duration"`
	IdleSuspend       string   `yaml:"idle_suspend"`
	SuspendedTimeout  string   `yaml:"suspended_timeout"`
}

// LoadConfig reads the session section from the sluice.yaml at path.
func LoadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	return ParseConfig(data)
}

// ParseConfig reads the session section from YAML bytes and fills defaults:
// agent port 8080, max duration 30m, idle suspend 5m, suspended timeout 10m.
func ParseConfig(data []byte) (Config, error) {
	var f struct {
		Session *fileSession `yaml:"session"`
	}
	if err := yaml.Unmarshal(data, &f); err != nil {
		return Config{}, fmt.Errorf("parse sluice.yaml: %w", err)
	}
	if f.Session == nil {
		return Config{}, errors.New(`sluice.yaml has no "session" section; "sluice up" needs at least region and image`)
	}
	s := f.Session
	c := Config{
		Region:            s.Region,
		Profile:           s.Profile,
		Image:             s.Image,
		ImageVersion:      s.ImageVersion,
		ExecutionRole:     s.ExecutionRole,
		NetworkConnectors: s.NetworkConnectors,
		AgentPort:         s.AgentPort,
	}
	if c.Region == "" {
		return Config{}, errors.New("session.region is required")
	}
	if c.Image == "" {
		return Config{}, errors.New("session.image is required")
	}
	if c.AgentPort == 0 {
		c.AgentPort = DefaultAgentPort
	}
	if c.AgentPort < 1 || c.AgentPort > 65535 {
		return Config{}, fmt.Errorf("session.agent_port %d out of range", c.AgentPort)
	}

	var err error
	if c.MaxDuration, err = duration("max_duration", s.MaxDuration, 30*time.Minute); err != nil {
		return Config{}, err
	}
	if c.MaxDuration < time.Minute || c.MaxDuration > maxDurationLimit {
		return Config{}, fmt.Errorf("session.max_duration %s must be between 1m and 8h", c.MaxDuration)
	}
	if c.IdleSuspend, err = duration("idle_suspend", s.IdleSuspend, 5*time.Minute); err != nil {
		return Config{}, err
	}
	if c.SuspendedTimeout, err = duration("suspended_timeout", s.SuspendedTimeout, 10*time.Minute); err != nil {
		return Config{}, err
	}
	return c, nil
}

func duration(name, s string, def time.Duration) (time.Duration, error) {
	if s == "" {
		return def, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < time.Second {
		return 0, fmt.Errorf("session.%s: %q is not a duration of at least 1s, like 30m", name, s)
	}
	return d, nil
}
