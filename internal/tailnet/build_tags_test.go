package tailnet

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"tailscale.com/feature/buildfeatures"
	"tailscale.com/feature/featuretags"
)

// keptTailscaleFeatures enumerates the Tailscale subsystems TailConnect actively
// relies on across embedded tsnet, MagicDNS HTTPS/ACME, Guest Funnel, direct
// P2P NAT traversal, enterprise proxies, and Tailnet Lock. Everything else is
// stripped via scripts/ts-build-tags.txt to shrink release binaries.
//
// peerapiserver must stay: Tailscale's public Funnel ingress hands each guest
// connection to the node through its PeerAPI (POST /v0/ingress). Without it
// ListenFunnel still succeeds and the public DNS name still resolves, but every
// public connection is dropped during the TLS handshake.
var keptTailscaleFeatures = []featuretags.FeatureTag{
	"netstack",
	"udptransport",
	"nattraversal",
	"portmapper",
	"gro",
	"acme",
	"bakedroots",
	"serve",
	"peerapiserver",
	"ipnbus",
	"cachenetmap",
	"health",
	"useproxy",
	"dns",
	"tailnetlock",
	"oauthkey",
	"listenrawdisco",
}

func TestTailscaleBuildTagsInSync(t *testing.T) {
	for _, ft := range keptTailscaleFeatures {
		if _, ok := featuretags.Features[ft]; !ok {
			t.Fatalf("unknown feature tag %q in keptTailscaleFeatures", ft)
		}
	}
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("unable to locate test file path")
	}
	tagsPath := filepath.Join(filepath.Dir(thisFile), "..", "..", "scripts", "ts-build-tags.txt")
	raw, err := os.ReadFile(tagsPath)
	if err != nil {
		t.Fatalf("read %s: %v", tagsPath, err)
	}
	got := strings.TrimSpace(string(raw))
	wantTags := featuretags.MinTags(keptTailscaleFeatures...)
	sort.Strings(wantTags)
	want := strings.Join(wantTags, ",")
	if got != want {
		t.Fatalf("scripts/ts-build-tags.txt is out of sync with tailscale.com/feature/featuretags.\nRegenerate with:\n  go run tailscale.com/cmd/featuretags --min --tsnet --add=udptransport,nattraversal,portmapper,gro,acme,bakedroots,serve,peerapiserver,ipnbus,cachenetmap,health,useproxy,dns,tailnetlock,oauthkey,listenrawdisco > scripts/ts-build-tags.txt\ngot:  %s\nwant: %s", got, want)
	}
}

func TestRequiredTailscaleBuildFeaturesEnabled(t *testing.T) {
	required := []struct {
		name string
		ok   bool
	}{
		{"netstack", buildfeatures.HasNetstack},
		{"udptransport", buildfeatures.HasUDPTransport},
		{"nattraversal", buildfeatures.HasNATTraversal},
		{"acme", buildfeatures.HasACME},
		{"serve", buildfeatures.HasServe},
		{"peerapiserver (Funnel ingress)", buildfeatures.HasPeerAPIServer},
		{"ipnbus", buildfeatures.HasIPNBus},
		{"dns", buildfeatures.HasDNS},
		{"health", buildfeatures.HasHealth},
		{"useproxy", buildfeatures.HasUseProxy},
		{"tailnetlock", buildfeatures.HasTailnetLock},
	}
	for _, r := range required {
		if !r.ok {
			t.Errorf("required Tailscale build feature %q was omitted", r.name)
		}
	}
}
