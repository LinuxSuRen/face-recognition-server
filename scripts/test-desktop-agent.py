#!/usr/bin/env python3
"""Exercise two real Linux binaries with temporary mTLS identities and synthetic video."""
import contextlib
import http.cookiejar
import json
import os
from pathlib import Path
import secrets
import shutil
import socket
import sqlite3
import subprocess
import tempfile
import time
import urllib.error
import urllib.request


def address():
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        return '127.0.0.1:%d' % sock.getsockname()[1]


def until(check, label, timeout=20):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        if check():
            print('PASS', label, flush=True)
            return
        time.sleep(0.2)
    raise RuntimeError('timeout: ' + label)


def start(stack, args, directory, env):
    proc = subprocess.Popen(args, cwd=directory, env=env, stdout=subprocess.DEVNULL,
                            stderr=None if os.getenv('FRS_VERBOSE') else subprocess.DEVNULL)

    def stop():
        if proc.poll() is None:
            proc.terminate()
            try:
                proc.wait(8)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()

    stack.callback(stop)
    return stop


def exercise(root, stack):
    if not __debug__:
        raise RuntimeError('run with Python assertions enabled')
    agent = Path(os.environ['FRS_AGENT_DIR']).resolve()
    server = Path(os.environ['FRS_SERVER_BIN']).resolve()
    ffmpeg = shutil.which('ffmpeg')
    assert ffmpeg and server.is_file()
    # The released Linux Agent checks the node type and sysfs index before
    # spawning ffmpeg. Our shim ignores every real input, including this node.
    node = Path('/dev/video0')
    if not node.is_char_device() or Path('/sys/class/video4linux/video0/index').read_text().strip() != '0':
        raise RuntimeError('Linux video0 metadata required; use a virtual V4L2 device on headless hosts')
    subprocess.run(['sh', agent/'scripts/dev-certs.sh'], cwd=root, check=True, stderr=subprocess.DEVNULL)
    fake = root/'devices'
    fake.mkdir()
    # Only these executables exist on the Agent PATH. Never fall through to real desktop commands.
    for name, body in {
        'loginctl': '''case "$1" in
lock-session) echo yes >> locked;;
show-session) if test -f locked; then echo yes; else echo no; fi;;
*) exit 2;; esac''',
        'xset': '''test "$*" = 'dpms force on' && echo yes >> awake''',
        'ffmpeg': '''case "$*" in
*-sources*)
  if test -f broken; then exit 1; fi
  echo 'Auto-detected sources for video4linux2,v4l2:'
  echo '/dev/video0 [Synthetic]';;
*) if test -f sample.jpg; then
     set -- -f image2 -loop 1 -framerate 6 -i sample.jpg
   else
     set -- -f lavfi -i testsrc2=size=320x240:rate=6
   fi
   exec "$REAL_FFMPEG" -loglevel error -nostdin -re "$@" -an -c:v mjpeg -threads 1 -f mpjpeg pipe:1;;
esac''',
    }.items():
        (fake/name).write_text('#!/bin/sh\nset -eu\n' + body + '\n')
        (fake/name).chmod(0o700)
    addr = address()
    def launch():
        return start(stack, [agent/'desktop-agent', 'serve', '-addr', addr, '-ca', 'certs/ca.pem',
                             '-cert', 'certs/desktop.pem', '-key', 'certs/desktop.key',
                             '-allow', 'camera,lock,locked,wake'], root,
                     dict(PATH=str(fake), REAL_FFMPEG=ffmpeg, DISPLAY=':fake', XDG_SESSION_TYPE='x11'))
    stop_agent = launch()
    endpoint = dict(address=addr, ca='certs/ca.pem', cert='certs/face.pem', key='certs/face.key')
    aliases = dict(desk=endpoint, bad=dict(endpoint, server_name='wrong.invalid'), gone=dict(endpoint, address=address()))
    (root/'agents.json').write_text(json.dumps(aliases))
    # Avoid even the local USB colour probe when Face starts with a fresh DB.
    with contextlib.closing(sqlite3.connect(root/'test.db')) as db:
        db.execute('CREATE TABLE system_settings(key TEXT PRIMARY KEY,value TEXT NOT NULL,updated_at TEXT NOT NULL)')
        db.execute('INSERT INTO system_settings VALUES(?,?,?)', ('guard_source', json.dumps('/dev/video999999'), ''))
        db.commit()
    password = secrets.token_urlsafe(24)
    host = address()
    env = dict(os.environ, FACE_RECOGNITION_ADDR=host, FACE_RECOGNITION_DB='test.db',
               FACE_RECOGNITION_DESKTOP_AGENTS='agents.json', FACE_RECOGNITION_AUTH='enabled',
               FACE_RECOGNITION_ADMIN_PASSWORD=password, FACE_RECOGNITION_MODELS_AUTO_DOWNLOAD='disabled',
               FACE_RECOGNITION_LOCK_COMMAND='echo lock >> fallback', FACE_RECOGNITION_WAKE_COMMAND='echo wake >> fallback')
    base = 'http://' + host
    jar = http.cookiejar.CookieJar()
    client = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPCookieProcessor(jar))

    def request(path, method='GET', body=None, expect=(200,)):
        req = urllib.request.Request(base+path, method=method, headers={'Content-Type': 'application/json'},
                                     data=None if body is None else json.dumps(body).encode())
        try:
            res = client.open(req, timeout=12)
        except urllib.error.HTTPError as e:
            res = e
        with res:
            data = res.read()
            assert res.status in expect, (path, res.status, data[:250])
            if res.headers.get_content_type() == 'image/jpeg':
                return data
            return json.loads(data) if data else None

    def healthy():
        try:
            return request('/healthz')['engine']['ready']
        except urllib.error.URLError:
            return False

    def guard(path, *args, **kwargs):
        return request('/api/v1/guard/'+path, *args, **kwargs)

    def boot():
        stop = start(stack, [server], root, env)
        until(healthy, 'real ONNX engine ready', 45)
        jar.clear()
        guard('sources', expect=(401,))
        request('/api/v1/auth/login', 'POST', dict(username='admin', password=password))
        return stop

    stop_face = boot()
    spec = 'agent://desk/%2Fdev%2Fvideo0'
    result = guard('sources')
    assert {x['alias']: x['status'] for x in result['agents']} == {'desk':'ok', 'bad':'tls_error', 'gone':'offline'}, result
    assert any(opt['value'] == spec for opt in result['data']) and 'wrong.invalid' not in str(result)
    print('PASS admin discovery, SAN mismatch and offline peer isolation', flush=True)
    if os.environ.get('FRS_BROWSER_TEST') == '1':
        subprocess.run(['node', Path(__file__).with_suffix('.cjs'), base], input=next(iter(jar)).value, text=True, check=True, timeout=90)
        assert not (root/'locked').exists(), 'cancelling the dialog must not send a lock request'
        assert (root/'awake').exists(), 'browser wake did not reach the Agent'
    (root/'broken').touch()
    assert next(x for x in guard('sources')['agents'] if x['alias']=='desk')['status']=='camera_error'
    (root/'broken').unlink()
    guard('configuration', 'PUT', dict(source='agent://missing/0'), expect=(409,))
    guard('configuration', 'PUT', dict(source=spec, wake_on_trusted=True), expect=(422,))
    guard('configuration', 'PUT', dict(source=spec, enabled=True, trigger='no_face', lock_after_seconds=1,
                                        person_detection=False, person_reid=False, wake_on_trusted=False, require_eyes_open=False))
    until(lambda: guard('status')['ready'], 'video received')
    jpeg = guard('frame')
    assert jpeg.startswith(b'\xff\xd8') and jpeg.endswith(b'\xff\xd9')
    until(lambda: (root/'locked').exists(), 'automatic no-face lock')
    assert guard('locked') == dict(known=True, locked=True)
    assert guard('wake', 'POST')['woke'] and (root/'awake').exists() and guard('locked')['locked']
    assert guard('lock', 'POST')['locked']
    assert len((root/'locked').read_text().splitlines()) >= 2
    assert not request('/api/v1/auth/camera')['available']
    request('/api/v1/auth/camera/frame', expect=(403,404,409,503))
    request('/api/v1/camera/frame', expect=(503,))
    print('PASS JPEG preview, manual controls, wake without unlock and login isolation', flush=True)
    stop_agent()
    until(lambda: not guard('status')['ready'], 'invalidate disconnected video')
    assert guard('locked')['known'] is False
    guard('lock','POST',expect=(409,))
    guard('wake','POST',expect=(409,))
    assert not (root/'fallback').exists()
    launch()
    until(lambda: guard('status')['ready'], 'automatic video reconnection')
    stop_face()
    boot()
    until(lambda: guard('status')['ready'], 'Face restart and persistent target')
    assert guard('status')['source'] == spec
    guard('configuration','PUT',dict(enabled=False))
    guard('frame', expect=(404,))
    if os.environ.get('FRS_TEST_IMAGE'):
        # Replay the same test image before and after enrollment, never the physical camera.
        sample = Path(os.environ['FRS_TEST_IMAGE']).read_bytes()
        (root/'sample.jpg').write_bytes(sample)
        (root/'locked').unlink()
        guard('configuration', 'PUT', dict(enabled=True, trigger='unknown_face'))
        until(lambda: guard('status')['unknown_faces'] == 1, 'unknown face over Agent stream')
        until(lambda: (root/'locked').exists(), 'unknown face triggers remote lock')
        guard('configuration', 'PUT', dict(enabled=False))
        (root/'locked').unlink()
        employee = request('/api/v1/faces/employees', 'POST', dict(employee_no='E2E', name='Test'), (201,))
        boundary = secrets.token_hex(16)
        form = (f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="sample.jpg"\r\n'
                'Content-Type: image/jpeg\r\n\r\n').encode() + sample + f'\r\n--{boundary}--\r\n'.encode()
        upload = urllib.request.Request(base + f"/api/v1/faces/employees/{employee['id']}/samples", data=form,
                                        headers={'Content-Type': 'multipart/form-data; boundary=' + boundary})
        with client.open(upload, timeout=12) as res:
            assert res.status == 201
        guard('configuration', 'PUT', dict(enabled=True))
        until(lambda: guard('status')['known_faces'] == 1, 'enrolled face over Agent stream')
        end = time.monotonic() + 4
        while time.monotonic() < end:
            state = guard('status')
            assert state['ready'] and state['known_faces'] == 1 and not state['triggering']
            time.sleep(0.25)
        guard('configuration', 'PUT', dict(enabled=False))
        assert not (root/'locked').exists(), 'enrolled face must not trigger a lock'
        print('PASS trusted face did not trigger a lock')
    assert not (root/'fallback').exists()
    print('PASS shutdown, no local fallback', flush=True)


if __name__ == '__main__':
    with tempfile.TemporaryDirectory() as directory, contextlib.ExitStack() as cleanup:
        exercise(Path(directory), cleanup)
