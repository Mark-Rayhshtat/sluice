package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"sluice/cli/setup"
)

// cmdIAMPolicy prints the IAM identity policy for people who run sluice:
// "admin" (init, destroy) or "user" (up, down, status). The resource names
// come from the "init:" section of sluice.yaml. With -account and a region
// (flag or init.region) no AWS call is made; otherwise the account comes from
// the terminal's credentials.
func cmdIAMPolicy(args []string) error {
	fs := flag.NewFlagSet("iam-policy", flag.ContinueOnError)
	cfgPath := fs.String("config", "sluice.yaml", `config file with the "init:" section`)
	account := fs.String("account", "", "AWS account id (default: from the terminal's credentials)")
	region := fs.String("region", "", "AWS region (default: init.region, then the terminal's AWS configuration)")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: sluice iam-policy [-config sluice.yaml] [-account ID] [-region R] admin|user")
		fs.PrintDefaults()
	}
	// The kind may come before or after the flags.
	kind := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		kind, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if kind == "" && fs.NArg() > 0 {
		kind = fs.Arg(0)
	} else if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if kind != setup.PolicyAdmin && kind != setup.PolicyUser {
		fs.Usage()
		return fmt.Errorf(`give the policy kind: "admin" (init, destroy) or "user" (up, down, status)`)
	}

	cfg, err := setup.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	if *region == "" {
		*region = cfg.Region
	}
	partition := ""
	if *account == "" || *region == "" {
		ctx := context.Background()
		clients, r, err := setup.NewClients(ctx, *region, cfg.Profile)
		if err != nil {
			return err
		}
		*region = r
		if *account == "" {
			out, err := clients.STS.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
			if err != nil {
				return fmt.Errorf("aws credentials (or pass -account): %w", err)
			}
			*account = aws.ToString(out.Account)
			if parts := strings.Split(aws.ToString(out.Arn), ":"); len(parts) > 1 {
				partition = parts[1]
			}
		}
	}

	doc, err := setup.IAMPolicy(kind, setup.PolicyTarget{Partition: partition, Region: *region, Account: *account, Cfg: cfg})
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(append(doc, '\n'))
	return err
}
