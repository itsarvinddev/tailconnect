# Optional Windows secure desktop service

`tailconnect-windows-service.exe` is a Windows SCM LocalSystem broker with no HTTP,
Tailscale, or other network listener. The standard desktop manifest remains
`asInvoker`, and neither the ordinary installer nor application startup enables
this service.

Install through TailConnect's local secure-desktop setting or explicitly run the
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
hooks, credential reading, or token theft.

## Lease modes

Each grant names a mode. A **pointer** lease allows pointer moves, the wheel,
held-input release and capture on the secure desktop. Keys, button presses and
Ctrl+Alt+Del need a **full** lease; the broker refuses them under a pointer
lease, because a click can accept a UAC prompt. The engine also applies this
rule to each viewer separately, so a viewer who may not unlock cannot type or
click on the secure desktop while another viewer's full lease is held. Text
injection is refused in both modes (keys only). The engine asks
for a full lease only while a controlling participant holds an unlock-capable
grant (the owner's own approval at the host, or a verified own device);
automatic approvals and approvals by someone other than the owner keep a
pointer lease. A downgrade releases any keys the worker holds.

## Ctrl+Alt+Del

A viewer whose grant is unlock-capable sees a Ctrl+Alt+Del action in the
session controls while it controls a Windows host whose service is ready. The
engine checks the grant, and the broker sends the secure attention sequence
with `SendSAS` from LocalSystem only under a live full lease held by the
approved host process in the active console session. The event is audited as
`input.secure_attention` with no other detail.

`SendSAS` from a service works only when the `SoftwareSASGeneration` policy
(`HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System`) is 1
(services) or 3 (services and Ease of Access). The installer leaves 1 and 3
alone, changes a missing value or 0 to 1, and 2 to 3, and says so in its
output and in the setup consent text. It records the previous value (or its
absence) and its registry type in the protected
`ProgramData\TailConnect\RemoteUnlock\sas-policy.json` before writing, always
as a new file. A record there counts only if its folder was already owned by
SYSTEM or Administrators before setup ran, the file is too, and its fields are
the ones setup writes; anything else is replaced, since any user can create
that folder before the first setup. A reinstall keeps the record while its
change is still in effect; if someone changed the value since, the current
value becomes the one to restore. A failed setup puts back both the value and
the record as it found them. `-Uninstall` restores the recorded value before
it removes the service, unless the value was changed after setup, in which
case it is left as it is. A value of another registry type than DWORD, QWORD
or a string is left alone, and remote Ctrl+Alt+Del then stays unavailable.
Uninstalling TailConnect with its uninstaller also runs `-Uninstall` when the
service or a record is present; Windows asks for administrator approval.

## Video

Normal sessions retain DXGI and their original encoder settings. Only lock/UAC
video switches to the service's selected-monitor BGRA capture, capped at 1920x1080
and 30 FPS, encoded by the ordinary app. It restores normal capture after unlock.
Secure capture does not capture audio and requires a live controller lease. The
owner app must already run in its interactive console session; this broker does
not provide boot-time pre-login or signed-out access.

The 1920x1080 cap is kept on purpose. Every frame is copied twice through named
pipes (worker to broker to host) and drawn by GDI. On the test VM a frame cost
about 31 ms fixed per call plus about 4.4 ms per MB of pixels (46 ms for
1728x1080, 21-25 fps). At 3840x2160 (33 MB) that is about 175 ms, roughly 5-6
fps, with a 33 MB allocation per frame.

## What was run on a Windows 11 VM (2026-12-14)

Windows 11 Pro 26200 in KVM (no GPU; QEMU 1280x800 display plus an MTT virtual
display), local administrator signed in on the console. The service and the
installer script were the product's own. The host side was a test-only probe
installed in the approved client slots, using the product's
`windowsservice.Client` and the guarded input path a viewer's events take; the
full engine with a remote viewer was **not** run.

- Install with `Install-RemoteUnlock.ps1`: service `AUTO_START`, `LocalSystem`,
  running in session 0; on a grant its worker ran as SYSTEM in console
  session 1. It also started on its own after a restart.
- No lease, expired lease (renewal stopped, 7 s) and revoked lease: input,
  capture and Ctrl+Alt+Del refused; the worker exited on expiry.
- Pointer lease: pointer moves accepted, keys and Ctrl+Alt+Del refused. Clicks
  were accepted under a pointer lease when this ran; button presses were moved
  to the full lease afterwards, and that change is covered by unit tests only.
- Lock (`LockWorkStation`): secure desktop detected, 121 frames in 5 s from the
  Winlogon desktop (22179 distinct sampled colours), keys and clicks accepted.
  A key lifted the curtain and the account password, sent as `type_text`
  through the viewer path, plus Enter unlocked the session (WTS state
  `unlocked`, input desktop back to Default).
- Ctrl+Alt+Del under a full lease brought up the Winlogon security screen; Esc
  dismissed it. Refused under a pointer lease and with no lease.
- UAC (enabled for the test, then disabled again as found): the consent prompt
  was detected and captured; clicking Yes and Alt+Y each ran the elevated
  process (marker file written); clicking No cancelled it ("canceled by the
  user", no marker).
- Uninstall with `-Uninstall`: service removed, its configuration and service
  binary removed, `SoftwareSASGeneration` back to absent.
- The policy save/restore functions passed 20 checks against a scratch HKCU key
  (absent, 0, 1, 2, 3, value changed after setup, reinstall).
- The Windows `protocol`, `windowsservice`, `input` and `signaling` test
  binaries passed, except `TestRemoteUnlockSwitchPersistsAuditsAndReports`,
  which checks a Unix file mode (0600) that Windows does not report.

Live testing found that the worker opened the input desktop without
`DESKTOP_JOURNALPLAYBACK`, so every service `SendInput` failed with access
denied; that is fixed. Not run: the full engine with a real remote viewer,
Ctrl+Alt+Del from the web viewer button, ARM64, a physical machine or GPU,
multiple monitors on the secure desktop beyond the primary, fast user
switching, and the elevated (`-Elevated`) relaunch path of the installer (the
install ran from an already elevated shell). Driver installation is covered
separately below.

Pure Go tests cover bounded framing, malformed/oversized frames, command allowlist,
lease identity/expiry/revocation/modes, pinned driver metadata/archive confinement, and
real FFmpeg encoding of service-shaped BGRA frames into valid H264.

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

A trusted WUDFHost-owned driver pipe exposes output creation. TailConnect manages
one additional driver output, applies an advertised mode, restores the original
output count on removal/close, and refuses removal if another app changed output
topology. Disabled/unidentified outputs or an unreadable/ambiguous configured
count prevent creation. An unconfirmed creation outcome is preserved for official
manager inspection; TailConnect never blindly rolls back another app's output
count. Upstream changes driver output count globally, which can briefly reload
its existing virtual outputs. Real driver install/create/remove behavior needs
native Windows validation.

Official sources:

- https://github.com/VirtualDrivers/Virtual-Display-Driver/releases/tag/26.12.3
- https://github.com/nefarius/nefcon/releases/tag/v1.14.0
- https://learn.microsoft.com/en-us/windows/win32/api/processthreadsapi/nf-processthreadsapi-createprocessasuserw
- https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-setthreaddesktop
