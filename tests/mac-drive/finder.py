#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-only
"""Run in a logged-in macOS test session. With --manual, verify demo.txt
shows hello in Finder Quick Look when SSH lacks network volume access.
The HTTP checks run in either mode.
"""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

if sys.platform != "darwin":
    sys.exit("Requires macOS with Finder and mount_webdav")
if sys.argv[1:] == ["--manual"]:
    os.environ["TAILSHARE_FINDER_MANUAL"] = "1"
elif sys.argv[1:]:
    sys.exit("usage: finder.py [--manual]")
else:
    os.environ.pop("TAILSHARE_FINDER_MANUAL", None)
desktop = Path(__file__).resolve().parents[2] / "desktop"
source = desktop / "drive_ui_test.go"
text = source.read_text()


def replace_once(old, new):
    global text
    if text.count(old) != 1:
        sys.exit("Review TestPanelOffline fixture before running: " + old)
    text = text.replace(old, new)


# Reuse both pinned loopback peers without editing the original test.
replace_once('import (', 'import (\n\t"os/exec"\n\t"net/url"\n\t"fmt"\n\t"strings"')
replace_once('10*time.Second', '90*time.Second')
anchor = 'req, err := http.NewRequestWithContext(ctx, "GET",'
replace_once(anchor, r'''
        endpoint := result.msg["value"].(string)
        u, err := url.Parse(endpoint)
        if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.User != nil {
            t.Fatal("expected a local DAV bridge")
        }
        probe := func(method, validator string) (int, http.Header, string) {
            q, err := http.NewRequestWithContext(ctx, method, endpoint+"tree/demo.txt", nil)
            if err != nil { t.Fatal("bad fixture URL") }
            q.Header.Set("Depth", "0")
            if validator != "" {
                q.Header.Set("Range", "bytes=1-3")
                q.Header.Set("If-Range", validator)
            }
            response, err := http.DefaultClient.Do(q)
            if err != nil { t.Fatal("DAV probe failed", method) }
            defer response.Body.Close()
            body, err := io.ReadAll(response.Body)
            if err != nil { t.Fatal("DAV body", method) }
            return response.StatusCode, response.Header, string(body)
        }
        code, _, xml := probe("PROPFIND", "")
        if code != 207 { t.Fatal("PROPFIND", code) }
        t.Log("PROPFIND getlastmodified", strings.Contains(xml,"getlastmodified"), "getetag", strings.Contains(xml,"getetag"))
        for _, method := range []string{"GET","HEAD"} {
            code, hdr, body := probe(method, "")
            if code != 200 || (method == "GET" && body != "hello") || (method == "HEAD" && body != "") { t.Fatal(method, code) }
            t.Log(method, code, "ETag", hdr.Get("ETag")!="", "Last-Modified", hdr.Get("Last-Modified")!="")
        }
        for _, tag := range []string{fmt.Sprintf("%q", id), "\"stale\""} {
            code, _, body := probe("GET", tag)
            t.Log("If-Range matches catalog ID", tag != "\"stale\"", code)
            if !(code == 200 && body == "hello" || code == 206 && body == "ell" && tag != "\"stale\"") { t.Fatal("If-Range", code) }
        }
        func() {
            // Never recurse into a mount point, even when detach fails.
            dir, err := os.MkdirTemp("/private/tmp", "TailShare-Finder-")
            if err != nil { t.Fatal(err) }
            defer func() {
                if err := os.Remove(dir); err != nil { t.Error(err) }
            }()
            cmd := exec.CommandContext(ctx, "/sbin/mount_webdav", "-o", "rdonly", "-v", "TailShare-Finder-Test", endpoint, dir)
            if err := cmd.Run(); err != nil { t.Fatal("mount_webdav:", err) }
            defer func() {
                if out, err := exec.Command("/usr/sbin/diskutil", "unmount", dir).CombinedOutput(); err != nil {
                    t.Errorf("detach: %v %s", err, out)
                } else { t.Log("detached WebDAV volume") }
            }()
            tree := filepath.Join(dir, "tree")
            if err := exec.CommandContext(ctx, "/usr/bin/open", "-a", "Finder", tree).Run(); err != nil { t.Fatal(err) }
            time.Sleep(4*time.Second)
            data, err := os.ReadFile(filepath.Join(tree, "demo.txt"))
            if os.IsPermission(err) && os.Getenv("TAILSHARE_FINDER_MANUAL") == "1" {
                t.Log("EPERM: manually verify hello with Finder Quick Look within 25 seconds")
                time.Sleep(25*time.Second)
            } else if err != nil {
                t.Errorf("mounted read: %v", err)
            } else if string(data) != "hello" {
                t.Error("mounted content mismatch")
            } else { t.Log("mounted demo.txt matched synthetic content") }

        }()
        ''' + anchor)
replace_once('if err := panel.start(session, uiCommand{Cmd: "drive-unmount"}', 't.Log("HTTP Range 206: bytes 1-3 matched ell")\n\t\tif err := panel.start(session, uiCommand{Cmd: "drive-unmount"}')
anchor = 'if result = <-panel.events; result.msg["action"] != "unmount" || !result.done {'
replace_once(anchor, '''if conn, err := net.DialTimeout("tcp4", u.Host, time.Second); err == nil {
            conn.Close()
            t.Fatal("bridge still listening after drive-unmount")
        }
        ''' + anchor)
with tempfile.TemporaryDirectory() as work:
    test = Path(work) / source.name
    test.write_text(text)
    overlay = Path(work) / "overlay.json"
    overlay.write_text(json.dumps({"Replace": {str(source): str(test)}}))
    sys.exit(subprocess.call(["go", "test", "-overlay", str(overlay), "-count=1",
                              "-v", "-run", "^TestPanelOffline$", "."], cwd=desktop))
