// Command tailshare-mcp proxies MCP stdio to a local, pinned TailShare daemon.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/bropines/tailshare/daemon"
	"github.com/bropines/tailshare/transport/local"
)

func main() {
	endpoint := flag.String("endpoint", "", "private socket path or Windows profile token")
	identity := flag.String("identity", "", "absolute path of the dedicated agent PEM")
	server := flag.String("server-pin", "", "expected IPC server leaf SHA-256")
	flag.Parse()
	if flag.NArg() != 0 || *endpoint == "" || *server == "" || !filepath.IsAbs(*identity) {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*endpoint, *identity, *server); err != nil {
		fmt.Fprintln(os.Stderr, "TailShare MCP session failed. Check identity, endpoint and grant.")
		os.Exit(1)
	}
}

func readKey(path string) (tls.Certificate, error) {
	var zero tls.Certificate
	if !filepath.IsAbs(path) {
		return zero, os.ErrInvalid
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 64<<10 || !privateKey(st) {
		return zero, os.ErrPermission
	}
	f, err := openKey(path)
	if err != nil {
		return zero, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) || !opened.Mode().IsRegular() || !privateKey(opened) || opened.Size() > 65536 {
		return zero, os.ErrPermission
	}
	pem, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil || len(pem) > 65536 {
		return zero, os.ErrInvalid
	}
	return tls.X509KeyPair(pem, pem)
}

// The process is single-use. Exiting on either EOF releases blocked stdio
// even on platforms where closing an inherited pipe cannot interrupt I/O.
func run(endpoint, path, pin string) error {
	key, err := readKey(path)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	raw, err := local.Dial(ctx, endpoint)
	if err != nil {
		return err
	}
	c, err := daemon.AuthenticateAgent(ctx, raw, key, pin)
	if err != nil {
		return err
	}
	defer c.Close()
	done := make(chan error, 2)
	go func() { _, err := io.Copy(c, os.Stdin); done <- err }()
	go func() { _, err := io.Copy(os.Stdout, c); done <- err }()
	err = <-done
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}
