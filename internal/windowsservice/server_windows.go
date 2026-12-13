//go:build windows

package windowsservice

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/tailscale/go-winio"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

type serviceHandler struct{}

func RunService() error { return svc.Run(ServiceName, serviceHandler{}) }
func (serviceHandler) Execute(_ []string, in <-chan svc.ChangeRequest, out chan<- svc.Status) (bool, uint32) {
	out <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	ready := make(chan struct{})
	go func() { done <- serve(ctx, ready) }()
	select {
	case <-ready:
	case err := <-done:
		if err != nil {
			return false, 1
		}
		return false, 0
	}
	out <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case err := <-done:
			if err != nil {
				return false, 1
			}
			return false, 0
		case r := <-in:
			switch r.Cmd {
			case svc.Interrogate:
				out <- r.CurrentStatus
			case svc.Stop, svc.Shutdown:
				out <- svc.Status{State: svc.StopPending}
				cancel()
				if <-done != nil {
					return false, 1
				}
				return false, 0
			}
		}
	}
}

type broker struct {
	config   config
	lease    lease
	workerMu sync.Mutex
	worker   *workerProcess
}

func serve(ctx context.Context, ready chan<- struct{}) error {
	cfg, e := readConfig()
	if e != nil {
		return e
	}
	if e = requireSystem(); e != nil {
		return e
	}
	if e = enablePrivilege("SeTcbPrivilege"); e != nil {
		return e
	}
	// Deny network logons explicitly; only SYSTEM and the installing account can connect.
	// Omit FILE_CREATE_PIPE_INSTANCE (0x0004) from OwnerSID so clients cannot instantiate the pipe.
	listener, e := winio.ListenPipe(PipeName, &winio.PipeConfig{SecurityDescriptor: brokerPipeSDDL(cfg.OwnerSID), InputBufferSize: MaxMessage, OutputBufferSize: MaxMessage})
	if e != nil {
		return e
	}
	defer listener.Close()
	close(ready)
	b := &broker{config: cfg}
	defer b.stopWorker()
	go func() { <-ctx.Done(); listener.Close() }()
	tickDone := make(chan struct{})
	defer close(tickDone)
	go func() {
		t := time.NewTicker(100 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-tickDone:
				return
			case <-t.C:
				if b.lease.expire(time.Now()) {
					b.stopWorkerIfLeaseInactive()
				}
			}
		}
	}()
	slots := make(chan struct{}, 4)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		conn, e := listener.Accept()
		if e != nil {
			if ctx.Err() != nil {
				return nil
			}
			return e
		}
		select {
		case slots <- struct{}{}:
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-slots }()
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(2 * time.Second))
				b.handle(conn)
			}()
		default:
			conn.Close()
		}
	}
}
func requireSystem() error {
	u, e := windows.GetCurrentProcessToken().GetTokenUser()
	if e != nil {
		return e
	}
	if u.User.Sid.String() != "S-1-5-18" {
		return errors.New("remote unlock worker requires LocalSystem")
	}
	return nil
}
func (b *broker) peer(conn net.Conn) (pid, session uint32, birth uint64, trusted bool, err error) {
	pid, err = pipePID(conn, false)
	if err != nil {
		return
	}
	var path string
	var tok windows.Token
	path, tok, birth, err = imagePath(pid)
	if err != nil {
		return
	}
	defer tok.Close()
	u, e := tok.GetTokenUser()
	if e != nil {
		err = e
		return
	}
	if u.User.Sid.String() != b.config.OwnerSID {
		err = errors.New("untrusted owner")
		return
	}
	session, err = sessionOf(tok)
	if err != nil {
		return
	}
	if session == 0 || session != windows.WTSGetActiveConsoleSessionId() {
		err = errors.New("host must be in the active console session")
		return
	}
	// Also verify the console still belongs to the installing owner after a user switch.
	var active windows.Token
	if e = windows.WTSQueryUserToken(session, &active); e != nil {
		err = e
		return
	}
	defer active.Close()
	au, e := active.GetTokenUser()
	if e != nil {
		err = e
		return
	}
	if au.User.Sid.String() != b.config.OwnerSID {
		err = errors.New("active console owner changed")
		return
	}
	for p, want := range b.config.Clients {
		if strings.EqualFold(path, p) {
			h, e := fileHash(path)
			if e != nil {
				err = e
				return
			}
			trusted = strings.EqualFold(h, want)
			break
		}
	}
	return
}
func (b *broker) handle(conn net.Conn) {
	pid, session, birth, trusted, e := b.peer(conn)
	if e != nil {
		writeMessage(conn, response{Error: e.Error()})
		return
	}
	var r request
	if e = readMessage(conn, &r); e != nil {
		return
	}
	if e = r.validate(); e != nil {
		writeMessage(conn, response{Error: e.Error()})
		return
	}
	if r.Command == "status" {
		hint := "Remote unlock installed; enable control to open a short service lease."
		if !trusted {
			hint = "Restart TailAssist from its protected Program Files installation to enable remote unlock."
		}
		var clientPath string
		for p := range b.config.Clients {
			if strings.HasSuffix(strings.ToLower(p), "tailassist-desktop.exe") {
				clientPath = p
			}
		}
		writeMessage(conn, response{Status: &Status{Installed: true, Ready: trusted, Active: b.lease.valid(pid, session, time.Now(), birth), Hint: hint, ServicePath: b.config.ServicePath, ClientPath: clientPath}})
		return
	}
	if !trusted {
		writeMessage(conn, response{Error: "this executable is not an administrator-approved host; restart the protected installation"})
		return
	}
	if r.Command == "grant" {
		b.workerMu.Lock()
		var epoch uint64
		epoch, e = b.lease.grant(pid, session, time.Now(), r.Mode, birth)
		if e == nil {
			// A worker that failed to start or to release its input must not
			// stay under an active lease.
			if e = b.prepareWorkerLocked(session, epoch, r.Mode); e != nil {
				b.lease.revoke(pid, birth)
			}
		}
		b.workerMu.Unlock()
		writeResult(conn, e)
		return
	}
	if r.Command == "revoke" {
		if b.lease.revoke(pid, birth) {
			b.stopWorkerIfLeaseInactive()
		}
		writeResult(conn, nil)
		return
	}
	mode, _, ok := b.lease.heldMode(pid, session, time.Now(), birth)
	if !ok {
		writeResult(conn, ErrLease)
		return
	}
	if e = leaseAllows(mode, r); e != nil {
		writeResult(conn, e)
		return
	}
	if r.Command == "sas" {
		writeResult(conn, b.sendSAS(pid, session, birth))
		return
	}
	p, f, e := b.workerCall(pid, session, birth, r)
	if e != nil {
		writeResult(conn, e)
		return
	}
	if e = writeMessage(conn, p); e != nil {
		return
	}
	if len(f.Pixels) > 0 {
		_, _ = conn.Write(f.Pixels)
	}
}
func writeResult(w io.Writer, e error) {
	p := response{}
	if e != nil {
		p.Error = e.Error()
	}
	writeMessage(w, p)
}

type workerProcess struct {
	process *os.Process
	in      io.WriteCloser
	out     io.ReadCloser
	session uint32
	owner   inputOwner
}

func enablePrivilege(name string) error {
	var tok windows.Token
	if e := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &tok); e != nil {
		return e
	}
	defer tok.Close()
	var luid windows.LUID
	if e := windows.LookupPrivilegeValue(nil, windows.StringToUTF16Ptr(name), &luid); e != nil {
		return e
	}
	p := windows.Tokenprivileges{PrivilegeCount: 1}
	p.Privileges[0] = windows.LUIDAndAttributes{Luid: luid, Attributes: windows.SE_PRIVILEGE_ENABLED}
	return windows.AdjustTokenPrivileges(tok, false, &p, 0, nil, nil)
}

// prepareWorkerLocked gives lease epoch a worker in session that holds no
// input from an earlier lease, nor more than mode allows. A reused worker
// whose release fails is stopped: closing its input makes it release
// everything on exit.
func (b *broker) prepareWorkerLocked(session uint32, epoch uint64, mode string) error {
	if w := b.worker; w != nil && w.session == session {
		owner, e := reuseWorker(w.owner, epoch, mode, b.releaseWorkerInputLocked)
		if e != nil {
			b.stopWorkerLocked()
			return e
		}
		w.owner = owner
		return nil
	}
	return b.ensureWorkerLocked(session, inputOwner{epoch: epoch, mode: mode})
}

// ensureWorkerLocked starts a fresh worker in session for owner, replacing
// any worker in another session.
func (b *broker) ensureWorkerLocked(session uint32, owner inputOwner) error {
	if b.worker != nil {
		b.stopWorkerLocked()
	}
	if e := enablePrivilege("SeTcbPrivilege"); e != nil {
		return e
	}
	var source windows.Token
	if e := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY, &source); e != nil {
		return e
	}
	defer source.Close()
	var token windows.Token
	if e := windows.DuplicateTokenEx(source, windows.TOKEN_ALL_ACCESS, nil, windows.SecurityImpersonation, windows.TokenPrimary, &token); e != nil {
		return e
	}
	defer token.Close()
	if e := windows.SetTokenInformation(token, windows.TokenSessionId, (*byte)(unsafe.Pointer(&session)), 4); e != nil {
		return e
	}
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	w, e := startInteractiveWorker(exe, token, session)
	if e != nil {
		return e
	}
	w.owner = owner
	b.worker = w
	return nil
}

var sasDLL = windows.NewLazySystemDLL("sas.dll")
var procSendSAS = sasDLL.NewProc("SendSAS")

// sendSAS asks Winlogon for the secure attention sequence. SendSAS needs
// LocalSystem and the SoftwareSASGeneration policy to allow services, which
// the installer sets with the administrator's consent. It returns no status,
// so callers confirm the effect from the input desktop.
func (b *broker) sendSAS(pid, session uint32, birth uint64) error {
	b.workerMu.Lock()
	defer b.workerMu.Unlock()
	mode, _, ok := b.lease.heldMode(pid, session, time.Now(), birth)
	if !ok {
		return ErrLease
	}
	if mode != ModeFull {
		return ErrFullLease
	}
	if session != windows.WTSGetActiveConsoleSessionId() {
		return errors.New("host must be in the active console session")
	}
	if e := procSendSAS.Find(); e != nil {
		return errors.New("secure attention sequence unavailable on this Windows edition")
	}
	// Keys held by the worker would combine with the sequence.
	if b.worker != nil {
		_ = b.releaseWorkerInputLocked()
	}
	procSendSAS.Call(0)
	return nil
}

// releaseWorkerInputLocked releases everything the worker holds down.
func (b *broker) releaseWorkerInputLocked() error {
	if b.worker == nil {
		return nil
	}
	_, _, e := b.workerExchangeLocked(request{Command: "release"})
	return e
}

func (b *broker) workerCall(pid, session uint32, birth uint64, r request) (response, Frame, error) {
	b.workerMu.Lock()
	defer b.workerMu.Unlock()
	mode, epoch, ok := b.lease.heldMode(pid, session, time.Now(), birth)
	if !ok {
		return response{}, Frame{}, ErrLease
	}
	// The lease may have been downgraded since the caller checked it.
	if e := leaseAllows(mode, r); e != nil {
		return response{}, Frame{}, e
	}
	if e := b.prepareWorkerLocked(session, epoch, mode); e != nil {
		return response{}, Frame{}, e
	}
	return b.workerExchangeLocked(r)
}

func (b *broker) workerExchangeLocked(r request) (response, Frame, error) {
	w := b.worker
	if w == nil {
		return response{}, Frame{}, errors.New("secure desktop worker unavailable")
	}
	// A wedged desktop/API must not block lease revocation or the SCM indefinitely.
	type result struct {
		p response
		f Frame
		e error
	}
	done := make(chan result, 1)
	go func() {
		e := writeMessage(w.in, r)
		if e != nil {
			done <- result{e: e}
			return
		}
		p, f, e := readResponse(w.out)
		done <- result{p, f, e}
	}()
	select {
	case v := <-done:
		if v.e != nil {
			var appErr remoteError
			if !errors.As(v.e, &appErr) {
				b.stopWorkerLocked()
			}
		}
		return v.p, v.f, v.e
	case <-time.After(1500 * time.Millisecond):
		b.stopWorkerLocked()
		return response{}, Frame{}, errors.New("secure desktop worker timed out")
	}
}
func (b *broker) stopWorker() { b.workerMu.Lock(); defer b.workerMu.Unlock(); b.stopWorkerLocked() }
func (b *broker) stopWorkerIfLeaseInactive() {
	b.workerMu.Lock()
	defer b.workerMu.Unlock()
	if !b.lease.active(time.Now()) {
		b.stopWorkerLocked()
	}
}
func (b *broker) stopWorkerLocked() {
	w := b.worker
	if w == nil {
		return
	}
	b.worker = nil
	// EOF makes the worker release all held inputs on its input desktop before exiting.
	w.in.Close()
	done := make(chan struct{})
	go func() { w.process.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		w.process.Kill()
		<-done
	}
	w.out.Close()
}

// CreateProcessAsUser receives an explicit interactive window station/desktop.
// exec.Cmd does not expose lpDesktop and would inherit the Session 0 station.
func startInteractiveWorker(exe string, token windows.Token, session uint32) (*workerProcess, error) {
	var nonce [32]byte
	if _, e := rand.Read(nonce[:]); e != nil {
		return nil, e
	}
	pipe := workerPipePrefix + hex.EncodeToString(nonce[:])
	listener, e := winio.ListenPipe(pipe, &winio.PipeConfig{SecurityDescriptor: "O:SYD:P(D;;GA;;;NU)(A;;GA;;;SY)", InputBufferSize: MaxMessage, OutputBufferSize: MaxMessage})
	if e != nil {
		return nil, e
	}
	defer listener.Close()
	startup := windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfo{})), Desktop: windows.StringToUTF16Ptr(`winsta0\default`), Flags: windows.STARTF_USESHOWWINDOW, ShowWindow: windows.SW_HIDE}
	var info windows.ProcessInformation
	command := windows.StringToUTF16Ptr(windows.ComposeCommandLine([]string{exe, "--worker", pipe, strconv.Itoa(os.Getpid())}))
	directory := windows.StringToUTF16Ptr(filepath.Dir(exe))
	// Cross-session handle inheritance is explicitly unsupported by Windows.
	if e = windows.CreateProcessAsUser(token, windows.StringToUTF16Ptr(exe), command, nil, nil, false, windows.CREATE_NO_WINDOW, nil, directory, &startup, &info); e != nil {
		return nil, fmt.Errorf("start interactive worker: %w", e)
	}
	windows.CloseHandle(info.Thread)
	defer windows.CloseHandle(info.Process)
	process, e := os.FindProcess(int(info.ProcessId))
	if e != nil {
		windows.TerminateProcess(info.Process, 1)
		return nil, e
	}
	ready := false
	defer func() {
		if !ready {
			process.Kill()
			process.Wait()
		}
	}()
	type accepted struct {
		conn net.Conn
		err  error
	}
	done := make(chan accepted, 1)
	go func() { c, e := listener.Accept(); done <- accepted{c, e} }()
	var conn net.Conn
	select {
	case a := <-done:
		conn, e = a.conn, a.err
	case <-time.After(1500 * time.Millisecond):
		listener.Close()
		a := <-done
		if a.conn != nil {
			a.conn.Close()
		}
		return nil, errors.New("interactive worker did not connect")
	}
	if e != nil {
		return nil, e
	}
	pid, e := pipePID(conn, false)
	if e != nil || pid != info.ProcessId {
		conn.Close()
		return nil, errors.New("untrusted interactive worker PID")
	}
	path, t, _, e := imagePath(pid)
	if e != nil {
		conn.Close()
		return nil, e
	}
	defer t.Close()
	u, e := t.GetTokenUser()
	actualSession, se := sessionOf(t)
	if e != nil || se != nil || u.User.Sid.String() != "S-1-5-18" || actualSession != session || !strings.EqualFold(path, exe) {
		conn.Close()
		return nil, errors.New("untrusted interactive worker identity")
	}
	ready = true
	return &workerProcess{process: process, in: conn, out: conn, session: session}, nil
}
