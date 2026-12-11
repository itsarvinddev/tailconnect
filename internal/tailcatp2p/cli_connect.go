package tailcatp2p

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"
)

// RunConnectCLI parses arguments for `tailassist-agent connect <tc-address>`
// (or `tailassist-desktop --tailcat-connect <tc-address>`), opens the local
// loopback HTTP/WS + TURN proxy over Tailcat P2P WireGuard, and blocks until
// ctx is cancelled.
func RunConnectCLI(ctx context.Context, args []string, stdout, stderr io.Writer, openBrowser func(string)) error {
	// Support both `connect tc... --open` and `connect --open tc...`.
	var (
		flagArgs []string
		posArgs  []string
	)
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") {
			flagArgs = append(flagArgs, a)
			if !strings.Contains(a, "=") && (a == "--addr" || a == "-addr" || a == "--derp-map" || a == "-derp-map") && i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
			continue
		}
		posArgs = append(posArgs, a)
	}

	fs := flag.NewFlagSet("connect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listenAddr := fs.String("addr", "127.0.0.1:0", "local loopback HTTP listen address (e.g. 127.0.0.1:7445)")
	derpMap := fs.String("derp-map", "", "optional custom DERP map HTTP(S) URL")
	openFlag := fs.Bool("open", false, "open the local remote-host URL in the default browser")
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	posArgs = append(posArgs, fs.Args()...)
	if len(posArgs) != 1 || strings.TrimSpace(posArgs[0]) == "" {
		return errors.New("usage: tailassist-agent connect <tc-address> [--addr 127.0.0.1:0] [--derp-map <url>] [--open]")
	}

	target := strings.TrimSpace(posArgs[0])
	fmt.Fprintf(stdout, "Connecting to Tailcat host...\n")

	tunnel, err := Connect(ctx, ConnectOptions{
		TargetAddress: target,
		ListenAddr:    *listenAddr,
		DERPMapURL:    *derpMap,
	})
	if err != nil {
		return err
	}
	defer func() { _ = tunnel.Close() }()

	st := tunnel.Status()
	fmt.Fprintf(stdout, "Local URL:  %s\n", st.LocalURL)
	fmt.Fprintf(stdout, "TURN proxy: 127.0.0.1:%d (TCP over WireGuard)\n", st.TURNPort)
	if st.Relay != "" {
		fmt.Fprintf(stdout, "Path:       %s (%s)\n", st.Path, st.Relay)
	} else {
		fmt.Fprintf(stdout, "Path:       %s\n", st.Path)
	}
	if st.LatencyMs > 0 {
		fmt.Fprintf(stdout, "Latency:    %dms\n", st.LatencyMs)
	}
	fmt.Fprintln(stdout, "Press Ctrl+C to disconnect.")

	if *openFlag && openBrowser != nil {
		openBrowser(st.LocalURL)
	}

	// Report path upgrade (relay -> direct P2P UDP) once observed.
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		lastPath := st.Path
		lastEP := st.DirectAddr
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				cur := tunnel.Status()
				if cur.Path != lastPath || cur.DirectAddr != lastEP {
					lastPath = cur.Path
					lastEP = cur.DirectAddr
					if cur.Path == "direct" && cur.DirectAddr != "" {
						fmt.Fprintf(stdout, "Path:       direct P2P UDP (%s, %dms)\n", cur.DirectAddr, cur.LatencyMs)
					} else if cur.Relay != "" {
						fmt.Fprintf(stdout, "Path:       %s (%s, %dms)\n", cur.Path, cur.Relay, cur.LatencyMs)
					}
				}
			}
		}
	}()

	<-ctx.Done()
	return nil
}
