"""One-shot CLI contract. Launch only via test-stdio.sh on dummy addresses."""
from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import subprocess as sp
import sys

work = Path(sys.argv[1])
exe = str(work / "tailshare")
ip1, ip2 = "192.168.201.1", "192.168.201.2"
env = dict(os.environ, XDG_CONFIG_HOME=str(work / "profile"))
src = ["--lan", ip1, "--peer", "lan:" + ip2]
dst = ["--lan", ip2, "--peer", "lan:" + ip1]


def once(args, data=b"", status=0):
    p = sp.run([exe, *args], input=data, capture_output=True, env=env, timeout=12)
    assert p.returncode == status, (p.returncode, p.stderr)
    if status:
        assert p.stderr and not p.stdout
        return
    if "--progress" in args:
        check_progress(p.stderr, True)
    else:
        assert not p.stderr
    return json.loads(p.stdout)


def check_progress(data, outgoing):
    rows = [json.loads(line) for line in data.splitlines()]
    assert rows and rows[-1]["done"] == rows[-1]["total"] > 0, rows
    assert all(r["type"] == "progress" and r["outgoing"] is outgoing for r in rows)



def control(ip, remote, pin=None):
    with sp.Popen([exe, "stdio"], stdin=sp.PIPE, stdout=sp.PIPE,
                  stderr=sp.PIPE, env=env) as p:
        def issue(cmd, **kw):
            p.stdin.write(json.dumps(dict(cmd=cmd, **kw)).encode() + b"\n")
            p.stdin.flush()

        def event(kind):
            line = p.stdout.readline()
            assert line
            message = json.loads(line)
            assert message["type"] == kind, message
            return message

        assert ip in event("interfaces")["ips"]
        issue("connect", ip=ip)
        info = event("ready")
        event("peers")
        if pin:
            issue("pin", id="lan:" + remote, fp=pin)
            event("peers")
        if pin and ip == ip1:
            # Sender timeout while waiting for a real, unanswered offer.
            once(["send", *dst, "--timeout", "400ms", "text", "deadline"], status=5)
            event("offer")
            event("cancelled")
        issue("quit")
        event("disconnected")
        assert p.wait(5) == 0 and not p.stderr.read()
        return info["fp"]


def transfer(kind, send, raw=True, data=b"", reject=False, output=None):
    args = [exe, "receive", *dst, "--kind", kind, "--accept", "--timeout", "8s"]
    if "--progress" in send:
        args += ["--progress"]
    if output:
        args += ["--output", str(output)]
    if raw:
        args += ["--stdout"]
    with sp.Popen(args, stdout=sp.PIPE, stderr=sp.PIPE, stdin=sp.DEVNULL, env=env) as p:
        ready = p.stderr.readline()
        if "--progress" in send:
            assert json.loads(ready) == {"type": "listening"}
        else:
            assert ready == b"TailShare: listening\n"
        assert once(["probe", *src])["type"] == "ready"
        if reject:
            once(["send", *src, "link", "https://example.org/"], status=4)
        # A live stream may exceed pipe capacity before the sender gets its
        # receipt. Drain both receiver pipes concurrently with the send.
        with ThreadPoolExecutor(max_workers=1) as pool:
            result = pool.submit(once, ["send", *src, "--streams", "32", *send], data)
            try:
                out, err = p.communicate(timeout=10)
            except sp.TimeoutExpired:
                p.kill()
                p.communicate()
                raise
            assert result.result() == {"type": "delivered", "peer": "lan:" + ip2}
        assert p.returncode == 0, (p.returncode, err)
        if "--progress" in send:
            check_progress(err, False)
        else:
            assert not err
        return out if raw else json.loads(out)


once(["receive", *dst, "--kind", "text"], status=2)
once(["send", *src, "text", "hidden"], status=3)
fp1 = control(ip1, ip2)
assert once(["whoami", "--lan", ip1]) == {"type": "identity", "id": "lan:" + ip1, "fp": fp1}
fp2 = control(ip2, ip1, fp1)
assert control(ip1, ip2, fp2) == fp1
once(["receive", *dst, "--kind", "text", "--accept", "--timeout", "50ms"], status=5)
text = "Первая строка\n🌱\n".encode()
assert transfer("text", ["text", "-"], data=text, reject=True) == text
link = b"https://example.org/abc"
assert transfer("link", ["link", "-"], data=link + b"\r\n") == link
binary = bytes(range(256)) * 65537
assert transfer("file", ["--progress", "--name", "sample.bin", "file", "-"], data=binary) == binary
assert not list((work / "profile").rglob(".stdin-*"))
f = work / "one.txt"
f.write_bytes(b"one")
folder = work / "some folder"
folder.mkdir()
(folder / "two").write_bytes(b"two")
# Exercise the documented Python client against a separate real receiver.
with sp.Popen([exe, "receive", *dst, "--kind", "file", "--accept", "--timeout", "8s"],
              stdout=sp.PIPE, stderr=sp.PIPE, env=env) as listener:
    assert listener.stderr.readline() == b"TailShare: listening\n"
    client = sp.run([sys.executable, "../examples/send.py", "--exe", exe, "--lan", ip1,
                     "lan:" + ip2, str(f)], env=env, capture_output=True, timeout=10)
    assert client.returncode == 0 and json.loads(client.stdout)["type"] == "delivered"
    out, err = listener.communicate(timeout=10)
    assert listener.returncode == 0 and not err
    assert Path(json.loads(out)["path"]).read_bytes() == b"one"
copy = work / "one-copy.txt"
received = transfer("file", ["file", str(f)], raw=False, output=copy)
assert copy.read_bytes() == b"one" == Path(received["path"]).read_bytes()
once(["receive", *dst, "--kind", "file", "--accept", "--output", str(copy)], status=1)
assert copy.read_bytes() == b"one"
dest = work / "export"
received = transfer("batch", ["file", str(f), str(folder)], raw=False, output=dest)
assert Path(received["output"]) == dest and (dest / folder.name / "two").read_bytes() == b"two"
base = Path(received["path"])
assert (base / f.name).read_bytes() == b"one"
assert (base / folder.name / "two").read_bytes() == b"two"

parts = [
    {"kind": "text", "value": "Описание\n🌱"},
    {"kind": "link", "value": "https://example.org/reading"},
    {"kind": "html", "value": "<strong>example</strong>"},
]
manifest = json.dumps(parts, ensure_ascii=False).encode()
for paths in ([], [str(f), str(folder)]):
    event = transfer("batch", ["bundle", "-", *paths], raw=False, data=manifest)
    assert event["kind"] == "batch" and event["type"] == "received"
    base = Path(event["path"])
    expected = {"001-text.txt", "002-link.txt", "003-html.html.txt"}
    if paths:
        expected.update({f.name, folder.name})
        assert (base / f.name).read_bytes() == b"one"
        assert (base / folder.name / "two").read_bytes() == b"two"
    assert {item.name for item in base.iterdir()} == expected
    for part, name in zip(parts, ["001-text.txt", "002-link.txt", "003-html.html.txt"]):
        assert (base / name).read_bytes() == part["value"].encode()

payload = binary[:1024 * 1024 + 97]
assert transfer("stream", ["--progress", "--size", str(len(payload)), "stream", "-"], data=payload) == payload
media = work / "live.bin"
media.write_bytes(payload)
assert transfer("stream", ["stream", str(media)]) == payload
assert not list((work / "profile").rglob(".stdin-*"))
wifi = {"ssid": "Synthetic Test", "security": "open"}
assert json.loads(transfer("wifi", ["wifi", "-"], data=json.dumps(wifi).encode())) == wifi
print("PASS: stdio, explicit consent, wrong kind, timeout, pins, probe, text, URL, binary and batch, QR identity, progress, output, bundle, stream, Wi-Fi")
