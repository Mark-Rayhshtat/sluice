// Command agentpack writes the sluice-agent code artifact. It is run by
// go:generate in package setup:
//
//	go run ../agentpack/cmd -src ../../agent -out agent.zip
package main

import (
	"flag"
	"fmt"
	"os"

	"sluice/cli/agentpack"
)

func main() {
	src := flag.String("src", "", "agent source directory")
	out := flag.String("out", "", "zip file to write")
	flag.Parse()
	if *src == "" || *out == "" {
		fmt.Fprintln(os.Stderr, "usage: agentpack -src <agent dir> -out <zip>")
		os.Exit(2)
	}
	data, err := agentpack.Pack(*src)
	if err == nil {
		err = os.WriteFile(*out, data, 0o644)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "agentpack:", err)
		os.Exit(1)
	}
	fmt.Printf("agentpack: wrote %s (%d bytes)\n", *out, len(data))
}
