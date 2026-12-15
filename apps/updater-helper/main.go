// tailassist-updater is a non-elevating, detached helper for a verified update.
// It requires a digest-bound private plan and an inherited parent lifetime pipe.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/updater"
)

func main() {
	flags := flag.NewFlagSet("tailassist-updater", flag.ContinueOnError)
	plan := flags.String("plan", "", "private update plan")
	digest := flags.String("sha256", "", "expected plan SHA-256")
	if err := flags.Parse(os.Args[1:]); err != nil || flags.NArg() != 0 {
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := updater.RunHelper(ctx, *plan, *digest, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
