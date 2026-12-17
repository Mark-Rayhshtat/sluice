package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/lambdamicrovms"
	"github.com/aws/aws-sdk-go-v2/service/lambdamicrovms/types"
)

// API is the part of the Lambda MicroVMs client that Sluice uses. The SDK
// client satisfies it; tests use a fake.
type API interface {
	RunMicrovm(ctx context.Context, in *lambdamicrovms.RunMicrovmInput, opts ...func(*lambdamicrovms.Options)) (*lambdamicrovms.RunMicrovmOutput, error)
	GetMicrovm(ctx context.Context, in *lambdamicrovms.GetMicrovmInput, opts ...func(*lambdamicrovms.Options)) (*lambdamicrovms.GetMicrovmOutput, error)
	TerminateMicrovm(ctx context.Context, in *lambdamicrovms.TerminateMicrovmInput, opts ...func(*lambdamicrovms.Options)) (*lambdamicrovms.TerminateMicrovmOutput, error)
	CreateMicrovmAuthToken(ctx context.Context, in *lambdamicrovms.CreateMicrovmAuthTokenInput, opts ...func(*lambdamicrovms.Options)) (*lambdamicrovms.CreateMicrovmAuthTokenOutput, error)
}

// NewAPI builds an SDK client for region. An empty profile uses the default
// credential chain (AWS_PROFILE, SSO, environment, ...).
func NewAPI(ctx context.Context, region, profile string) (API, error) {
	opts := []func(*config.LoadOptions) error{config.WithRegion(region)}
	if profile != "" {
		opts = append(opts, config.WithSharedConfigProfile(profile))
	}
	cfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("aws config: %w", err)
	}
	return lambdamicrovms.NewFromConfig(cfg), nil
}

var (
	// PollInterval is how often Start checks whether the MicroVM is RUNNING.
	PollInterval = time.Second
	// StartTimeout bounds the wait for RUNNING.
	StartTimeout = 2 * time.Minute
)

const (
	tokenHeader = "X-aws-proxy-auth"
	// MaxTokenMinutes is the CreateMicrovmAuthToken limit.
	MaxTokenMinutes = 60
	stopTimeout     = 30 * time.Second
)

// Start runs a MicroVM for cfg, with payload as the body of its /run hook.
// save is called with the new state as soon as the MicroVM exists, before it
// is RUNNING, so a crash during start still leaves a record for "sluice down".
// If the MicroVM does not reach RUNNING, Start terminates it and returns the
// state with the error (the caller still owns the record).
func Start(ctx context.Context, api API, cfg Config, payload string, save func(State) error) (State, error) {
	in := &lambdamicrovms.RunMicrovmInput{
		ImageIdentifier:          aws.String(cfg.Image),
		ClientToken:              aws.String(clientToken()),
		MaximumDurationInSeconds: aws.Int32(seconds(cfg.MaxDuration)),
		IdlePolicy: &types.IdlePolicy{
			AutoResumeEnabled:        aws.Bool(true),
			MaxIdleDurationSeconds:   aws.Int32(seconds(cfg.IdleSuspend)),
			SuspendedDurationSeconds: aws.Int32(seconds(cfg.SuspendedTimeout)),
		},
		RunHookPayload:          aws.String(payload),
		EgressNetworkConnectors: cfg.NetworkConnectors,
	}
	if cfg.ImageVersion != "" {
		in.ImageVersion = aws.String(cfg.ImageVersion)
	}
	if cfg.ExecutionRole != "" {
		in.ExecutionRoleArn = aws.String(cfg.ExecutionRole)
	}

	out, err := api.RunMicrovm(ctx, in)
	if err != nil {
		return State{}, fmt.Errorf("run-microvm: %w", err)
	}
	started := time.Now()
	if out.StartedAt != nil {
		started = *out.StartedAt
	}
	st := State{
		MicrovmID: aws.ToString(out.MicrovmId),
		Region:    cfg.Region,
		Profile:   cfg.Profile,
		Endpoint:  Host(aws.ToString(out.Endpoint)),
		AgentPort: cfg.AgentPort,
		StartedAt: started,
		ExpiresAt: started.Add(cfg.MaxDuration),
		PID:       os.Getpid(),
	}
	if err := save(st); err != nil {
		stopQuietly(api, st.MicrovmID)
		return State{}, fmt.Errorf("save state: %w", err)
	}

	endpoint, err := waitRunning(ctx, api, st.MicrovmID)
	if err != nil {
		stopQuietly(api, st.MicrovmID)
		return st, err
	}
	if endpoint != "" && endpoint != st.Endpoint {
		st.Endpoint = endpoint
		if err := save(st); err != nil {
			return st, fmt.Errorf("save state: %w", err)
		}
	}
	return st, nil
}

func waitRunning(ctx context.Context, api API, id string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, StartTimeout)
	defer cancel()
	for {
		out, err := api.GetMicrovm(ctx, &lambdamicrovms.GetMicrovmInput{MicrovmIdentifier: aws.String(id)})
		if err != nil {
			return "", fmt.Errorf("get-microvm %s: %w", id, err)
		}
		switch out.State {
		case types.MicrovmStateRunning:
			return Host(aws.ToString(out.Endpoint)), nil
		case types.MicrovmStateTerminating, types.MicrovmStateTerminated:
			return "", fmt.Errorf("microvm %s is %s: %s", id, out.State, aws.ToString(out.StateReason))
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("microvm %s did not reach RUNNING (last state %s): %w", id, out.State, ctx.Err())
		case <-time.After(PollInterval):
		}
	}
}

// Status is what AWS reports about a MicroVM.
type Status struct {
	State    string // MicroVM state, or "GONE" when AWS no longer knows the id
	Reason   string
	Endpoint string
}

// Ended reports whether the MicroVM is finished or finishing.
func (s Status) Ended() bool {
	switch s.State {
	case "GONE", string(types.MicrovmStateTerminated), string(types.MicrovmStateTerminating):
		return true
	}
	return false
}

// Describe asks AWS for the state of MicroVM id.
func Describe(ctx context.Context, api API, id string) (Status, error) {
	out, err := api.GetMicrovm(ctx, &lambdamicrovms.GetMicrovmInput{MicrovmIdentifier: aws.String(id)})
	if isNotFound(err) {
		return Status{State: "GONE"}, nil
	}
	if err != nil {
		return Status{}, fmt.Errorf("get-microvm %s: %w", id, err)
	}
	return Status{
		State:    string(out.State),
		Reason:   aws.ToString(out.StateReason),
		Endpoint: Host(aws.ToString(out.Endpoint)),
	}, nil
}

// Stop terminates MicroVM id. One that has ended or no longer exists counts
// as stopped, so Stop is safe to call more than once.
func Stop(ctx context.Context, api API, id string) error {
	s, err := Describe(ctx, api, id)
	if err != nil {
		return err
	}
	if s.Ended() {
		return nil
	}
	_, err = api.TerminateMicrovm(ctx, &lambdamicrovms.TerminateMicrovmInput{MicrovmIdentifier: aws.String(id)})
	if err != nil && !isNotFound(err) {
		return fmt.Errorf("terminate-microvm %s: %w", id, err)
	}
	return nil
}

// stopQuietly is Stop with its own deadline, for cleanup after ctx was cancelled.
func stopQuietly(api API, id string) {
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	_ = Stop(ctx, api, id)
}

// Token creates an auth token for port on MicroVM id, valid for minutes
// (clamped to 1..60). The token is a secret: callers must not log it.
func Token(ctx context.Context, api API, id string, port, minutes int) (string, error) {
	minutes = max(1, min(minutes, MaxTokenMinutes))
	out, err := api.CreateMicrovmAuthToken(ctx, &lambdamicrovms.CreateMicrovmAuthTokenInput{
		MicrovmIdentifier:   aws.String(id),
		ExpirationInMinutes: aws.Int32(int32(minutes)),
		AllowedPorts:        []types.PortSpecification{&types.PortSpecificationMemberPort{Value: int32(port)}},
	})
	if err != nil {
		return "", fmt.Errorf("create-microvm-auth-token: %w", err)
	}
	t := out.AuthToken[tokenHeader]
	if t == "" {
		return "", errors.New("create-microvm-auth-token: response has no " + tokenHeader)
	}
	return t, nil
}

// TokenMinutes is the token lifetime for a session ending at expires: the
// time left, rounded up, within 1..60 minutes.
func TokenMinutes(expires time.Time) int {
	m := int(math.Ceil(time.Until(expires).Minutes()))
	return max(1, min(m, MaxTokenMinutes))
}

// Host returns the endpoint host name without a scheme or trailing slash.
func Host(endpoint string) string {
	e := strings.TrimPrefix(strings.TrimPrefix(endpoint, "https://"), "wss://")
	return strings.TrimSuffix(e, "/")
}

// AgentURL is the WebSocket URL of the agent behind endpoint host.
func AgentURL(host string) string { return "wss://" + host + "/ws" }

func isNotFound(err error) bool {
	var nf *types.ResourceNotFoundException
	return errors.As(err, &nf)
}

func seconds(d time.Duration) int32 { return int32(d / time.Second) }

func clientToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
