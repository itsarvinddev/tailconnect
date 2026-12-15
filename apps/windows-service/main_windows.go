//go:build windows

// The optional service has no HTTP/Tailscale listener; all requests arrive over
// the authenticated local broker pipe after the administrator installs it.
package main

import (
	"fmt"
	"github.com/itsarvinddev/tailconnect/internal/input"
	"github.com/itsarvinddev/tailconnect/internal/windowsservice"
	"os"
	"strconv"
)

func main() {
	var err error
	if len(os.Args) == 4 && os.Args[1] == "--worker" {
		pid, parseErr := strconv.ParseUint(os.Args[3], 10, 32)
		if parseErr != nil {
			err = parseErr
		} else {
			err = windowsservice.RunWorker(input.NewNativeInjector(), os.Args[2], uint32(pid))
		}
	} else if len(os.Args) == 1 {
		err = windowsservice.RunService()
	} else {
		err = fmt.Errorf("unsupported service arguments")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
