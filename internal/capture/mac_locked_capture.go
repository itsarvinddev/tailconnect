package capture

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"time"
)

// lockedCaptureSeq orders locked_capture commands. The bridge drops a grant
// that arrives after a command with a higher number, so a grant delayed in
// transit can never reopen capture behind a later clear. It starts from the
// clock so that a restarted engine continues above its predecessor, and it
// stays below 2^53 so every JSON reader keeps it exact.
var lockedCaptureSeq atomic.Int64

func init() { lockedCaptureSeq.Store(time.Now().UnixMilli() << 10) }

// MaxMacLockedCaptureTTLMS bounds one locked_capture permission.
const MaxMacLockedCaptureTTLMS = 15000

// sendMacLockedCapture asks the native GUI capture bridge to treat the app's
// own locked console session as capturable for ttlMS (0 clears it). It uses
// the same one-line request, one-line reply, close shape as "keyframe".
func sendMacLockedCapture(ctx context.Context, socket string, ttlMS int) error {
	if socket == "" {
		return errors.New("native macOS capture bridge unavailable")
	}
	if ttlMS < 0 || ttlMS > MaxMacLockedCaptureTTLMS {
		return fmt.Errorf("locked capture ttl must be within 0..%d ms", MaxMacLockedCaptureTTLMS)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	conn, err := (&net.Dialer{Timeout: 400 * time.Millisecond}).DialContext(ctx, "unix", socket)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	req, _ := json.Marshal(struct {
		Kind  string `json:"kind"`
		TTLMS int    `json:"ttl_ms"`
		Seq   int64  `json:"seq"`
	}{"locked_capture", ttlMS, lockedCaptureSeq.Add(1)})
	if _, err = conn.Write(append(req, '\n')); err != nil {
		return err
	}
	line, err := bufio.NewReader(io.LimitReader(conn, 4096)).ReadBytes('\n')
	if err != nil {
		return err
	}
	var reply struct {
		OK bool `json:"ok"`
	}
	if json.Unmarshal(line, &reply) != nil || !reply.OK {
		return errors.New("native capture bridge refused locked capture")
	}
	return nil
}
