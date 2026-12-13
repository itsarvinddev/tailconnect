package rtc

import (
	"bytes"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// Both variants use the same connected sender and a real SRTP receiver.
// Exactly one Opus silence packet is outstanding. The measured costs include
// all transport work, not just unmarshalling.
func BenchmarkAudioRelayRead(b *testing.B) {
	for _, mode := range []string{"ReadRTP", "reuse"} {
		b.Run(mode, func(b *testing.B) {
			m, viewers, cleanup := setupLoopbackH264Rig(b, 1, 0, time.Now())
			defer cleanup()
			track := make(chan *webrtc.TrackRemote, 1)
			viewers[0].pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
				if tr.Kind() == webrtc.RTPCodecTypeAudio {
					track <- tr
				}
			})
			peer := m.nativeSampleTargets()[0]
			silence := []byte{0xf8, 0xff, 0xfe}
			send := func() {
				if err := peer.WriteAudioSample(silence, 20*time.Millisecond); err != nil {
					b.Fatal(err)
				}
			}
			send()
			var remote *webrtc.TrackRemote
			select {
			case remote = <-track:
			case <-time.After(5 * time.Second):
				b.Fatal("audio track did not start")
			}
			if err := remote.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				b.Fatal(err)
			}
			if _, _, err := remote.ReadRTP(); err != nil {
				b.Fatal(err)
			}
			var reader audioRTPReader
			var n int
			b.ReportAllocs()
			for b.Loop() {
				if n%1024 == 0 {
					if err := remote.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
						b.Fatal(err)
					}
				}
				send()
				var pkt *rtp.Packet
				var err error
				if mode == "reuse" {
					pkt, err = reader.read(remote.Read)
				} else {
					pkt, _, err = remote.ReadRTP()
				}
				if err != nil || !bytes.Equal(pkt.Payload, silence) {
					b.Fatalf("audio read failed: %v", err)
				}
				stripForeignRTPExtensions(pkt)
				n++
			}
		})
	}
}

// One complete ramp per operation captures growth costs that a repeated
// constant-size frame would hide. Each iteration starts with a cold source.
func BenchmarkH264GrowingSlices(b *testing.B) {
	frame := buildSynthetic4KH264Frame(1, false, maxReusableH264)[:maxReusableH264]
	b.ReportAllocs()
	for b.Loop() {
		src := newVideoSource("h264")
		for size := 8192; size <= maxReusableH264; size += 1024 {
			_, w := src.packetize(frame[:size], time.Second/60)
			w.release()
		}
	}
}

func BenchmarkNativeMixedViewers(b *testing.B) {
	m := benchmarkNativeViewers(b, 4, "h264")
	for _, peer := range m.nativeSampleTargets()[1:] {
		peer.videoOut.Load().codec = "vp8"
	}
	frame := buildSynthetic4KH264Frame(1, true, 256<<10)
	b.ReportAllocs()
	for b.Loop() {
		m.BroadcastVideoFrame("h264", frame, time.Second/60, true)
		waitNativeWriters(m)
	}
}
