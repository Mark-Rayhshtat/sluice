package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"sluice/cli/setup"
)

// version is the CLI version, written to the sluice:version tag of the AWS
// resources init creates. Set it at build time:
//
//	go build -ldflags "-X main.version=v0.1.0" .
var version = "dev"

// cmdInit finds or creates the shared AWS resources for sessions and writes
// the "session:" section of sluice.yaml.
func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	cfgPath := fs.String("config", "sluice.yaml", `config file with the "init:" section; its "session:" section is updated`)
	yes := fs.Bool("yes", false, "create missing resources without asking")
	dryRun := fs.Bool("dry-run", false, "only look up resources and print what would be created; write nothing")
	rebuild := fs.Bool("rebuild-image", false, "publish a new image version even if the image exists")
	agentSrc := fs.String("agent-src", "", "build the image from this agent source directory instead of the embedded agent (development)")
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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	clients, region, err := setup.NewClients(ctx, cfg.Region, cfg.Profile)
	if err != nil {
		return err
	}

	r := &setup.Runner{
		Cfg:          cfg,
		C:            clients,
		Region:       region,
		Prompt:       setup.NewPrompter(os.Stdin, os.Stdout, *yes),
		Out:          os.Stdout,
		DryRun:       *dryRun,
		RebuildImage: *rebuild,
		Artifact:     setup.ArtifactSource(*agentSrc),
		Version:      version,
	}
	res, err := r.Run(ctx)
	if errors.Is(err, setup.ErrDeclined) {
		fmt.Println("stopped: nothing after that step was created; run sluice init again to continue")
	}
	if err != nil {
		return err
	}

	if *dryRun {
		fmt.Printf("dry run: nothing created; %s not changed\n", *cfgPath)
		return nil
	}
	vals := setup.SessionValues{
		Region:            res.Region,
		Profile:           cfg.Profile,
		Image:             res.ImageArn,
		ImageVersion:      res.ImageVersion,
		ExecutionRole:     res.ExecutionRoleArn,
		NetworkConnectors: []string{res.ConnectorArn},
	}
	changed, err := setup.UpdateSession(*cfgPath, vals)
	if err != nil {
		return fmt.Errorf("write session section: %w", err)
	}
	if changed {
		fmt.Printf("wrote the session section of %s (previous file: %s.bak)\n", *cfgPath, *cfgPath)
	} else {
		fmt.Printf("the session section of %s is up to date\n", *cfgPath)
	}
	fmt.Println("next: sluice up")
	return nil
}
