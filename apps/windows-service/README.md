# Optional Windows secure desktop service

`tailassist-windows-service.exe` is a Windows SCM LocalSystem broker with no HTTP,
Tailscale, or other network listener. The standard desktop manifest remains
`asInvoker`, and neither the ordinary installer nor application startup enables
this service.

Install through TailAssist's local secure-desktop setting or explicitly run the
packaged `Install-RemoteUnlock.ps1`. Windows asks for administrator consent. The
installer copies the desktop/agent/service to administrator-protected Program
Files, records their SHA256 hashes and installing account SID in protected
ProgramData, and starts the service. Setup checks package hashes, running protected hosts and
file locks, stages replacements and recovery copies before stopping an existing
service, and restores its files/configuration/service on a failed replacement.
Restart the protected desktop executable
reported by status. Service removal is the same explicit script with `-Uninstall`.
Protected binaries require deliberate reinstallation after an app update.

The private named pipe rejects remote clients and grants access only to SYSTEM
and the installing account. Both ends verify the peer PID, security token, image
path, and approved image hash. Image digests are cached by protected file identity,
volume, size and modification time; leases also bind process birthtime to prevent
PID reuse. The broker also checks the host's session and
current console owner. Control is bound to the authenticated process/session in
a five-second lease, renewed by the host only while an input grant is live.
Revocation, host disconnect/lease expiry, SCM stop, malformed requests, and worker
failures close privileged access. No command accepts an executable, command line,
file path, credential, registry path, or caller-supplied process identity.

The broker duplicates its own SYSTEM token into the owner's active console
session, then launches its exact protected executable on `winsta0\default`.
A random SYSTEM-only private named pipe with mutual exact process identity
checks is the worker's only control channel. Cross-session handle inheritance is
disabled. A dedicated OS
thread follows the current Windows input desktop, releasing held keys when the
desktop changes or the worker exits. It uses SendInput and GDI, with no windows,
hooks, secure-attention bypass, credential reading, or token theft.

Normal sessions retain DXGI and their original encoder settings. Only lock/UAC
video switches to the service's selected-monitor BGRA capture, capped at 1920x1080
and 30 FPS, encoded by the ordinary app. It restores normal capture after unlock.
Secure capture does not capture audio and requires a live controller lease. The
owner app must already run in its interactive console session; this broker does
not provide boot-time pre-login or signed-out access.

Pure Go tests cover bounded framing, malformed/oversized frames, command allowlist,
lease identity/expiry/revocation, pinned driver metadata/archive confinement, and
real FFmpeg encoding of service-shaped BGRA frames into valid H264. Both Windows
AMD64 and ARM64 crossbuild. **Native Windows SCM, lock/UAC transitions, input,
installer elevation, and driver installation have not been run on this Linux
host. They require a Windows machine before a production release can be verified.**

# Optional virtual display driver

The separate local-only driver action downloads VirtualDrivers VDD 26.12.3 and
Nefarius Nefcon 1.14.0 from fixed official release URLs. Go verifies SHA256, size,
archive paths, aliases, symlinks, duplicate entries, and expansion bounds before
asking for administrator consent. The UAC installer copies archives into protected
staging, independently rehashes/rechecks them, and requires a valid trusted official
driver catalog signature. Installation adds only that verified leaf signer to
Windows TrustedPublisher when needed as part of the explicit driver action/UAC
approval; it never adds trust roots or weakens driver signature
enforcement. Nefcon receives only its fixed `install <approved INF> Root\MttVDD`
command. An existing third-party VDD installation is preserved.

A trusted WUDFHost-owned driver pipe exposes output creation. TailAssist manages
one additional driver output, applies an advertised mode, restores the original
output count on removal/close, and refuses removal if another app changed output
topology. Disabled/unidentified outputs or an unreadable/ambiguous configured
count prevent creation. An unconfirmed creation outcome is preserved for official
manager inspection; TailAssist never blindly rolls back another app's output
count. Upstream changes driver output count globally, which can briefly reload
its existing virtual outputs. Real driver install/create/remove behavior needs
native Windows validation.

Official sources:

- https://github.com/VirtualDrivers/Virtual-Display-Driver/releases/tag/26.12.3
- https://github.com/nefarius/nefcon/releases/tag/v1.14.0
- https://learn.microsoft.com/en-us/windows/win32/api/processthreadsapi/nf-processthreadsapi-createprocessasuserw
- https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-setthreaddesktop
