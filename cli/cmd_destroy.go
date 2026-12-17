package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"sluice/cli/session"
	"sluice/cli/setup"
)

// cmdDestroy deletes the shared AWS resources that "sluice init" created
// (only those tagged managed-by=sluice) and drops the "session:" keys that
// pointed at them.
func cmdDestroy(args []string) error {
	fs := flag.NewFlagSet("destroy", flag.ContinueOnError)
	cfgPath := fs.String("config", "sluice.yaml", `config file with the "init:" section; its "session:" keys of deleted resources are removed`)
	yes := fs.Bool("yes", false, "delete without asking")
	dryRun := fs.Bool("dry-run", false, "only look up resources and print what would be deleted; delete nothing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}

	cfg, err := setup.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}

	// This computer's own session first; MicroVMs of other users are
	// checked in AWS by Destroy.
	dir, err := session.Dir()
	if err != nil {
		return err
	}
	if st, err := session.LoadState(dir); err != nil {
		return err
	} else if st != nil && !*dryRun {
		return fmt.Errorf("session %s is recorded on this computer; run \"sluice down\" first", st.MicrovmID)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	clients, region, err := setup.NewClients(ctx, cfg.Region, cfg.Profile)
	if err != nil {
		return err
	}
	r := &setup.Runner{
		Cfg:     cfg,
		C:       clients,
		Region:  region,
		Prompt:  setup.NewPrompter(os.Stdin, os.Stdout, *yes),
		Out:     os.Stdout,
		DryRun:  *dryRun,
		Version: version,
	}
	res, err := r.Destroy(ctx)
	if errors.Is(err, setup.ErrDeclined) {
		fmt.Println("stopped: the resources after that step were not deleted; run sluice destroy again to continue")
	}
	// Forget what was deleted even when a later step failed.
	if !*dryRun && (res.ImageArn != "" || res.ExecutionRoleArn != "" || res.ConnectorArn != "") {
		changed, ferr := setup.ForgetSession(*cfgPath, res)
		if ferr != nil {
			fmt.Fprintf(os.Stderr, "sluice: update %s: %v\n", *cfgPath, ferr)
		} else if changed {
			fmt.Printf("removed the deleted resources from the session section of %s (previous file: %s.bak)\n", *cfgPath, *cfgPath)
		}
	}
	if err != nil {
		return err
	}
	if *dryRun {
		fmt.Println("dry run: nothing deleted")
		return nil
	}
	fmt.Printf("done: %d deleted, %d kept (not created by sluice)\n", res.Deleted, res.Kept)
	return nil
}
