package rtc

import (
	"bytes"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
)

// Use the same sequence and clock origin to catch gaps when moving between
// the reusable FU-A path and Pion (including rollover and separate SPS/PPS).
func TestH264NativeMatchesPion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		seq := rtp.NewFixedSequencer(65530)
		source := &videoSource{packetizer: videoPacketizerWithSequencer("h264", seq), seq: seq}
		ref := rtp.NewPacketizer(videoMTU, 106, 0, &codecs.H264Payloader{}, rtp.NewFixedSequencer(65530), 90000)
		var at time.Time
		var offset uint32
		first := true
		compare := func(data []byte, reusable bool) {
			t.Helper()
			got, w := source.packetize(data, time.Second/60)
			defer w.release()
			want := packetizeVideo(ref, &at, data, time.Second/60)
			if (w != nil) != reusable || len(got) != len(want) {
				t.Fatalf("length=%d packets=%d want=%d reusable=%v", len(data), len(got), len(want), w != nil)
			}
			for i, pkt := range got {
				if first {
					offset = pkt.Timestamp - want[i].Timestamp
					first = false
				}
				want[i].Timestamp += offset
				if !reflect.DeepEqual(pkt, want[i]) {
					t.Fatalf("length=%d different RTP packet %d, seq %d want %d", len(data), i, pkt.SequenceNumber, want[i].SequenceNumber)
				}
			}
			time.Sleep(17 * time.Millisecond)
		}
		compare(buildSynthetic4KH264Frame(2, true, 256<<10), true)
		compare(buildSynthetic4KH264Frame(3, false, 12<<10), true)
		compare([]byte{0, 0, 1, 0x67, 3, 4}, false)
		compare([]byte{0, 0, 1, 0x68, 1, 2}, false)
		nal := func(n int) []byte { return append([]byte{0, 0, 1, 0x65}, bytes.Repeat([]byte{0x32}, n)...) }
		for _, n := range []int{h264PayloadMTU - 2, h264PayloadMTU - 1, h264PayloadMTU, 2 * (h264PayloadMTU - 2), 2*(h264PayloadMTU-2) + 1, 32 << 10, maxReusableH264 - 4, maxReusableH264} {
			compare(nal(n), n >= h264PayloadMTU && n+4 <= maxReusableH264)
		}
		compare(append([]byte{0, 0, 0, 1, 9, 240}, nal(1700)...), true)
		compare(append(nal(4096), nal(5000)...), false)
		compare([]byte{0, 0, 1, 0, 0, 0, 1, 0x65, 2, 0, 0, 1}, false)
		compare(append([]byte{0, 0, 1, 0x67}, bytes.Repeat([]byte{0x32}, 1<<15)...), false)
		compare([]byte{0x68, 1, 2}, false)
		compare(nal(4096), true)
		compare(nal(4096)[3:], false)
		compare(append([]byte{0, 0, 1, 6, 5, 0, 0, 3, 1}, nal(4096)...), true)
	})
}

func TestH264NativeOwnsSplitParameters(t *testing.T) {
	for _, size := range []int{0, 12 << 10, maxReusableH264 + 1} {
		for _, first := range []byte{0x67, 0x68} {
			source := newVideoSource("h264")
			header := []byte{0, 0, 0, 1, first, 12, 34}
			if size > 0 {
				header = append(header, 0, 0, 1, 0x65)
				header = append(header, bytes.Repeat([]byte{0x55}, size)...)
			}
			_, w := source.packetize(header, time.Second/30)
			w.release()
			clear(header)
			second := byte(0x67 + 0x68 - first)
			frame := []byte{0, 0, 1, second, 42, 79, 0, 0, 0, 1, 0x41, 0x80}
			packets, w := source.packetize(frame, time.Second/30)
			w.release()
			if len(packets) != 2 || packets[0].Payload[0] != 0x78 || !bytes.Contains(packets[0].Payload, []byte{first, 12, 34}) {
				t.Fatalf("lost parameter %x from %d-byte frame when input was reused", first, size)
			}
		}
	}
}

func TestH264WorkspaceWaitsForAllWriters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(ManagerConfig{})
		slow := videoSink{firstWriteDelay: time.Second}
		var fast videoSink
		viewers := []*PionPeerSession{fast.peer(t, "h264", 1, 100), slow.peer(t, "h264", 2, 102)}
		m.nativeTargets.Store(&viewers)
		frame := buildSynthetic4KH264Frame(1, true, 5000)
		m.BroadcastVideoFrame("h264", frame, time.Second/60, true)
		clear(frame)
		synctest.Wait()
		w := &m.nativeVideo["h264"].workspace
		n := len(fast.packets)
		if !w.busy.Load() || w.users.Load() != 1 || n < 3 {
			t.Fatal("slow writer lost ownership")
		}
		m.BroadcastVideoFrame("h264", buildSynthetic4KH264Frame(2, false, 5000), time.Second/60, false)
		synctest.Wait()
		if len(fast.packets) <= n || w.users.Load() != 1 {
			t.Fatal("fallback blocked or reused an in-flight workspace")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if len(fast.packets) != len(slow.packets) || w.busy.Load() || w.users.Load() != 0 || !bytes.Equal(w.data, make([]byte, len(w.data))) {
			t.Fatal("workspace did not drain and clear")
		}
		for i := range fast.packets {
			a, b := fast.packets[i], slow.packets[i]
			if !bytes.Equal(a.Payload, b.Payload) || a.SequenceNumber != b.SequenceNumber {
				t.Fatalf("slow viewer frame mutated at %d", i)
			}
		}
	})
}

func TestH264WorkspaceDiscardPaths(t *testing.T) {
	for _, kind := range []string{"teardown", "overflow", "switch", "new key", "suffix"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sink := videoSink{firstWriteDelay: time.Second}
				q := sink.peer(t, "h264", 1, 101).videoOut.Load()
				q.push(nativeTestFrame(1, true, 1))
				synctest.Wait()
				data := buildSynthetic4KH264Frame(1, false, 6000)
				frame, w := newVideoSource("h264").packetize(data, time.Second/60)
				if w == nil {
					t.Fatal("no workspace")
				}
				q.push(videoBatch{frame: frame, workspace: w, bytes: len(data)})
				w.release()
				if !w.busy.Load() {
					t.Fatal("queue lost reference")
				}
				switch kind {
				case "teardown":
					q.close()
				case "switch":
					q.push(videoBatch{packet: &rtp.Packet{Payload: []byte{1}}})
				default:
					q.push(nativeTestFrame(3, kind == "suffix", 1))
					q.push(nativeTestFrame(4, false, 1))
					q.push(nativeTestFrame(5, kind == "new key", 1))
				}
				if w.busy.Load() || w.users.Load() != 0 {
					t.Fatal("discarded frame retained")
				}
				q.close()
				time.Sleep(time.Second)
				synctest.Wait()
				if w.users.Load() != 0 {
					t.Fatal("workspace released twice")
				}
			})
		})
	}
}

// Exercise Annex B separators, empty NALs, split parameter sets, and Pion
// fallback on multi-slice input. Flush retained headers in a second call.
func FuzzH264Payloader(f *testing.F) {
	f.Add(buildSynthetic4KH264Frame(1, true, 2048))
	f.Add([]byte{0, 0, 1, 0x67, 0, 0, 0, 1, 0x68})
	f.Add([]byte{0, 0, 1, 0, 0, 0, 1})
	f.Add([]byte{0x68, 1, 2})
	f.Fuzz(func(t *testing.T, input []byte) {
		var got h264Payloader
		var ref codecs.H264Payloader
		for _, data := range [][]byte{input, {0, 0, 1, 0x67, 42, 0, 0, 1, 0x41, 23}, {0, 0, 1, 0x68, 43, 0, 0, 1, 0x41, 24}} {
			want := ref.Payload(h264PayloadMTU, data)
			if result := got.Payload(h264PayloadMTU, data); !reflect.DeepEqual(result, want) {
				t.Fatalf("packetization differs from Pion (%d vs %d packets)", len(result), len(want))
			}
		}
	})
}
