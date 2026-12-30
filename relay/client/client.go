// SPDX-License-Identifier: AGPL-3.0-only

package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"filippo.io/age"
)

const timeout = 30 * time.Minute

var validID = regexp.MustCompile(`^[a-f0-9]{32}$`)

func openRegular(path string) (*os.File, os.FileInfo, error) {
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() {
		return nil, nil, errors.New("expected regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(before, info) {
		f.Close()
		return nil, nil, errors.New("file changed while opening")
	}
	return f, info, nil
}

func Private(path string) (string, error) {
	f, info, err := openRegular(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if info.Size() > 4096 || !privateAccess(f, info) {
		return "", errors.New("expected small private file, check permissions")
	}
	b, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(b) > 4096 {
		return "", errors.New("cannot read private file")
	}
	return strings.TrimSpace(string(b)), nil
}

func Token(path string) (string, error) {
	value, err := Private(path)
	if err != nil {
		return "", err
	}
	decoded, err := hex.DecodeString(value)
	if err != nil || len(decoded) != 32 || strings.ToLower(value) != value {
		return "", errors.New("expected 64 lowercase hex characters")
	}
	return value, nil
}

func Generate(path string, identity bool) (string, error) {
	var value, public string
	if identity {
		key, err := age.GenerateX25519Identity()
		if err != nil {
			return "", err
		}
		value, public = key.String(), key.Recipient().String()
	} else {
		var b [32]byte
		rand.Read(b[:])
		value = hex.EncodeToString(b[:])
	}
	f, err := createPrivate(path)
	if err != nil {
		return "", err
	}
	_, err = fmt.Fprintln(f, value)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		os.Remove(path)
		return "", errors.Join(err, closeErr)
	}
	return public, nil
}

type Client struct {
	http          *http.Client
	origin, token string
}

func New(base, secret string, roots *x509.CertPool) (Client, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.ForceQuery || strings.Contains(base, "#") {
		return Client{}, errors.New("provide a bare HTTPS origin")
	}
	return Client{&http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{DisableCompression: true, DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}},
	}, "https://" + u.Host, secret}, nil
}

func (c Client) request(ctx context.Context, method, path string, body io.Reader, status int) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.origin+"/objects"+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("relay HTTPS request failed, check origin, certificate and connection")
	}
	if resp.StatusCode != status {
		resp.Body.Close()
		return nil, fmt.Errorf("relay HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func (c Client) Send(ctx context.Context, path, recipient string) (string, error) {
	id, _, err := c.SendWithDigest(ctx, path, recipient)
	return id, err
}

// SendWithDigest returns the object ID and local plaintext SHA-256 after deposit.
func (c Client) SendWithDigest(ctx context.Context, path, recipient string) (string, string, error) {
	digest := sha256.New()
	key, err := age.ParseX25519Recipient(recipient)
	if err != nil {
		return "", "", errors.New("invalid age public key")
	}
	src, info, err := openRegular(path)
	if err != nil {
		return "", "", err
	}
	defer src.Close()
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		dst, err := age.Encrypt(w, key)
		if err == nil {
			var n int64
			n, err = io.Copy(dst, io.TeeReader(src, digest))
			if after, statErr := src.Stat(); err == nil && (statErr != nil || n != info.Size() || after.Size() != n || !info.ModTime().Equal(after.ModTime())) {
				err = errors.New("input changed during upload")
			}
			if err == nil {
				err = dst.Close()
			}
		}
		w.CloseWithError(err)
		done <- err
	}()
	body, err := c.request(ctx, "POST", "", r, 201)
	r.Close()
	writeErr := <-done
	if err != nil {
		return "", "", err
	}
	defer body.Close()
	if writeErr != nil {
		return "", "", writeErr
	}
	data, err := io.ReadAll(io.LimitReader(body, 34))
	id := strings.TrimSpace(string(data))
	if err != nil || !validID.MatchString(id) {
		return "", "", errors.New("invalid deposit receipt")
	}
	return id, hex.EncodeToString(digest.Sum(nil)), nil
}

func (c Client) Receive(ctx context.Context, id, identity, path string, limit int64, mark func(string) error) error {
	return c.receive(ctx, id, identity, path, limit, nil, mark)
}

// ReceiveVerified requires the sender's authenticated plaintext digest.
func (c Client) ReceiveVerified(ctx context.Context, id, identity, path string, limit int64, expected string, mark func(string) error) error {
	if len(expected) != sha256.Size*2 {
		return errors.New("expected 64 hexadecimal SHA-256 characters")
	}
	sum, err := hex.DecodeString(expected)
	if err != nil {
		return errors.New("invalid SHA-256 digest")
	}
	return c.receive(ctx, id, identity, path, limit, sum, mark)
}

func (c Client) receive(ctx context.Context, id, identity, path string, limit int64, expected []byte, mark func(string) error) error {
	if !validID.MatchString(id) || limit <= 0 || path == "" {
		return errors.New("need valid ID, output and positive byte limit")
	}
	key, err := age.ParseX25519Identity(identity)
	if err != nil {
		return errors.New("invalid age identity")
	}
	body, err := c.request(ctx, "GET", "/"+id, nil, 200)
	if err != nil {
		return err
	}
	defer body.Close()
	src, err := age.Decrypt(body, key)
	if err != nil {
		return errors.New("cannot decrypt relay object, check key and object ID")
	}
	f, err := createPrivate(filepath.Join(filepath.Dir(path), ".tailshare-"+rand.Text()))
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	// Read through authenticated EOF even at the exact limit.
	var dst io.Writer = f
	digest := sha256.New()
	if expected != nil {
		dst = io.MultiWriter(f, digest)
	}
	_, err = io.Copy(dst, http.MaxBytesReader(nil, io.NopCloser(src), limit))
	if err == nil && expected != nil && !bytes.Equal(expected, digest.Sum(nil)) {
		err = errors.New("SHA-256 mismatch")
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	if mark != nil {
		if err := mark(f.Name()); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Link(f.Name(), path)
}
