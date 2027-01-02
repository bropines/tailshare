# SPDX-License-Identifier: BSD-3-Clause
"""Test driver invoked by TestFullABI in an isolated Linux netns."""
import sys
import os
import time
from pathlib import Path
from tempfile import TemporaryDirectory

sys.path.insert(0,str(Path(__file__).resolve().parents[2]/'bindings/c/embedded/python'))
from tailshare_engine import Engine

lib,controller,browser=sys.argv[1:]
assert os.environ.get('TAILSHARE_TSNET_ISOLATED')=='1'
assert controller.startswith('https://127.0.0.1:')

def rss():
    for line in Path('/proc/self/status').read_text().splitlines():
        if line.startswith("VmRSS:"):
            return int(line.split()[1])

def enroll(profile):
    profile.mkdir(mode=0o700)
    key=profile/'tsnet.auth'
    key.touch(mode=0o600)
    key.write_text('fixture')
    net=dict(mode='tsnet',control_url=controller,allow_custom_control=True)
    with Engine(lib,profile,network=dict(net,auth_key_file=str(key))) as e:
        assert e.capabilities()['data']['tsnet_build']
        ident=e.network_status()['data']['self']
        peer=dict(id=ident['id'],address=ident['ips'][0]+':28116',pin=e.status()['pin'])
        print('live RSS KiB',rss())
    key.unlink()
    return net,peer

with TemporaryDirectory() as tmp:
    root=Path(tmp)
    print('baseline RSS KiB',rss())
    with Engine(lib,root/'initial') as e:
        assert e.capabilities()['data']['tsnet_build']
        time.sleep(0.3)
        print('inert RSS KiB',rss())
    a,b=root/'a',root/'b'
    na,pa=enroll(a)
    nb,pb=enroll(b)
    with Engine(lib,b,network=nb,peers=[pa],listen=pb['address']) as rx, Engine(lib,a,network=dict(na,list_peers=True),peers=[pb]) as tx:
        assert tx.network_status()['data']['self']['id']==pa['id']
        time.sleep(1)
        assert rx.call_raw('network_peers',offset=0)['code']!='ok'
        peers=tx.call('network_peers',offset=0)['data']
        assert any(p['id']==pb['id'] for p in peers['items'])
        tx.send_text(pb['id'],'protected')
        ev=rx.poll(5000)
        assert ev and ev['type']=='offer' and ev['peer']==pa['id'],ev
        rx.accept(ev['id'])
        for _ in range(5):
            ev=rx.poll(1500)
            if ev and ev['type']=='received':
                assert ev['text']=='protected'
                break
        else:
            raise AssertionError('missing delivery')
        print('ABI mTLS delivery OK')

    import urllib.request
    with Engine(lib,root/'browser') as auth:
        auth.network_login('interactive',browser,True)
        opened=False
        for _ in range(100):
            data=auth.network_status()['data']
            if data.get('login_url') and not opened:
                link=data['login_url']
                assert link.startswith(browser+'/auth/')
                with urllib.request.urlopen(link,timeout=3) as reply:
                    assert reply.status==200
                opened=True
            if data.get('ready'):
                assert opened and 'login_url' not in data
                print('ABI interactive login OK')
                break
            time.sleep(.1)
        else:
            raise AssertionError('interactive login timeout')
    if cli:=os.environ.get('TAILSHARE_TSNET_TEST_CLI'):
        import subprocess
        args=['--allow-custom-control','--control-url',controller]
        payload=root/'test.dat'
        payload.write_bytes(os.urandom((5<<20)+11))
        with subprocess.Popen([cli,'receive','--profile',str(b),'--peer',pa['id'],'--pin',pa['pin'],*args],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=subprocess.PIPE) as rx:
            try:
                while True:
                    line=rx.stderr.readline()
                    assert line, 'CLI listener closed'
                    if b'Waiting for one file' in line:
                        break
                rx.stdin.write(b'yes\n')
                rx.stdin.flush()
                subprocess.run([cli,'send','--profile',str(a),'--peer',pb['id'],'--pin',pb['pin'],'--file',str(payload),*args],check=True,timeout=20)
                assert rx.wait(timeout=8)==0
                import json
                assert Path(json.loads(rx.stdout.read())['received']).read_bytes()==payload.read_bytes()
                print('CLI delivery OK')
            finally:
                if rx.poll() is None: rx.kill()
