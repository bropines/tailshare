# TailShare Drive for Linux

This optional client shows one shared Drive snapshot in your file manager. It runs as your desktop user. It requires a working FUSE installation with access to /dev/fuse, fusermount3 or fusermount and a private XDG_RUNTIME_DIR owned by you (0700).

Build here with Go 1.27.5. Use the paired peer ID from the desktop CLI.

```sh
go build -o tailshare-fuse .
tailshare drive dav --peers "$PEER_ID" --ttl 1h | ./tailshare-fuse
```

Paste the printed folder path into the file manager location bar (Ctrl+L). The client creates a fresh TailShare-* folder under XDG_RUNTIME_DIR. Leave the pipeline running. Close files and press Ctrl+C in that terminal to stop both programs. The client also requests unmount when the bridge closes its output or the TTL expires. If the mount was busy, close open files, run `fusermount3 -u "$MOUNTPOINT"` with the printed path, then remove the empty folder with rmdir. Stopping only the mount can leave the bridge running until its TTL expires.

The pipe carries a temporary bearer URL. Connect it directly and keep it out of logs. Only the exact numeric IPv4 loopback format from drive dav is accepted. Redirects and environment proxies are disabled. The desktop process handles peer authentication, verification and cache settings. Other processes running as your user may read the mounted files.

The mount is read-only with no execution, device or setuid support. Directory metadata is loaded one level at a time (16 MiB XML limit per directory). Regular file reads request byte ranges with a one-minute timeout. Direct I/O bypasses the kernel page cache and can limit applications that require memory mapping. File manager previews may cause reads. Restart the pipeline to change snapshots.

Run `go test -race ./...` for tests using an in-process HTTP server without mounting. The client is covered by [AGPL-3.0-only](../LICENSES/AGPL-3.0-only.txt). Include [notices](NOTICE) and follow the [distribution guide](../LICENSING.md) when shipping it.
