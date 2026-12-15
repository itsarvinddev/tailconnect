#!/usr/bin/env python3
"""Exercise only an explicitly supplied disposable TailConnect macOS bundle."""
import argparse, ctypes, json, os, pathlib, socket, struct, subprocess, time, urllib.error, urllib.request
p = argparse.ArgumentParser()
p.add_argument('app')
p.add_argument('work')
p.add_argument('--register-helper', action='store_true', help='Temporarily register the optional helper; requires OS approval and always unregisters it')
p.add_argument('--test-helper', action='store_true', help='Run the signed live-helper test on an owned virtual display before unregistering')
p.add_argument('--approval-timeout', type=int, default=300)
args = p.parse_args()
if args.test_helper and not args.register_helper:
    p.error('--test-helper requires --register-helper')
app = pathlib.Path(args.app).resolve()
work = pathlib.Path(args.work).resolve()
if not app.is_relative_to(work.parent) or app.name not in ('TailConnect.app', 'TailAssist.app'):
    raise SystemExit('requires a bundle inside the owned test workspace')
work.mkdir(parents=True, exist_ok=True)
exe = app / 'Contents/MacOS/TailAssist'
engine = app / 'Contents/MacOS/tailassist-desktop'

def processes():
    rows = []
    for line in subprocess.check_output(['ps', '-axo', 'pid=,ppid=,comm='], text=True).splitlines():
        cols = line.strip().split(None, 2)
        if len(cols) == 3 and cols[2] in (str(exe), str(engine)):
            rows.append((int(cols[0]), int(cols[1]), cols[2]))
    return rows

def wait(fn, timeout=20):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        value = fn()
        if value:
            return value
        time.sleep(0.1)
    raise RuntimeError('timeout waiting for isolated native runtime')

def environ_for_own_child(pid):
    """Read only the fixture child's shutdown nonce; never log its environment."""
    if not any((row[0] == pid and row[2] == str(engine) for row in processes())):
        raise RuntimeError('refusing nonfixture process')
    libc = ctypes.CDLL('/usr/lib/libSystem.B.dylib', use_errno=True)
    mib = (ctypes.c_int * 3)(1, 49, pid)
    buf = ctypes.create_string_buffer(1048576)
    size = ctypes.c_size_t(len(buf))
    if libc.sysctl(mib, 3, buf, ctypes.byref(size), None, 0) != 0:
        raise OSError(ctypes.get_errno(), 'procargs')
    data = buf.raw[:size.value]
    argc = struct.unpack_from('i', data)[0]
    pos = data.index(b'\x00', 4) + 1
    while pos < len(data) and data[pos] == 0:
        pos += 1
    for _ in range(argc):
        pos = data.index(b'\x00', pos) + 1
    fields = data[pos:].split(b'\x00')
    found = {}
    for field in fields:
        if field.startswith(b'TAILASSIST_NATIVE_UPDATE_NONCE='):
            found['nonce'] = field.split(b'=', 1)[1].decode()
    return found
with socket.socket() as port_socket:
    port_socket.bind(('127.0.0.1', 0))
    port = port_socket.getsockname()[1]
base = f'http://127.0.0.1:{port}'

def get(path):
    try:
        with urllib.request.urlopen(base + path, timeout=5) as response:
            return json.load(response)
    except (OSError, ValueError):
        return None
if processes():
    raise RuntimeError('fixture already running; refusing to replace any instance')
env = {'TAILASSIST_DATA_DIR': str(work / 'state'), 'TAILASSIST_ADDR': f'127.0.0.1:{port}', 'TAILASSIST_MODE': 'dev-local', 'TAILASSIST_NO_TELEMETRY': '1', 'TAILASSIST_NO_UPDATE_CHECK': '1'}
command = ['open', '-n', '-g', '-j', '--stdout', str(work / 'native.log'), '--stderr', str(work / 'native.err')]
for key, value in env.items():
    command += ['--env', key + '=' + value]
command += [str(app)]
subprocess.run(command, check=True)
helper_setup_attempted = False

def configure_helper(action):
    request = urllib.request.Request(base + '/api/system/secure-desktop', data=json.dumps({'action': action}).encode(), headers={'Content-Type': 'application/json'}, method='POST')
    try:
        with urllib.request.urlopen(request, timeout=150) as response:
            return json.load(response)
    except urllib.error.HTTPError as error:
        detail = json.load(error)
        raise RuntimeError('native helper setup: ' + str(detail.get('error', error.code))) from None

try:
    health = wait(lambda: get('/api/health'))
    rows = wait(lambda: processes())
    child = wait(lambda: next((r for r in processes() if r[2] == str(engine)), None))
    assert health.get('version') == '0.2.0-mactest', 'fixture version mismatch'
    status = get('/api/system/secure-desktop')
    assert status is not None
    if args.register_helper:
        if status.get('installed') or status.get('approval_required'):
            raise RuntimeError('refusing to change an existing helper registration')
        helper_setup_attempted = True
        status = configure_helper('install')
        (work / 'helper-status.json').write_text(json.dumps(status, indent=2))
        print(json.dumps({'helper_setup': status}), flush=True)
        if not status.get('ready'):
            configure_helper('settings')
            deadline = time.monotonic() + args.approval_timeout
            while time.monotonic() < deadline:
                status = get('/api/system/secure-desktop') or {}
                (work / 'helper-status.json').write_text(json.dumps(status, indent=2))
                if status.get('ready'):
                    break
                if (work / 'stop').exists():
                    raise RuntimeError('helper permission check stopped by operator')
                time.sleep(2)
            else:
                raise RuntimeError('helper is not ready; OS approval or permissions remain outstanding')
        if args.test_helper:
            test_host = app / 'Contents/MacOS/tailassist-test-host'
            test_env = dict(os.environ, TAILASSIST_TEST_SIGNED_APP_BUNDLE=str(app), TAILASSIST_TEST_LIVE_HELPER='1', TAILASSIST_DARWIN_CAPTURE_SOCK=str(work / 'state/native/capture.sock'))
            with (work / 'helper-test.log').open('w') as log:
                result = subprocess.run([str(test_host), '-test.run', '^TestLiveSignedHelperIntegration$', '-test.v', '-test.timeout', '120s'], env=test_env, stdout=log, stderr=subprocess.STDOUT, timeout=130)
            test_output = (work / 'helper-test.log').read_text()
            print(test_output, flush=True)
            if result.returncode or '--- PASS: TestLiveSignedHelperIntegration ' not in test_output:
                raise RuntimeError('signed live helper integration failed')
        configure_helper('remove')
        helper_setup_attempted = False

    bridges = work / 'state/native'
    for name in ('hid.sock', 'capture.sock', 'overlay.sock'):
        assert (bridges / name).is_socket(), str(bridges / name)
    auth = environ_for_own_child(child[0])
    assert len(auth.get('nonce', '')) >= 32
    with socket.socket(socket.AF_UNIX) as conn:
        conn.settimeout(3)
        conn.connect(str(bridges / 'overlay.sock'))
        conn.sendall(b'{"kind":"quit_for_update","nonce":"invalid"}\n')
        assert conn.recv(128) == b''
    assert get('/api/health') is not None
    with socket.socket(socket.AF_UNIX) as conn:
        conn.settimeout(4)
        conn.connect(str(bridges / 'overlay.sock'))
        conn.sendall(json.dumps({'kind': 'quit_for_update', 'nonce': auth['nonce']}).encode() + b'\n')
        assert conn.recv(128) == b'update-shutdown-ready\n'
    wait(lambda: not processes(), timeout=12)
    time.sleep(2)
    assert not processes(), 'intentional shutdown respawned engine'
    assert all((not (bridges / name).exists() for name in ('hid.sock', 'capture.sock', 'overlay.sock'))), 'private bridge was left behind'
    print(json.dumps({'native_launch': True, 'embedded_dashboard_http': True, 'isolated_bridge_paths': True, 'helper_status_read': True, 'wrong_shutdown_nonce_rejected': True, 'intentional_shutdown_no_respawn': True, 'bridge_cleanup': True}, indent=2))
finally:
    if helper_setup_attempted:
        try:
            configure_helper('remove')
        except Exception as error:
            print('Helper cleanup needs attention: ' + str(error), flush=True)
    # Prefer the authenticated native shutdown path even after a failed OS
    # approval check, so the fixture removes its private socket files.
    remaining = processes()
    child = next((row for row in remaining if row[2] == str(engine)), None)
    if child:
        try:
            token = environ_for_own_child(child[0]).get('nonce')
            if token:
                with socket.socket(socket.AF_UNIX) as connection:
                    connection.settimeout(3)
                    connection.connect(str(work / 'state/native/overlay.sock'))
                    connection.sendall(json.dumps({'kind': 'quit_for_update', 'nonce': token}).encode() + b'\n')
                    connection.recv(128)
                wait(lambda: not processes(), timeout=10)
        except Exception:
            pass
    for pid, _, _ in processes():
        try:
            os.kill(pid, 15)
        except ProcessLookupError:
            pass
