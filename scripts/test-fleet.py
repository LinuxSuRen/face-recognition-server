#!/usr/bin/env python3
"""Linux: real Face + three outbound Agent processes, no actual camera/desktop actions."""
import contextlib
import http.cookiejar
import importlib.util
import json
import os
from pathlib import Path
import secrets
import shutil
import sqlite3
import subprocess
import tempfile
import time
import urllib.error
import urllib.request

spec = importlib.util.spec_from_file_location('helpers', Path(__file__).with_name('test-desktop-agent.py'))
helpers = importlib.util.module_from_spec(spec)
spec.loader.exec_module(helpers)
until = helpers.until


class Session:
    def __init__(self, base, name, password):
        self.base = base
        self.jar = http.cookiejar.CookieJar()
        self.client = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPCookieProcessor(self.jar))
        self.call('/auth/login', 'POST', dict(username=name, password=password))

    def call(self, path='/devices', method='GET', data=None, expect=200, mime='application/json'):
        if data is not None and not isinstance(data, bytes):
            data = json.dumps(data).encode()
        req = urllib.request.Request(self.base + '/api/v1' + path, data, {'Content-Type': mime}, method=method)
        try:
            res = self.client.open(req, timeout=10)
        except urllib.error.HTTPError as e:
            res = e
        with res:
            assert res.status == expect, (path, res.status, res.read()[:250])
            return json.load(res)

    def rows(self):
        return {d['name']: d for d in self.call()['data']}

    def enroll(self, image):
        boundary = secrets.token_hex(16)
        form = (f'--{boundary}\r\nContent-Disposition: form-data; name="image"; filename="sample.jpg"\r\n'
                'Content-Type: image/jpeg\r\n\r\n').encode() + image + f'\r\n--{boundary}--\r\n'.encode()
        self.call('/me/faces', 'POST', form, 201, 'multipart/form-data; boundary=' + boundary)


def run(root, stack):
    if not __debug__:
        raise RuntimeError('assertions required')
    if not Path('/dev/video0').is_char_device():
        raise RuntimeError('Linux video0 metadata required, e.g. v4l2loopback')
    web, rpc = helpers.address(), helpers.address()
    base = 'http://' + web
    server = Path(os.environ['FRS_SERVER_BIN']).resolve()
    agent = Path(os.environ['FRS_AGENT_BIN']).resolve()
    image = Path(os.environ['FRS_TEST_IMAGE']).read_bytes()
    password = secrets.token_urlsafe(24)
    with contextlib.closing(sqlite3.connect(root/'db')) as db:
        db.execute('CREATE TABLE system_settings(key TEXT PRIMARY KEY,value TEXT NOT NULL,updated_at TEXT NOT NULL)')
        db.execute('INSERT INTO system_settings VALUES(?,?,?)', ('guard_source', json.dumps('/dev/video999999'), ''))
        db.commit()
    env = {k:v for k,v in os.environ.items() if not k.startswith('FACE_RECOGNITION_') or k in ('FACE_RECOGNITION_MODELS','FACE_RECOGNITION_ORT_LIB')}
    env.update(FACE_RECOGNITION_ADDR=web, FACE_RECOGNITION_FLEET_ADDR=rpc, FACE_RECOGNITION_DB='db',
               FACE_RECOGNITION_MODELS_AUTO_DOWNLOAD='disabled', FACE_RECOGNITION_ADMIN_PASSWORD=password,
               FACE_RECOGNITION_LOCK_COMMAND='false', FACE_RECOGNITION_WAKE_COMMAND='false')
    def healthy():
        try:
            with urllib.request.urlopen(base+'/healthz', timeout=3) as res:
                return json.load(res)['engine']['ready']
        except urllib.error.URLError:
            return False

    def boot():
        stop = helpers.start(stack, [server], root, env)
        until(healthy, 'Face with ONNX ready')
        return stop

    stop_server = boot()
    admin = Session(base, 'admin', password)
    alice_id, _ = [admin.call('/users','POST',dict(username=name, password=password),201)['id'] for name in ['alice','bob']]
    alice, bob = Session(base,'alice',password), Session(base,'bob',password)
    alice.enroll(image)
    fake = root/'mock'
    fake.mkdir()
    for name, body in {
        'ffmpeg': '''case "$*" in
*-sources*) echo 'Auto-detected sources for video4linux2,v4l2:'; echo '/dev/video0 [Synthetic]';;
*) exec "$FFMPEG" -nostdin -loglevel error -re -f image2 -loop 1 -framerate 5 -i sample.jpg -an -c:v mjpeg -threads 1 -f mpjpeg pipe:1;; esac''',
        'loginctl': '''case "$1" in lock-session) echo yes >> locked;; show-session) echo no;; *) exit 2;; esac''',
        'xset': '''test "$*" = 'dpms force on' && echo yes >> awake''',
    }.items():
        (fake/name).write_text('#!/bin/sh\nset -eu\n'+body+'\n')
        (fake/name).chmod(0o700)
    agent_env = dict(PATH=str(fake), FFMPEG=shutil.which('ffmpeg'), HOME=str(root), DISPLAY=':fake', XDG_SESSION_TYPE='x11')
    def start(name):
        return helpers.start(stack,[agent,'start','--config',root/name/'config'],root/name,agent_env)

    stops = {}
    for name,user in [('laptop',alice),('workstation',alice),('office',bob)]:
        folder = root/name
        folder.mkdir()
        (folder/'sample.jpg').write_bytes(image)
        token = user.call('/devices/tokens','POST')['token']
        def register(config):
            return subprocess.run([agent,'register','--server','https://'+rpc,'--name',name,'--allow','camera,lock,locked,wake','--config',folder/config],
                                  cwd=folder,env=agent_env,input=token+'\n',text=True,timeout=12,capture_output=True)
        result = register('config')
        assert result.returncode == 0, result.stderr.replace(token,'[redacted]')
        assert register('replay').returncode != 0 and not (folder/'replay').exists()
        stops[name] = start(name)
    def online():
        rows = admin.rows()
        return len(rows)==3 and all(r['status']['online'] and r['status']['cameras']==['/dev/video0'] for r in rows.values())
    until(online, 'three authenticated reverse sessions, one-time credentials')
    assert set(alice.rows())=={'laptop','workstation'} and set(bob.rows())=={'office'}
    rows = admin.rows()
    assert all('locked' not in r['status'] for r in rows.values())
    assert alice.rows()['laptop']['status']['locked'] is False
    paths = {n:'/devices/'+str(r['id']) for n,r in rows.items()}
    for actor in [admin,alice]:
        for suffix,method in [('/lock','POST'),('/wake','POST'),('/events','GET')]:
            actor.call(paths['office']+suffix,method,expect=404)
    alice.call(paths['office'],'DELETE',expect=404)
    alice.call(paths['office']+'/policy','PUT',{},404)
    assert not (root/'office'/'locked').exists()
    print('PASS cross-user policy, control and audit isolation including admin restrictions', flush=True)
    policy = dict(enabled=True, camera_id='/dev/video0',trigger='no_known_face',lock_after_seconds=1,cooldown_seconds=30,fps=2,wake_on_trusted=False,trusted_user_ids=[])
    for name in paths:
        admin.call(paths[name]+'/policy','PUT',policy)
    def guarding():
        current = admin.rows()
        return len(current)==3 and all(r['status']['state']=='guarding' for r in current.values())
    until(guarding,'concurrent detection on three devices')
    until(lambda:(root/'office'/'locked').exists(),'same face trusted on Alice devices only, Bob locks')
    assert all(not (root/n/'locked').exists() for n in ['laptop','workstation'])
    until(lambda:any(e['kind']=='auto_lock' for e in bob.call(paths['office']+'/events')['data']), 'automatic lock acknowledged and audited')
    event = next(e for e in bob.call(paths['office']+'/events')['data'] if e['kind']=='auto_lock')
    assert event['reason']=='untrusted' and event['trigger']==policy['trigger']
    assert event['elapsed_ms']>=1000 and event['lock_after_seconds']==1
    until(lambda:bob.call(paths['office']+'/analysis')['has_frame'], 'on-demand device analysis')
    analysis = bob.call(paths['office']+'/analysis')
    assert analysis['unknown_faces']==1 and analysis['reason']=='untrusted'
    frame_path = paths['office']+'/frame?analysis_id='+analysis['analysis_id']
    for actor in (alice,admin):
        actor.call(paths['office']+'/analysis',expect=404)
        actor.call(frame_path,expect=404)
    print('PASS owner-only preview including denial for admin with exact frame ID', flush=True)
    bob.call(paths['office']+'/policy','PUT',dict(policy,trusted_user_ids=[alice_id]))
    bob.call(frame_path,expect=404)
    until(guarding, 'Bob explicitly trusts Alice')
    alice.call(paths['workstation']+'/wake','POST')
    assert (root/'workstation'/'awake').exists() and not (root/'laptop'/'awake').exists()
    if os.environ.get('FRS_BROWSER_TEST')=='1':
        subprocess.run(['node',Path(__file__).with_suffix('.cjs'),base],input=json.dumps([next(iter(s.jar)).value for s in (alice,admin,bob)]),text=True,check=True,timeout=90)
        assert (root/'laptop'/'awake').exists()
    stops['workstation']()
    until(lambda:not alice.rows()['workstation']['status']['online'] and alice.rows()['laptop']['status']['online'],'one disconnected device cannot stop its sibling')
    start('workstation')
    until(online, 'Agent restart')
    stop_server()
    boot()
    until(online, 'persistent CA, three automatic reconnects after Face restart')
    until(guarding, 'saved independent policies restored')
    end=time.monotonic()+3
    while time.monotonic()<end:
        assert (root/'office'/'locked').read_text().splitlines()==['yes'], 'shared trust did not survive restart'
        time.sleep(.2)
    # FFmpeg loops the file, so replacing its contents simulates leaving and
    # returning without stopping the camera or changing the policy generation.
    bob.call(paths['office']+'/policy','PUT',dict(policy,trusted_user_ids=[alice_id],wake_on_trusted=True))
    sample = root/'office'/'sample.jpg'
    replacement = sample.with_name('next.jpg')
    subprocess.run([agent_env['FFMPEG'], '-loglevel','error','-f','lavfi','-i','color=black:s=512x512',
                    '-frames:v','1','-threads','1',replacement],check=True,timeout=5)
    replacement.replace(sample)
    until(lambda:len((root/'office'/'locked').read_text().splitlines())==2,'lock after departure')
    assert not (root/'office'/'awake').exists()
    replacement.write_bytes(image)
    replacement.replace(sample)
    until(lambda:(root/'office'/'awake').exists(),'automatic wake when explicitly trusted user returns')
    last = next(e for e in bob.call(paths['office']+'/events')['data'] if e['kind']=='auto_lock')
    assert last['reason']=='no_face' and last['elapsed_ms']>=1000
    assert all(not (root/n/'locked').exists() for n in ['laptop','workstation'])
    bob.call(paths['office'],'DELETE')
    assert not bob.rows()
    bob.call(paths['office']+'/lock','POST',expect=404)
    assert len(admin.rows())==2
    print('PASS shared trust, revocation and no cross-device action', flush=True)


if __name__=='__main__':
    with tempfile.TemporaryDirectory() as directory, contextlib.ExitStack() as stack:
        run(Path(directory), stack)
