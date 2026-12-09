//go:build linux

package capture

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	portalDest             = "org.freedesktop.portal.Desktop"
	portalObjectPath       = dbus.ObjectPath("/org/freedesktop/portal/desktop")
	portalScreenCastIface  = "org.freedesktop.portal.ScreenCast"
	portalRequestIface     = "org.freedesktop.portal.Request"
	portalSessionIface     = "org.freedesktop.portal.Session"
	portalSourceMonitor    = uint32(1)
	portalSourceWindow     = uint32(2)
	portalCursorEmbedded   = uint32(2)
	portalPersistUntilExit = uint32(2)
	portalStartTimeout     = 60 * time.Second
)

var (
	waylandToolsOnce sync.Once
	waylandToolsOK   bool
	waylandGstPath   string
)

// waylandPipeWireReady reports whether gst-launch-1.0 and the PipeWire + VP8 +
// IVF GStreamer plugins required for native Wayland capture are installed.
func waylandPipeWireReady() (string, bool) {
	waylandToolsOnce.Do(func() {
		gstLaunch, err := exec.LookPath("gst-launch-1.0")
		if err != nil {
			return
		}
		gstInspect, err := exec.LookPath("gst-inspect-1.0")
		if err != nil {
			return
		}
		for _, plugin := range []string{"pipewiresrc", "vp8enc", "avmux_ivf"} {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			checkErr := exec.CommandContext(ctx, gstInspect, plugin).Run()
			cancel()
			if checkErr != nil {
				return
			}
		}
		waylandGstPath = gstLaunch
		waylandToolsOK = true
	})
	return waylandGstPath, waylandToolsOK
}

// waylandPortalSession holds an active XDG Desktop Portal ScreenCast session
// and the PipeWire remote file descriptor returned by OpenPipeWireRemote.
type waylandPortalSession struct {
	conn          *dbus.Conn
	sessionHandle dbus.ObjectPath
	nodeID        uint32
	pwFile        *os.File
	restoreToken  string
}

// Close closes the D-Bus portal session (clearing the OS screen-sharing tray
// indicator) and releases the D-Bus connection.
func (s *waylandPortalSession) Close() {
	if s == nil {
		return
	}
	if s.pwFile != nil {
		_ = s.pwFile.Close()
		s.pwFile = nil
	}
	if s.conn != nil {
		if s.sessionHandle != "" {
			_ = s.conn.Object(portalDest, s.sessionHandle).Call(portalSessionIface+".Close", 0).Err
		}
		_ = s.conn.Close()
		s.conn = nil
	}
}

// openWaylandScreenCastPortal negotiates an XDG Desktop Portal ScreenCast
// session over the user's D-Bus session bus, returning the PipeWire node ID,
// open PipeWire remote FD, and an optional restore token so subsequent adaptive
// quality restarts skip the user picker dialog.
func openWaylandScreenCastPortal(ctx context.Context, restoreToken string) (*waylandPortalSession, error) {
	pCtx, cancel := context.WithTimeout(ctx, portalStartTimeout)
	defer cancel()

	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("connect session dbus: %w", err)
	}
	cleanupConn := true
	defer func() {
		if cleanupConn {
			_ = conn.Close()
		}
	}()

	names := conn.Names()
	if len(names) == 0 {
		return nil, errors.New("dbus session connection has no unique name")
	}
	sender := names[0]
	portalObj := conn.Object(portalDest, portalObjectPath)

	// 1. CreateSession
	createToken := randomPortalToken("cs")
	sessToken := randomPortalToken("sess")
	createReqPath := portalRequestPath(sender, createToken)
	createResults, err := callPortalStep(pCtx, conn, createReqPath, func() error {
		opts := map[string]dbus.Variant{
			"handle_token":         dbus.MakeVariant(createToken),
			"session_handle_token": dbus.MakeVariant(sessToken),
		}
		return portalObj.CallWithContext(pCtx, portalScreenCastIface+".CreateSession", 0, opts).Err
	})
	if err != nil {
		return nil, fmt.Errorf("portal CreateSession: %w", err)
	}
	sessionHandle, err := extractSessionHandle(createResults)
	if err != nil {
		return nil, err
	}

	// 2. SelectSources (Monitor | Window, embedded cursor, persist for adaptive restarts)
	selectToken := randomPortalToken("sel")
	selectReqPath := portalRequestPath(sender, selectToken)
	selectOpts := map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(selectToken),
		"types":        dbus.MakeVariant(portalSourceMonitor | portalSourceWindow),
		"multiple":     dbus.MakeVariant(false),
		"cursor_mode":  dbus.MakeVariant(portalCursorEmbedded),
		"persist_mode": dbus.MakeVariant(portalPersistUntilExit),
	}
	if strings.TrimSpace(restoreToken) != "" {
		selectOpts["restore_token"] = dbus.MakeVariant(strings.TrimSpace(restoreToken))
	}
	if _, err := callPortalStep(pCtx, conn, selectReqPath, func() error {
		return portalObj.CallWithContext(pCtx, portalScreenCastIface+".SelectSources", 0, sessionHandle, selectOpts).Err
	}); err != nil {
		_ = conn.Object(portalDest, sessionHandle).Call(portalSessionIface+".Close", 0)
		return nil, fmt.Errorf("portal SelectSources: %w", err)
	}

	// 3. Start (shows native Wayland picker unless restore_token succeeded silently)
	startToken := randomPortalToken("st")
	startReqPath := portalRequestPath(sender, startToken)
	startResults, err := callPortalStep(pCtx, conn, startReqPath, func() error {
		opts := map[string]dbus.Variant{
			"handle_token": dbus.MakeVariant(startToken),
		}
		return portalObj.CallWithContext(pCtx, portalScreenCastIface+".Start", 0, sessionHandle, "", opts).Err
	})
	if err != nil {
		_ = conn.Object(portalDest, sessionHandle).Call(portalSessionIface+".Close", 0)
		return nil, fmt.Errorf("portal Start: %w", err)
	}

	nodeID, newRestoreToken, err := extractPortalStream(startResults)
	if err != nil {
		_ = conn.Object(portalDest, sessionHandle).Call(portalSessionIface+".Close", 0)
		return nil, err
	}

	// 4. OpenPipeWireRemote -> receives UnixFD over SCM_RIGHTS
	var unixFD dbus.UnixFD
	if err := portalObj.CallWithContext(
		pCtx,
		portalScreenCastIface+".OpenPipeWireRemote",
		0,
		sessionHandle,
		map[string]dbus.Variant{},
	).Store(&unixFD); err != nil {
		_ = conn.Object(portalDest, sessionHandle).Call(portalSessionIface+".Close", 0)
		return nil, fmt.Errorf("portal OpenPipeWireRemote: %w", err)
	}

	pwFile := os.NewFile(uintptr(unixFD), "tailassist-pipewire-remote")
	if pwFile == nil {
		_ = conn.Object(portalDest, sessionHandle).Call(portalSessionIface+".Close", 0)
		return nil, errors.New("portal OpenPipeWireRemote returned invalid file descriptor")
	}

	cleanupConn = false
	return &waylandPortalSession{
		conn:          conn,
		sessionHandle: sessionHandle,
		nodeID:        nodeID,
		pwFile:        pwFile,
		restoreToken:  newRestoreToken,
	}, nil
}

func callPortalStep(
	ctx context.Context,
	conn *dbus.Conn,
	reqPath dbus.ObjectPath,
	invoke func() error,
) (map[string]dbus.Variant, error) {
	if err := conn.AddMatchSignal(
		dbus.WithMatchObjectPath(reqPath),
		dbus.WithMatchInterface(portalRequestIface),
		dbus.WithMatchMember("Response"),
	); err != nil {
		return nil, fmt.Errorf("add dbus match: %w", err)
	}
	defer func() {
		_ = conn.RemoveMatchSignal(
			dbus.WithMatchObjectPath(reqPath),
			dbus.WithMatchInterface(portalRequestIface),
			dbus.WithMatchMember("Response"),
		)
	}()

	sigCh := make(chan *dbus.Signal, 4)
	conn.Signal(sigCh)
	defer conn.RemoveSignal(sigCh)

	if err := invoke(); err != nil {
		return nil, err
	}

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case sig, ok := <-sigCh:
			if !ok {
				return nil, errors.New("dbus signal channel closed")
			}
			if sig.Path != reqPath || sig.Name != portalRequestIface+".Response" {
				continue
			}
			if len(sig.Body) < 2 {
				return nil, errors.New("malformed portal Response signal")
			}
			code, ok := sig.Body[0].(uint32)
			if !ok {
				return nil, errors.New("unexpected portal response code type")
			}
			if code == 1 {
				return nil, errors.New("screen share cancelled in Wayland portal")
			}
			if code != 0 {
				return nil, fmt.Errorf("Wayland portal request failed (code %d)", code)
			}
			results, ok := sig.Body[1].(map[string]dbus.Variant)
			if !ok {
				return map[string]dbus.Variant{}, nil
			}
			return results, nil
		}
	}
}

func portalRequestPath(sender, token string) dbus.ObjectPath {
	cleanSender := strings.TrimPrefix(strings.TrimSpace(sender), ":")
	cleanSender = strings.ReplaceAll(cleanSender, ".", "_")
	return dbus.ObjectPath(fmt.Sprintf("/org/freedesktop/portal/desktop/request/%s/%s", cleanSender, token))
}

func extractSessionHandle(results map[string]dbus.Variant) (dbus.ObjectPath, error) {
	v, ok := results["session_handle"]
	if !ok {
		return "", errors.New("portal CreateSession response missing session_handle")
	}
	switch s := v.Value().(type) {
	case string:
		if strings.TrimSpace(s) == "" {
			return "", errors.New("empty session_handle in portal CreateSession response")
		}
		return dbus.ObjectPath(s), nil
	case dbus.ObjectPath:
		if s == "" {
			return "", errors.New("empty session_handle in portal CreateSession response")
		}
		return s, nil
	default:
		return "", fmt.Errorf("unexpected session_handle type %T", v.Value())
	}
}

func extractPortalStream(results map[string]dbus.Variant) (nodeID uint32, restoreToken string, err error) {
	if tokVar, ok := results["restore_token"]; ok {
		if tok, ok := tokVar.Value().(string); ok {
			restoreToken = tok
		}
	}
	streamsVar, ok := results["streams"]
	if !ok {
		return 0, restoreToken, errors.New("portal Start response missing streams")
	}
	// XDG ScreenCast portal streams signature is a(ua{sv}) -> [][]interface{} in godbus.
	switch list := streamsVar.Value().(type) {
	case [][]any:
		if len(list) == 0 || len(list[0]) == 0 {
			return 0, restoreToken, errors.New("portal Start returned no streams")
		}
		id, ok := list[0][0].(uint32)
		if !ok || id == 0 {
			return 0, restoreToken, fmt.Errorf("invalid PipeWire node ID %v", list[0][0])
		}
		return id, restoreToken, nil
	default:
		return 0, restoreToken, fmt.Errorf("unexpected portal streams value type %T", streamsVar.Value())
	}
}

// buildWaylandGstArgs constructs the gst-launch-1.0 pipeline that reads a
// PipeWire screencast node (fd=3 passed via cmd.ExtraFiles), encodes realtime
// VP8 with bounded CPU/bitrate, muxes into IVF, and streams frames to stdout.
func buildWaylandGstArgs(nodeID uint32, pipewireFD int, fps, bitrateKbps int) []string {
	if fps <= 0 {
		fps = 30
	}
	if fps > 60 {
		fps = 60
	}
	if bitrateKbps <= 0 {
		bitrateKbps = 2500
	}
	targetBitrate := bitrateKbps * 1000
	keyframeDist := fps * 2

	return []string{
		"-q",
		"pipewiresrc",
		fmt.Sprintf("fd=%d", pipewireFD),
		fmt.Sprintf("path=%d", nodeID),
		"do-timestamp=true",
		"keepalive-time=1000",
		"!",
		"videoconvert",
		"!",
		"videoscale",
		"!",
		fmt.Sprintf("video/x-raw,max-framerate=%d/1", fps),
		"!",
		"vp8enc",
		"deadline=1",
		"cpu-used=12",
		"threads=2",
		"lag-in-frames=0",
		"error-resilient=1",
		fmt.Sprintf("target-bitrate=%d", targetBitrate),
		fmt.Sprintf("keyframe-max-dist=%d", keyframeDist),
		"!",
		"avmux_ivf",
		"!",
		"fdsink",
		"fd=1",
	}
}

var (
	waylandH264Once sync.Once
	waylandH264Enc  string
	waylandH264HW   bool
)

// waylandH264GstEncoder returns the best available GStreamer H.264 encoder
// plugin (preferring hardware VAAPI/NVENC, falling back to x264enc) along with
// whether it is GPU hardware-accelerated.
func waylandH264GstEncoder() (encoder string, hardware bool) {
	waylandH264Once.Do(func() {
		gstInspect, err := exec.LookPath("gst-inspect-1.0")
		if err != nil {
			return
		}
		candidates := []struct {
			name string
			hw   bool
		}{
			{"vah264enc", true},
			{"vaapih264enc", true},
			{"nvh264enc", true},
			{"x264enc", false},
		}
		for _, c := range candidates {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			ok := exec.CommandContext(ctx, gstInspect, c.name).Run() == nil
			cancel()
			if ok {
				waylandH264Enc = c.name
				waylandH264HW = c.hw
				return
			}
		}
	})
	return waylandH264Enc, waylandH264HW
}

// buildWaylandH264GstArgs constructs a low-latency Annex-B H.264 GStreamer
// pipeline from a PipeWire screencast node into stdout (fd=1).
func buildWaylandH264GstArgs(nodeID uint32, pipewireFD int, fps, bitrateKbps int, encName string) []string {
	if fps <= 0 {
		fps = 30
	}
	if fps > 60 {
		fps = 60
	}
	if bitrateKbps <= 0 {
		bitrateKbps = 2500
	}
	keyInt := fps * 2

	args := []string{
		"-q",
		"pipewiresrc",
		fmt.Sprintf("fd=%d", pipewireFD),
		fmt.Sprintf("path=%d", nodeID),
		"do-timestamp=true",
		"keepalive-time=1000",
		"!",
		"videoconvert",
		"!",
		"videoscale",
		"!",
		fmt.Sprintf("video/x-raw,max-framerate=%d/1", fps),
		"!",
	}
	switch encName {
	case "vah264enc", "vaapih264enc":
		args = append(args,
			encName,
			fmt.Sprintf("bitrate=%d", bitrateKbps),
			fmt.Sprintf("key-int-max=%d", keyInt),
		)
	case "nvh264enc":
		args = append(args,
			"nvh264enc",
			"preset=low-latency-hp",
			fmt.Sprintf("bitrate=%d", bitrateKbps),
			fmt.Sprintf("gop-size=%d", keyInt),
		)
	default:
		args = append(args,
			"x264enc",
			"tune=zerolatency",
			"speed-preset=ultrafast",
			fmt.Sprintf("bitrate=%d", bitrateKbps),
			fmt.Sprintf("key-int-max=%d", keyInt),
		)
	}
	args = append(args,
		"!",
		"video/x-h264,stream-format=byte-stream,profile=constrained-baseline",
		"!",
		"fdsink",
		"fd=1",
	)
	return args
}

func randomPortalToken(prefix string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "ta_" + prefix + "_" + strconv.FormatInt(time.Now().Unix(), 10) + "_" + hex.EncodeToString(b[:])
}
