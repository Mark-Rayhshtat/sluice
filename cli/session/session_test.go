package session

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambdamicrovms"
	"github.com/aws/aws-sdk-go-v2/service/lambdamicrovms/types"
)

// fakeAPI stands in for the Lambda MicroVMs client.
type fakeAPI struct {
	mu         sync.Mutex
	runIn      *lambdamicrovms.RunMicrovmInput
	states     []types.MicrovmState // GetMicrovm answers in order; the last one repeats
	getCalls   int
	notFound   bool
	terminated int
	tokenIn    *lambdamicrovms.CreateMicrovmAuthTokenInput
	token      map[string]string
}

var testStart = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

func (f *fakeAPI) RunMicrovm(_ context.Context, in *lambdamicrovms.RunMicrovmInput, _ ...func(*lambdamicrovms.Options)) (*lambdamicrovms.RunMicrovmOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runIn = in
	return &lambdamicrovms.RunMicrovmOutput{
		MicrovmId: aws.String("microvm-test"),
		Endpoint:  aws.String("https://ep.example/"),
		StartedAt: &testStart,
		State:     types.MicrovmStatePending,
	}, nil
}

func (f *fakeAPI) GetMicrovm(_ context.Context, _ *lambdamicrovms.GetMicrovmInput, _ ...func(*lambdamicrovms.Options)) (*lambdamicrovms.GetMicrovmOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.notFound {
		return nil, &types.ResourceNotFoundException{Message: aws.String("gone")}
	}
	state := types.MicrovmStatePending
	if len(f.states) > 0 {
		state = f.states[min(f.getCalls, len(f.states)-1)]
	}
	if f.terminated > 0 {
		state = types.MicrovmStateTerminated
	}
	f.getCalls++
	return &lambdamicrovms.GetMicrovmOutput{State: state, Endpoint: aws.String("ep.example")}, nil
}

func (f *fakeAPI) TerminateMicrovm(_ context.Context, _ *lambdamicrovms.TerminateMicrovmInput, _ ...func(*lambdamicrovms.Options)) (*lambdamicrovms.TerminateMicrovmOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.terminated++
	return &lambdamicrovms.TerminateMicrovmOutput{}, nil
}

func (f *fakeAPI) CreateMicrovmAuthToken(_ context.Context, in *lambdamicrovms.CreateMicrovmAuthTokenInput, _ ...func(*lambdamicrovms.Options)) (*lambdamicrovms.CreateMicrovmAuthTokenOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokenIn = in
	return &lambdamicrovms.CreateMicrovmAuthTokenOutput{AuthToken: f.token}, nil
}

func fastPolling(t *testing.T, timeout time.Duration) {
	t.Helper()
	pi, st := PollInterval, StartTimeout
	PollInterval, StartTimeout = time.Millisecond, timeout
	t.Cleanup(func() { PollInterval, StartTimeout = pi, st })
}

func testConfig() Config {
	return Config{
		Region:            "us-east-1",
		Image:             "arn:aws:lambda:us-east-1:111122223333:microvm-image:sluice-agent",
		NetworkConnectors: []string{"arn:aws:lambda:us-east-1:111122223333:network-connector:nc-1"},
		AgentPort:         8080,
		MaxDuration:       30 * time.Minute,
		IdleSuspend:       5 * time.Minute,
		SuspendedTimeout:  10 * time.Minute,
	}
}

func TestStartSavesBeforeRunningAndWaits(t *testing.T) {
	fastPolling(t, time.Second)
	api := &fakeAPI{states: []types.MicrovmState{types.MicrovmStatePending, types.MicrovmStatePending, types.MicrovmStateRunning}}
	var saves []State
	getCallsAtFirstSave := -1
	save := func(s State) error {
		if getCallsAtFirstSave < 0 {
			getCallsAtFirstSave = api.getCalls
		}
		saves = append(saves, s)
		return nil
	}

	st, err := Start(context.Background(), api, testConfig(), `{"allow":[]}`, save)
	if err != nil {
		t.Fatal(err)
	}
	if getCallsAtFirstSave != 0 {
		t.Errorf("state saved after %d polls, want before the first poll", getCallsAtFirstSave)
	}
	if st.MicrovmID != "microvm-test" || st.Endpoint != "ep.example" || st.AgentPort != 8080 {
		t.Errorf("state = %+v", st)
	}
	if !st.ExpiresAt.Equal(testStart.Add(30 * time.Minute)) {
		t.Errorf("expires %s, want started + 30m", st.ExpiresAt)
	}
	if api.terminated != 0 {
		t.Errorf("terminated %d times, want 0", api.terminated)
	}

	in := api.runIn
	if aws.ToInt32(in.MaximumDurationInSeconds) != 1800 {
		t.Errorf("max duration %d", aws.ToInt32(in.MaximumDurationInSeconds))
	}
	ip := in.IdlePolicy
	if !aws.ToBool(ip.AutoResumeEnabled) || aws.ToInt32(ip.MaxIdleDurationSeconds) != 300 || aws.ToInt32(ip.SuspendedDurationSeconds) != 600 {
		t.Errorf("idle policy %+v", ip)
	}
	if aws.ToString(in.RunHookPayload) != `{"allow":[]}` {
		t.Errorf("payload %q", aws.ToString(in.RunHookPayload))
	}
	if len(in.EgressNetworkConnectors) != 1 {
		t.Errorf("connectors %v", in.EgressNetworkConnectors)
	}
	if in.ImageVersion != nil || in.ExecutionRoleArn != nil {
		t.Error("image version and execution role must be unset when not configured")
	}
	if aws.ToString(in.ClientToken) == "" {
		t.Error("client token is empty")
	}
}

func TestStartTerminatesWhenNotRunningInTime(t *testing.T) {
	fastPolling(t, 30*time.Millisecond)
	api := &fakeAPI{states: []types.MicrovmState{types.MicrovmStatePending}}
	st, err := Start(context.Background(), api, testConfig(), "{}", func(State) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "did not reach RUNNING") {
		t.Fatalf("err = %v", err)
	}
	if st.MicrovmID != "microvm-test" {
		t.Errorf("the caller needs the id to clear the record, got %q", st.MicrovmID)
	}
	if api.terminated != 1 {
		t.Errorf("terminated %d times, want 1", api.terminated)
	}
}

func TestStartTerminatesWhenCancelled(t *testing.T) {
	fastPolling(t, time.Second)
	api := &fakeAPI{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Ctrl-C during start
	if _, err := Start(ctx, api, testConfig(), "{}", func(State) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if api.terminated != 1 {
		t.Errorf("terminated %d times, want 1", api.terminated)
	}
}

func TestStartTerminatesWhenStateCannotBeSaved(t *testing.T) {
	fastPolling(t, time.Second)
	api := &fakeAPI{}
	st, err := Start(context.Background(), api, testConfig(), "{}", func(State) error { return errors.New("disk full") })
	if err == nil || st.MicrovmID != "" {
		t.Fatalf("st = %+v, err = %v", st, err)
	}
	if api.terminated != 1 {
		t.Errorf("terminated %d times, want 1", api.terminated)
	}
}

func TestStartFailsWhenMicrovmTerminates(t *testing.T) {
	fastPolling(t, time.Second)
	api := &fakeAPI{states: []types.MicrovmState{types.MicrovmStatePending, types.MicrovmStateTerminated}}
	_, err := Start(context.Background(), api, testConfig(), "{}", func(State) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "TERMINATED") {
		t.Fatalf("err = %v", err)
	}
}

func TestStopIsSafeToRepeat(t *testing.T) {
	ctx := context.Background()

	gone := &fakeAPI{notFound: true}
	if err := Stop(ctx, gone, "microvm-test"); err != nil || gone.terminated != 0 {
		t.Errorf("not found: err %v, terminated %d", err, gone.terminated)
	}

	ended := &fakeAPI{states: []types.MicrovmState{types.MicrovmStateTerminated}}
	if err := Stop(ctx, ended, "microvm-test"); err != nil || ended.terminated != 0 {
		t.Errorf("terminated: err %v, terminate calls %d", err, ended.terminated)
	}

	running := &fakeAPI{states: []types.MicrovmState{types.MicrovmStateSuspended}}
	if err := Stop(ctx, running, "microvm-test"); err != nil || running.terminated != 1 {
		t.Errorf("suspended: err %v, terminate calls %d", err, running.terminated)
	}
	if err := Stop(ctx, running, "microvm-test"); err != nil || running.terminated != 1 {
		t.Errorf("second stop: err %v, terminate calls %d", err, running.terminated)
	}
}

func TestToken(t *testing.T) {
	ctx := context.Background()
	api := &fakeAPI{token: map[string]string{"X-aws-proxy-auth": "secret"}}

	tok, err := Token(ctx, api, "microvm-test", 8080, 120)
	if err != nil || tok != "secret" {
		t.Fatalf("tok %q, err %v", tok, err)
	}
	if aws.ToInt32(api.tokenIn.ExpirationInMinutes) != 60 {
		t.Errorf("minutes %d, want clamped to 60", aws.ToInt32(api.tokenIn.ExpirationInMinutes))
	}
	port, ok := api.tokenIn.AllowedPorts[0].(*types.PortSpecificationMemberPort)
	if !ok || port.Value != 8080 {
		t.Errorf("allowed ports %#v", api.tokenIn.AllowedPorts)
	}

	if _, err := Token(ctx, api, "microvm-test", 8080, 0); err != nil || aws.ToInt32(api.tokenIn.ExpirationInMinutes) != 1 {
		t.Errorf("minutes 0 must become 1, err %v", err)
	}

	empty := &fakeAPI{token: map[string]string{}}
	if _, err := Token(ctx, empty, "microvm-test", 8080, 10); err == nil {
		t.Error("want an error when the response has no token")
	}
}

func TestTokenMinutes(t *testing.T) {
	if m := TokenMinutes(time.Now().Add(10*time.Minute + 30*time.Second)); m != 11 {
		t.Errorf("10m30s left: got %d, want 11", m)
	}
	if m := TokenMinutes(time.Now().Add(5 * time.Hour)); m != 60 {
		t.Errorf("5h left: got %d, want 60", m)
	}
	if m := TokenMinutes(time.Now().Add(-time.Minute)); m != 1 {
		t.Errorf("past: got %d, want 1", m)
	}
}

func TestHostAndAgentURL(t *testing.T) {
	for _, in := range []string{"ep.example", "https://ep.example", "https://ep.example/", "wss://ep.example"} {
		if h := Host(in); h != "ep.example" {
			t.Errorf("Host(%q) = %q", in, h)
		}
	}
	if u := AgentURL("ep.example"); u != "wss://ep.example/ws" {
		t.Errorf("AgentURL = %q", u)
	}
}
