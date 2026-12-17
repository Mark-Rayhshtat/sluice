// Command sluice is the local side of Sluice. It runs a SOCKS5 listener on
// the laptop, checks each destination against sluice.yaml, and tunnels allowed
// destinations through a Lambda MicroVM running sluice-agent.
package main

import (
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"strings"

	"sluice/cli/agent"
	"sluice/cli/policy"
)

// forwards collects the -forward flags.
var forwards []forwardSpec

func main() {
	flag.Usage = usage
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch arg := os.Args[1]; {
	case arg == "help" || arg == "-h" || arg == "-help" || arg == "--help":
		flag.CommandLine.SetOutput(os.Stdout)
		usage()
		return
	case arg == "version" || arg == "-version" || arg == "--version":
		fmt.Println(versionString())
		return
	case !strings.HasPrefix(arg, "-"):
		if _, ok := commands[arg]; !ok {
			fmt.Fprintf(os.Stderr, "sluice: unknown command %q\n\n", arg)
			usage()
			os.Exit(2)
		}
	}
	if len(os.Args) > 1 {
		if cmd, ok := commands[os.Args[1]]; ok {
			err := cmd(os.Args[2:])
			if errors.Is(err, flag.ErrHelp) {
				return
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, "sluice:", err)
				os.Exit(1)
			}
			return
		}
	}

	var (
		configPath = flag.String("config", "sluice.yaml", "path to the allow list")
		listen     = flag.String("listen", "127.0.0.1:1080", "local proxy listen address (HTTP and SOCKS5 on one port)")
		agentURL   = flag.String("agent", "", "wss://<microvm-endpoint>/ws")
		agentPort  = flag.Int("agent-port", 8080, "port the agent listens on inside the MicroVM")
		printPay   = flag.Bool("print-payload", false, "print the run-microvm --run-hook-payload for sluice.yaml and exit")
		verbose    = flag.Bool("v", false, "also log every connection that goes direct (not in the allow list)")
	)
	flag.Func("forward", "LISTEN=HOST:PORT, a loopback TCP forward through the allow list (repeatable)", func(s string) error {
		spec, err := parseForward(s)
		if err != nil {
			return err
		}
		forwards = append(forwards, spec)
		return nil
	})
	flag.Parse()

	if *printPay {
		if err := printPayload(*configPath); err != nil {
			fmt.Fprintln(os.Stderr, "sluice:", err)
			os.Exit(1)
		}
		return
	}

	if err := run(*configPath, *listen, *agentURL, *agentPort, forwards, *verbose); err != nil {
		fmt.Fprintln(os.Stderr, "sluice:", err)
		os.Exit(1)
	}
}

// printPayload writes the session payload to stdout, for example:
//
//	aws lambda-microvms run-microvm ... --run-hook-payload "$(sluice -print-payload)"
func printPayload(configPath string) error {
	pol, err := policy.Load(configPath)
	if err != nil {
		return err
	}
	payload, err := pol.SessionPayload()
	if err != nil {
		return err
	}
	fmt.Println(payload)
	return nil
}

func run(configPath, listen, agentURL string, agentPort int, flagForwards []forwardSpec, verbose bool) error {
	pol, err := policy.Load(configPath)
	if err != nil {
		return err
	}
	if agentURL == "" {
		return fmt.Errorf(`-agent is required (or use "sluice up")`)
	}
	if u, err := url.Parse(agentURL); err != nil || u.Host == "" {
		return fmt.Errorf("-agent %q has no host; is $ENDPOINT empty?", agentURL)
	}
	// The token is read from the environment so it does not appear in ps output.
	token := os.Getenv("SLUICE_TOKEN")
	if token == "" {
		return fmt.Errorf("SLUICE_TOKEN is not set")
	}
	if err := checkListen(listen); err != nil {
		return err
	}
	p, err := listenProxy(listen, mergeForwards(pol, flagForwards))
	if err != nil {
		return err
	}
	p.logReady(pol)
	return p.serve(newGate(pol, &agent.Client{BaseURL: agentURL, Token: token, Port: agentPort}, verbose))
}

func usage() {
	fmt.Fprint(flag.CommandLine.Output(), `Usage:
  sluice init [-config sluice.yaml] [-yes] [-dry-run] [-rebuild-image] [-agent-src DIR]
        find or create the shared AWS resources from the "init:" section
        (asks before each creation) and write the "session:" section
  sluice destroy [-config sluice.yaml] [-yes] [-dry-run]
        delete the resources "sluice init" created (only those tagged
        managed-by=sluice; refuses while any MicroVM still uses the image)
  sluice iam-policy [-config sluice.yaml] [-account ID] [-region R] admin|user
        print the IAM policy for people who run init/destroy (admin) or
        up/down/status (user), with the names from the "init:" section
  sluice up [-config sluice.yaml] [-listen 127.0.0.1:1080] [-forward LISTEN=HOST:PORT]... [-v]
        start a MicroVM from the "session:" section, serve an HTTP and
        SOCKS5 proxy on one port (export HTTPS_PROXY=http://127.0.0.1:1080)
        and the forwards, and terminate it on Ctrl-C; allow-listed
        destinations use the tunnel, others go direct ("unlisted:")
  sluice down
        terminate the recorded session (also after a crash)
  sluice status
        show the recorded session and its MicroVM state
  sluice version
        print the version of this build (also sluice --version)
  sluice help
        show this help; "sluice <command> -h" shows the flags of a command
  sluice -agent wss://<endpoint>/ws [flags]
        proxy to a MicroVM started by hand (token in SLUICE_TOKEN)

Flags of the last form:
`)
	flag.PrintDefaults()
}
