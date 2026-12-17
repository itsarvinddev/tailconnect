package faststream

import (
	"encoding/binary"
	"math"
	"net"
	"os"
	"sort"
	"sync"
	"testing"
	"time"
)

type delayedPacket struct {
	deliverAt time.Time
	data      []byte
}

// impairedUDPConn simulates a realistic FIFO WAN link with constant one-way
// propagation delay and periodic packet drops (1 in dropEvery packets), keeping
// wire order intact so zero spurious reordering artifacts occur.
type impairedUDPConn struct {
	net.Conn
	oneWay    time.Duration
	dropEvery int
	queue     chan delayedPacket
	done      chan struct{}
	closeOnce sync.Once
	mu        sync.Mutex
	sent      int
	dropped   int
}

func newImpairedUDPConn(inner net.Conn, oneWay time.Duration, dropEvery int) *impairedUDPConn {
	c := &impairedUDPConn{
		Conn:      inner,
		oneWay:    oneWay,
		dropEvery: dropEvery,
		queue:     make(chan delayedPacket, 4096),
		done:      make(chan struct{}),
	}
	go c.pump()
	return c
}

func (c *impairedUDPConn) pump() {
	defer close(c.done)
	for pkt := range c.queue {
		if wait := time.Until(pkt.deliverAt); wait > 0 {
			time.Sleep(wait)
		}
		_, _ = c.Conn.Write(pkt.data)
	}
}

func (c *impairedUDPConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	c.sent++
	n := c.sent
	drop := c.dropEvery > 0 && n%c.dropEvery == 0
	if drop {
		c.dropped++
	}
	c.mu.Unlock()
	if drop {
		return len(b), nil
	}
	cp := append([]byte(nil), b...)
	c.queue <- delayedPacket{deliverAt: time.Now().Add(c.oneWay), data: cp}
	return len(b), nil
}

func (c *impairedUDPConn) Close() error {
	c.closeOnce.Do(func() {
		close(c.queue)
		<-c.done
	})
	return c.Conn.Close()
}

func percentileMs(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil((p/100.0)*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

// runRealFastStreamWAN measures live FastStream Direct UDP + Adaptive RS FEC
// end-to-end frame latencies across real OS UDP sockets with FIFO WAN delay + loss.
func runRealFastStreamWAN(t *testing.T, lossPct float64, rtt time.Duration, frames, frameBytes int) (p50, p95, p99, maxMs float64, recovered, delivered int) {
	t.Helper()
	oneWay := rtt / 2
	dropEvery := 0
	if lossPct > 0 {
		dropEvery = int(math.Round(100.0 / lossPct))
	}

	cRaw, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cRaw.Close() }()

	sDial, err := net.DialUDP("udp", nil, cRaw.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}

	imp := newImpairedUDPConn(sDial, oneWay, dropEvery)
	sentAt := make([]time.Time, frames)
	var latMu sync.Mutex
	var lats []float64
	done := make(chan struct{}, frames)

	viewer, err := NewPeer(cRaw, Config{
		SessionToken: 0xFACE1234,
		MinParity:    2,
		OnVideoFrame: func(f ReceivedVideoFrame) {
			idx := int(binary.BigEndian.Uint16(f.Data[:2]))
			if idx >= 0 && idx < frames {
				ms := float64(f.ReceivedAt.Sub(sentAt[idx]).Microseconds()) / 1000.0
				latMu.Lock()
				lats = append(lats, ms)
				if f.RecoveredByFEC {
					recovered++
				}
				latMu.Unlock()
			}
			done <- struct{}{}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = viewer.Close() }()

	host, err := NewPeer(imp, Config{
		SessionToken: 0xFACE1234,
		MinParity:    2,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = host.Close() }()
	if lossPct > 0 {
		host.FEC().ObserveLoss(lossPct / 100.0)
	}

	payload := make([]byte, frameBytes)
	for i := range payload {
		payload[i] = byte(i * 13)
	}
	for i := 0; i < frames; i++ {
		binary.BigEndian.PutUint16(payload[:2], uint16(i))
		sentAt[i] = time.Now()
		_ = host.SendVideoFrame(CodecH264, payload, i%30 == 0, false, false, 0)
		time.Sleep(16667 * time.Microsecond)
	}
	deadline := time.After(2 * time.Second)
	for delivered < frames {
		select {
		case <-done:
			delivered++
		case <-deadline:
			goto out
		}
	}
out:
	latMu.Lock()
	sort.Float64s(lats)
	p50 = percentileMs(lats, 50)
	p95 = percentileMs(lats, 95)
	p99 = percentileMs(lats, 99)
	if len(lats) > 0 {
		maxMs = lats[len(lats)-1]
	}
	latMu.Unlock()
	return
}

// runRealRetransmitWAN measures real FIFO-wire frame latency when lost shards
// are recovered via 1-RTT NACK/ARQ (or ordered TCP-style HOL blocking) over
// the exact same 30ms RTT and packet-loss rate.
func runRealRetransmitWAN(t *testing.T, lossPct float64, rtt time.Duration, frames, frameBytes int, orderedHOL bool) (p50, p95, p99, maxMs float64, retransmits int) {
	t.Helper()
	oneWay := rtt / 2
	dropEvery := 0
	if lossPct > 0 {
		dropEvery = int(math.Round(100.0 / lossPct))
	}
	shards := (frameBytes + DefaultMaxShardPayload - 1) / DefaultMaxShardPayload

	type wireItem struct {
		deliverAt time.Time
		frame     int
		shard     int
		retry     bool
	}
	fwdWire := make(chan wireItem, 4096)
	retxWire := make(chan wireItem, 1024)
	recvCh := make(chan wireItem, 4096)
	nackWire := make(chan wireItem, 1024)

	// Single-goroutine FIFO propagation wires (forward, reverse NACK, retransmit).
	stop := make(chan struct{})
	pumpWire := func(in <-chan wireItem, out chan<- wireItem) {
		for {
			select {
			case <-stop:
				return
			case item := <-in:
				if wait := time.Until(item.deliverAt); wait > 0 {
					time.Sleep(wait)
				}
				select {
				case out <- item:
				case <-stop:
					return
				}
			}
		}
	}
	go pumpWire(fwdWire, recvCh)
	go pumpWire(retxWire, recvCh)
	go func() {
		for {
			select {
			case <-stop:
				return
			case req := <-nackWire:
				if wait := time.Until(req.deliverAt); wait > 0 {
					time.Sleep(wait)
				}
				req.deliverAt = time.Now().Add(oneWay)
				req.retry = true
				select {
				case retxWire <- req:
				case <-stop:
					return
				}
			}
		}
	}()

	sentAt := make([]time.Time, frames)
	var lats []float64
	var latMu sync.Mutex
	done := make(chan struct{}, frames)

	go func() {
		counts := make([]int, frames)
		readyAt := make([]time.Time, frames)
		nacked := make([]bool, frames)
		nextOrdered := 0
		for {
			select {
			case <-stop:
				return
			case pkt := <-recvCh:
				counts[pkt.frame]++
				if !pkt.retry && pkt.shard == shards-1 && counts[pkt.frame] < shards && !nacked[pkt.frame] {
					nacked[pkt.frame] = true
					retransmits++
					missing := shards - counts[pkt.frame]
					for m := 0; m < missing; m++ {
						nackWire <- wireItem{deliverAt: time.Now().Add(oneWay), frame: pkt.frame, shard: m}
					}
				}
				if counts[pkt.frame] == shards && readyAt[pkt.frame].IsZero() {
					now := time.Now()
					readyAt[pkt.frame] = now
					if !orderedHOL {
						ms := float64(now.Sub(sentAt[pkt.frame]).Microseconds()) / 1000.0
						latMu.Lock()
						lats = append(lats, ms)
						latMu.Unlock()
						done <- struct{}{}
					} else {
						for nextOrdered < frames && !readyAt[nextOrdered].IsZero() {
							ms := float64(now.Sub(sentAt[nextOrdered]).Microseconds()) / 1000.0
							latMu.Lock()
							lats = append(lats, ms)
							latMu.Unlock()
							done <- struct{}{}
							nextOrdered++
						}
					}
				}
			}
		}
	}()

	pktSeq := 0
	for i := 0; i < frames; i++ {
		sentAt[i] = time.Now()
		for s := 0; s < shards; s++ {
			pktSeq++
			if dropEvery > 0 && pktSeq%dropEvery == 0 && s < shards-1 {
				continue
			}
			fwdWire <- wireItem{deliverAt: time.Now().Add(oneWay), frame: i, shard: s}
		}
		time.Sleep(16667 * time.Microsecond)
	}

	deadline := time.After(3 * time.Second)
	for delivered := 0; delivered < frames; delivered++ {
		select {
		case <-done:
		case <-deadline:
			goto doneLabel
		}
	}
doneLabel:
	close(stop)
	latMu.Lock()
	sort.Float64s(lats)
	p50 = percentileMs(lats, 50)
	p95 = percentileMs(lats, 95)
	p99 = percentileMs(lats, 99)
	if len(lats) > 0 {
		maxMs = lats[len(lats)-1]
	}
	latMu.Unlock()
	return
}

// TestWANLossLatencyComparison measures real end-to-end 60fps frame delivery
// latencies over a simulated FIFO 30ms RTT WAN link with 0%, 2%, and 5% packet loss.
// Gated behind TAILASSIST_WAN_BENCH=1 so normal `go test ./...` stays fast.
func TestWANLossLatencyComparison(t *testing.T) {
	if os.Getenv("TAILASSIST_WAN_BENCH") != "1" {
		t.Skip("set TAILASSIST_WAN_BENCH=1 to run 30ms RTT WAN packet-loss comparison")
	}
	const frames = 120 // 2 seconds @ 60 fps
	const frameBytes = 12 * 1024
	const rtt = 30 * time.Millisecond

	for _, loss := range []float64{0, 2.0, 5.0} {
		fs50, fs95, fs99, fsMax, rec, del := runRealFastStreamWAN(t, loss, rtt, frames, frameBytes)
		nack50, nack95, nack99, nackMax, nackRetx := runRealRetransmitWAN(t, loss, rtt, frames, frameBytes, false)
		tcp50, tcp95, tcp99, tcpMax, tcpRetx := runRealRetransmitWAN(t, loss, rtt, frames, frameBytes, true)

		t.Logf("=== WAN 30ms RTT | %.1f%% Packet Loss | 12 KiB @ 60fps (%d frames) ===", loss, frames)
		t.Logf("  FastStream Direct UDP + RS FEC: delivered=%d/%d (FEC=%d) | p50=%.2fms | p95=%.2fms | p99=%.2fms | max=%.2fms",
			del, frames, rec, fs50, fs95, fs99, fsMax)
		t.Logf("  NACK/ARQ Retransmit (1-RTT):    retx=%d | p50=%.2fms | p95=%.2fms | p99=%.2fms | max=%.2fms",
			nackRetx, nack50, nack95, nack99, nackMax)
		t.Logf("  Ordered TCP / TURN-over-TCP:    retx=%d | p50=%.2fms | p95=%.2fms | p99=%.2fms | max=%.2fms",
			tcpRetx, tcp50, tcp95, tcp99, tcpMax)
	}
}
