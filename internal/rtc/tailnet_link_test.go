package rtc

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media/samplebuilder"
)

// Optional two-machine check. Signaling goes over a trusted helper's stdio,
// media goes over tailnet-only ICE. Do not log SDP, credentials or addresses.
const linkFrameCount = 180

type linkResult struct {
	Frames          int
	Repairs         []uint16
	DelayedFeedback int32
	FirstNACKToRTX  time.Duration
	ICERTT          time.Duration
}

// The local integration test never selects a non-loopback interface. On
// separate hosts a missing tunnel must fail rather than broaden ICE policy.
func linkBindIP(t *testing.T, local bool) net.IP {
	t.Helper()
	if local {
		return net.IPv4(127, 0, 0, 1)
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal("cannot list interface addresses")
	}
	for _, addr := range addrs {
		if network, ok := addr.(*net.IPNet); ok && network.IP.To4() != nil && IsTailnetIP(network.IP) {
			return network.IP.To4()
		}
	}
	t.Fatal("impaired link test requires a local tailnet IPv4 address")
	return nil
}

func linkFrame(n int) []byte {
	size := 8 << 10
	if n%wanIDRInterval == 0 {
		size = 64 << 10
	}
	return buildSynthetic4KH264Frame(int64(n), n%wanIDRInterval == 0, size)
}

func linkGather(t *testing.T, pc *webrtc.PeerConnection, out io.Writer) {
	t.Helper()
	select {
	case <-webrtc.GatheringCompletePromise(pc):
	case <-time.After(10 * time.Second):
		t.Fatal("ICE gathering timed out")
	}
	if err := json.NewEncoder(out).Encode(pc.LocalDescription()); err != nil {
		t.Fatal(err)
	}
}

// Run this test alone without -test.v in the remote command. Only the
// offer and completion metrics are written to stdout before the test exits.
func TestTailnetLinkViewer(t *testing.T) {
	role := os.Getenv("TAILASSIST_LINK_VIEWER")
	if role != "1" && role != "loopback" {
		t.Skip("remote half of TestTailnetVideoLink")
	}
	in := json.NewDecoder(io.LimitReader(os.Stdin, 1<<20))
	var impaired bool
	if err := in.Decode(&impaired); err != nil {
		t.Fatal("missing link profile")
	}
	var pc *webrtc.PeerConnection
	var feedback *impairedMediaConn
	var err error
	if impaired {
		feedback = newImpairedConn(t, wanFeedbackDelay, wanFeedbackJitter, true, 0)
		pc = impairedPeer(t, linkBindIP(t, role == "loopback"), feedback)
	} else {
		if role == "loopback" {
			t.Fatal("local link test needs the loopback profile")
		}
		api, err := NewPionAPI(true)
		if err != nil {
			t.Fatal(err)
		}
		pc, err = api.NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			t.Fatal(err)
		}
		defer pc.Close()
	}
	tracks := make(chan *webrtc.TrackRemote, 1)
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if tr.Kind() == webrtc.RTPCodecTypeVideo {
			tracks <- tr
		}
	})
	for _, kind := range []webrtc.RTPCodecType{webrtc.RTPCodecTypeVideo, webrtc.RTPCodecTypeAudio} {
		if _, err = pc.AddTransceiverFromKind(kind, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = pc.CreateDataChannel(string(ChannelControl), nil); err != nil {
		t.Fatal(err)
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	linkGather(t, pc, os.Stdout)
	var answer webrtc.SessionDescription
	if err = in.Decode(&answer); err != nil {
		t.Fatal(err)
	}
	if err = pc.SetRemoteDescription(answer); err != nil {
		t.Fatal(err)
	}
	var track *webrtc.TrackRemote
	select {
	case track = <-tracks:
	case <-time.After(15 * time.Second):
		t.Fatal("no media received")
	}
	if err = track.SetReadDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	builder := samplebuilder.New(512, &codecs.H264Packet{}, 90000)
	var result linkResult
	for result.Frames < linkFrameCount {
		pkt, attrs, err := track.ReadRTP()
		if err != nil {
			t.Fatalf("read stopped after %d frames", result.Frames)
		}
		if attrs.Get(webrtc.AttributeRtxSsrc) != nil && !slices.Contains(result.Repairs, pkt.SequenceNumber) {
			result.Repairs = append(result.Repairs, pkt.SequenceNumber)
			// Use one local monotonic clock for both ends of this interval.
			// This includes the feedback path, sender processing and RTX trip.
			if feedback != nil && result.FirstNACKToRTX == 0 {
				select {
				case sent := <-feedback.firstNACK:
					result.FirstNACKToRTX = time.Since(sent)
				default:
				}
			}
		}
		builder.Push(pkt)
		for sample := builder.Pop(); sample != nil && result.Frames < linkFrameCount; sample = builder.Pop() {
			if !bytes.Equal(sample.Data, linkFrame(result.Frames)) {
				t.Fatalf("damaged or missing frame %d", result.Frames)
			}
			result.Frames++
		}
	}
	if feedback != nil {
		result.DelayedFeedback = feedback.sent.Load()
	}
	if pair, ok := pc.SCTP().Transport().ICETransport().GetSelectedCandidatePairStats(); ok {
		result.ICERTT = time.Duration(pair.CurrentRoundTripTime * float64(time.Second))
	}
	if err = json.NewEncoder(os.Stdout).Encode(result); err != nil {
		t.Fatal(err)
	}
}

// Set TAILASSIST_LINK_WAN=1 on the sender for the impaired link profile.
// Both machines run the same test revision. The viewer needs no extra flags.
func TestTailnetVideoLink(t *testing.T) {
	helper := os.Getenv("TAILASSIST_LINK_COMMAND")
	if helper == "" {
		t.Skip("set TAILASSIST_LINK_COMMAND to an executable that runs TestTailnetLinkViewer on a second machine")
	}
	runVideoLink(t, helper, os.Getenv("TAILASSIST_LINK_WAN") == "1")
}

// TAILASSIST_LINK_LOOPBACK=1 go test -race ./internal/rtc -run '^TestAsymmetricLinkLoopback$' -count=1 -v
func TestAsymmetricLinkLoopback(t *testing.T) {
	if os.Getenv("TAILASSIST_LINK_LOOPBACK") != "1" {
		t.Skip("opt-in two-process test")
	}
	runVideoLink(t, "", true)
}

func runVideoLink(t *testing.T, helper string, impaired bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	local := helper == ""
	var cmd *exec.Cmd
	kind := "tailnet-only ICE"
	if local {
		kind = "loopback-only ICE"
		// Windows can supply a bare executable name in argv[0]. Start the
		// same binary directly without searching the working directory.
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd = exec.CommandContext(ctx, exe, "-test.run=^TestTailnetLinkViewer$", "-test.timeout=45s")
		cmd.Env = append(os.Environ(), "TAILASSIST_LINK_VIEWER=loopback")
	} else {
		cmd = exec.CommandContext(ctx, helper)
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			_ = cmd.Wait()
		}
	}()
	if err = json.NewEncoder(input).Encode(impaired); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(io.LimitReader(output, 1<<20))
	var offer webrtc.SessionDescription
	if err = decoder.Decode(&offer); err != nil || offer.Type != webrtc.SDPTypeOffer {
		t.Fatal("remote helper did not provide an offer")
	}
	var m *Manager
	var host *webrtc.PeerConnection
	var media *impairedMediaConn
	const wantDrops = 2 * ((linkFrameCount + wanIDRInterval - 1) / wanIDRInterval)
	if impaired {
		media = newImpairedConn(t, wanMediaDelay, wanMediaJitter, false, wantDrops)
		host = impairedPeer(t, linkBindIP(t, local), media)
		m = impairedSender(t, host)
		if err = host.SetRemoteDescription(offer); err != nil {
			t.Fatal(err)
		}
		answer, err := host.CreateAnswer(nil)
		if err != nil {
			t.Fatal(err)
		}
		if err = host.SetLocalDescription(answer); err != nil {
			t.Fatal(err)
		}
	} else {
		const room, viewer = "link", "p_link"
		m = NewManager(ManagerConfig{})
		defer m.Close()
		m.SetRoomTailnetOnly(room, true)
		m.SetPreferredVideoCodec("h264")
		if _, err = m.HandleOffer(ctx, room, viewer, offer.SDP); err != nil {
			t.Fatal(err)
		}
		host = m.getPeer(room, viewer).pc
	}
	linkGather(t, host, input)
	_ = input.Close()
	deadline := time.Now().Add(12 * time.Second)
	for host.ConnectionState() != webrtc.PeerConnectionStateConnected {
		if time.Now().After(deadline) {
			t.Fatal("link ICE did not connect")
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	const interval = time.Second / 30
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for n := range linkFrameCount {
		<-tick.C
		m.BroadcastVideoFrame("h264", linkFrame(n), interval, n%wanIDRInterval == 0)
	}
	// A short frame flushes the final sample without injecting a fourth
	// burst into the next keyframe.
	<-tick.C
	m.BroadcastVideoFrame("h264", buildSynthetic4KH264Frame(linkFrameCount, false, 256), interval, false)
	waitNativeWriters(m)
	var result linkResult
	if err = decoder.Decode(&result); err != nil || result.Frames != linkFrameCount {
		t.Fatal("viewer failed to confirm all reconstructed frames")
	}
	if err = cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d byte-exact synthetic frames, 30 fps, %s, ICE RTT %s, %d distinct RTX repairs", result.Frames, kind, result.ICERTT, len(result.Repairs))
	if media != nil {
		if len(media.dropped) != wantDrops {
			t.Fatalf("dropped %d packets, want %d", len(media.dropped), wantDrops)
		}
		for range wantDrops {
			if seq := <-media.dropped; !slices.Contains(result.Repairs, seq) {
				t.Fatalf("missing RTX repair for dropped packet %d", seq)
			}
		}
		if result.DelayedFeedback == 0 || result.FirstNACKToRTX < wanFeedbackDelay-wanFeedbackJitter+wanMediaDelay-wanMediaJitter {
			t.Fatalf("missing delayed feedback or repair timing: feedback=%d repair=%s", result.DelayedFeedback, result.FirstNACKToRTX)
		}
		t.Logf("injected media delay %s ± %s, RTCP delay %s ± %s, %d delayed feedback datagrams, %d deliberate losses repaired, first NACK to RTX %s",
			wanMediaDelay, wanMediaJitter, wanFeedbackDelay, wanFeedbackJitter, result.DelayedFeedback, wantDrops, result.FirstNACKToRTX)
	}
}
