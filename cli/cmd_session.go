package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"sluice/cli/agent"
	"sluice/cli/policy"
	"sluice/cli/session"
)

// commands are the subcommands. Without one, sluice runs the manual proxy
// mode (-agent and SLUICE_TOKEN).
var commands = map[string]func([]string) error{
	"up":         cmdUp,
	"down":       cmdDown,
	"status":     cmdStatus,
	"init":       cmdInit,
	"destroy":    cmdDestroy,
	"iam-policy": cmdIAMPolicy,
}

const (
	tokenRefreshEvery = 45 * time.Minute // tokens last at most 60 minutes
	healthEvery       = 30 * time.Second
	expiryWarning     = 5 * time.Minute
	cleanupTimeout    = 30 * time.Second
)

// cmdUp starts a MicroVM, serves SOCKS5 and the forwards through it, and
// terminates it on Ctrl-C, at the session's maximum duration, or when the
// MicroVM ends on its own.
func cmdUp(args []string) error {
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	configPath := fs.String("config", "sluice.yaml", "path to sluice.yaml")
	listen := fs.String("listen", "127.0.0.1:1080", "local proxy listen address (HTTP and SOCKS5 on one port)")
	verbose := fs.Bool("v", false, "also log every connection that goes direct (not in the allow list)")
	var flagForwards []forwardSpec
	fs.Func("forward", "extra LISTEN=HOST:PORT forward, besides those in sluice.yaml (repeatable)", func(s string) error {
		spec, err := parseForward(s)
		if err == nil {
			flagForwards = append(flagForwards, spec)
		}
		return err
	})
	if err := fs.Parse(args); err != nil {
		return err
	}

	pol, err := policy.Load(*configPath)
	if err != nil {
		return err
	}
	cfg, err := session.LoadConfig(*configPath)
	if err != nil {
		return err
	}
	payload, err := pol.SessionPayload()
	if err != nil {
		return err
	}
	if err := checkListen(*listen); err != nil {
		return err
	}
	dir, err := session.Dir()
	if err != nil {
		return err
	}

	// From here a signal cancels ctx: during start it aborts the wait (and the
	// MicroVM is terminated), later it ends the session.
	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	if err := refuseIfRunning(ctx, dir); err != nil {
		return err
	}

	// Bind the local ports before paying for a MicroVM.
	p, err := listenProxy(*listen, mergeForwards(pol, flagForwards))
	if err != nil {
		return err
	}
	defer p.close()

	api, err := session.NewAPI(ctx, cfg.Region, cfg.Profile)
	if err != nil {
		return err
	}

	log.Printf("starting microvm: image %s, max duration %s", cfg.Image, cfg.MaxDuration)
	t0 := time.Now()
	st, err := session.Start(ctx, api, cfg, payload, func(s session.State) error {
		return session.SaveState(dir, s)
	})
	if st.MicrovmID != "" {
		defer endSession(api, dir, st.MicrovmID, p)
	}
	if err != nil {
		return err
	}
	log.Printf("microvm %s RUNNING after %s", st.MicrovmID, time.Since(t0).Round(100*time.Millisecond))

	token, err := session.Token(ctx, api, st.MicrovmID, st.AgentPort, session.TokenMinutes(st.ExpiresAt))
	if err != nil {
		return err
	}
	client := &agent.Client{BaseURL: session.AgentURL(st.Endpoint), Token: token, Port: st.AgentPort}

	serveErr := make(chan error, 1)
	go func() { serveErr <- p.serve(newGate(pol, client, *verbose)) }()
	p.logReady(pol)
	log.Printf("ready: export HTTPS_PROXY=http://%s (socks5://%s works too); the session ends at %s; Ctrl-C ends it now",
		*listen, *listen, st.ExpiresAt.Local().Format("15:04:05"))

	return supervise(ctx, api, dir, st, client, serveErr)
}

// supervise waits for the end of the session and renews the auth token.
func supervise(ctx context.Context, api session.API, dir string, st session.State, client *agent.Client, serveErr <-chan error) error {
	var warn <-chan time.Time
	if d := time.Until(st.ExpiresAt.Add(-expiryWarning)); d > 0 {
		warn = time.After(d)
	}
	end := time.After(time.Until(st.ExpiresAt))
	refresh := time.NewTicker(tokenRefreshEvery)
	defer refresh.Stop()
	health := time.NewTicker(healthEvery)
	defer health.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Printf("signal received, ending the session")
			return nil

		case err := <-serveErr:
			if err == nil {
				return nil
			}
			return fmt.Errorf("proxy stopped: %w", err)

		case <-warn:
			log.Printf("warning: the session ends in %s, at %s", expiryWarning, st.ExpiresAt.Local().Format("15:04:05"))

		case <-end:
			log.Printf("the session reached its maximum duration")
			return nil

		case <-refresh.C:
			tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			tok, err := session.Token(tctx, api, st.MicrovmID, st.AgentPort, session.TokenMinutes(st.ExpiresAt))
			cancel()
			if err != nil {
				log.Printf("token renewal failed: %v", err)
				continue
			}
			client.SetToken(tok)
			log.Printf("auth token renewed")

		case <-health.C:
			// "sluice down" in another terminal removes the record.
			if rec, err := session.LoadState(dir); err == nil && (rec == nil || rec.MicrovmID != st.MicrovmID) {
				log.Printf("the session record was removed (sluice down?), exiting")
				return nil
			}
			hctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			s, err := session.Describe(hctx, api, st.MicrovmID)
			cancel()
			if err != nil {
				log.Printf("health check: %v", err)
				continue
			}
			if s.Ended() {
				log.Printf("microvm %s is %s %s, exiting", st.MicrovmID, s.State, s.Reason)
				return nil
			}
		}
	}
}

// endSession closes the listeners, terminates the MicroVM and removes the
// record. If termination fails the record stays, for "sluice down".
func endSession(api session.API, dir, id string, p *proxy) {
	p.close()
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	if err := session.Stop(ctx, api, id); err != nil {
		log.Printf("could not terminate %s: %v; run \"sluice down\"", id, err)
		return
	}
	if err := session.RemoveStateIf(dir, id); err != nil {
		log.Printf("remove state: %v", err)
	}
	log.Printf("microvm %s terminated", id)
}

// refuseIfRunning stops "sluice up" while a recorded session still runs, and
// clears the record of one that has ended.
func refuseIfRunning(ctx context.Context, dir string) error {
	rec, err := session.LoadState(dir)
	if err != nil || rec == nil {
		return err
	}
	api, err := session.NewAPI(ctx, rec.Region, rec.Profile)
	if err != nil {
		return err
	}
	s, err := session.Describe(ctx, api, rec.MicrovmID)
	if err != nil {
		return fmt.Errorf("previous session %s: %w", rec.MicrovmID, err)
	}
	if s.Ended() {
		log.Printf("clearing the record of ended session %s", rec.MicrovmID)
		return session.RemoveStateIf(dir, rec.MicrovmID)
	}
	return fmt.Errorf("session %s is still %s (%s); run \"sluice down\" first", rec.MicrovmID, s.State, ownerText(rec.PID))
}

// cmdDown terminates the recorded session, also when "sluice up" crashed.
func cmdDown(args []string) error {
	fs := flag.NewFlagSet("down", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir, err := session.Dir()
	if err != nil {
		return err
	}
	rec, err := session.LoadState(dir)
	if err != nil {
		return err
	}
	if rec == nil {
		fmt.Println("no session")
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	api, err := session.NewAPI(ctx, rec.Region, rec.Profile)
	if err != nil {
		return err
	}
	if err := session.Stop(ctx, api, rec.MicrovmID); err != nil {
		return err
	}
	if err := session.RemoveStateIf(dir, rec.MicrovmID); err != nil {
		return err
	}
	fmt.Printf("terminated %s\n", rec.MicrovmID)
	if processAlive(rec.PID) {
		fmt.Printf("sluice up (pid %d) will notice within %s and exit\n", rec.PID, healthEvery)
	}
	return nil
}

// cmdStatus prints the recorded session and what AWS says about it.
func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir, err := session.Dir()
	if err != nil {
		return err
	}
	rec, err := session.LoadState(dir)
	if err != nil {
		return err
	}
	if rec == nil {
		fmt.Println("no session")
		return nil
	}
	fmt.Printf("session    %s\n", rec.MicrovmID)
	fmt.Printf("region     %s\n", rec.Region)
	fmt.Printf("endpoint   %s\n", rec.Endpoint)
	fmt.Printf("started    %s\n", rec.StartedAt.Local().Format(time.DateTime))
	if left := time.Until(rec.ExpiresAt).Round(time.Second); left > 0 {
		fmt.Printf("ends       %s (in %s)\n", rec.ExpiresAt.Local().Format(time.DateTime), left)
	} else {
		fmt.Printf("ends       %s (passed)\n", rec.ExpiresAt.Local().Format(time.DateTime))
	}
	fmt.Printf("sluice up  %s\n", ownerText(rec.PID))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	api, err := session.NewAPI(ctx, rec.Region, rec.Profile)
	if err != nil {
		return err
	}
	s, err := session.Describe(ctx, api, rec.MicrovmID)
	if err != nil {
		return err
	}
	state := s.State
	if s.Reason != "" {
		state += " (" + s.Reason + ")"
	}
	fmt.Printf("microvm    %s\n", state)
	switch {
	case s.Ended():
		fmt.Println(`the MicroVM has ended; "sluice down" clears the record`)
	case !processAlive(rec.PID):
		fmt.Println(`warning: sluice up is not running but the MicroVM is; run "sluice down"`)
	}
	return nil
}

func ownerText(pid int) string {
	if processAlive(pid) {
		return fmt.Sprintf("pid %d running", pid)
	}
	return fmt.Sprintf("pid %d not running", pid)
}

// processAlive reports whether pid exists (signal 0 checks without sending).
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}
