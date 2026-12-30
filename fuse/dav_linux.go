package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var errBridge = errors.New("invalid or unavailable TailShare drive bridge")
var endpoint = regexp.MustCompile(`^http://127\.0\.0\.1:([1-9][0-9]{0,4})/([A-Za-z0-9_-]{43})/$`)

type bridge struct {
	base   string
	client *http.Client
	life   context.Context
}

// Consume exactly the line written by serveCatalog. Never return parse or HTTP
// errors to the CLI, since those can include the capability URL.
func connect(parent context.Context, in *bufio.Reader) (*bridge, context.CancelFunc, error) {
	line, err := in.ReadSlice('\n')
	var msg struct{ URL, TTL string }
	if err != nil || json.Unmarshal(line, &msg) != nil {
		return nil, nil, errBridge
	}
	m := endpoint.FindStringSubmatch(msg.URL)
	ttl, err := time.ParseDuration(msg.TTL)
	if len(m) != 3 || err != nil || ttl <= 0 || ttl > 24*time.Hour {
		return nil, nil, errBridge
	}
	if _, err = strconv.ParseUint(m[1], 10, 16); err != nil {
		return nil, nil, errBridge
	}
	if _, err = base64.RawURLEncoding.Strict().DecodeString(m[2]); err != nil {
		return nil, nil, errBridge
	}
	life, cancel := context.WithTimeout(parent, ttl)
	c := &http.Client{
		Transport:     &http.Transport{Proxy: nil, DisableCompression: true, MaxConnsPerHost: 2, MaxResponseHeaderBytes: 16384, IdleConnTimeout: 10 * time.Second},
		Timeout:       time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &bridge{msg.URL, c, life}, cancel, nil
}

func (b *bridge) request(ctx context.Context, method, path string, headers http.Header, consume func(*http.Response) error) error {
	if b.life.Err() != nil {
		return errBridge
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(b.life, cancel)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, method, b.base+(&url.URL{Path: path}).EscapedPath(), nil)
	if err != nil {
		return errBridge
	}
	req.Header = headers
	resp, err := b.client.Do(req)
	if err != nil {
		return errBridge
	}
	defer resp.Body.Close()
	return consume(resp)
}

type entry struct {
	path string
	dir  bool
	size int64
}

func (b *bridge) list(ctx context.Context, path string) ([]entry, error) {
	var rows []entry
	err := b.request(ctx, "PROPFIND", path, http.Header{"Depth": {"1"}}, func(resp *http.Response) error {
		if resp.StatusCode != 207 {
			return errBridge
		}
		const limit = 16 << 20
		body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil || len(body) > limit {
			return errBridge
		}
		var doc struct {
			XMLName xml.Name `xml:"DAV: multistatus"`
			Items   []struct {
				Href       string    `xml:"DAV: href"`
				Status     string    `xml:"propstat>status"`
				Collection *struct{} `xml:"propstat>prop>resourcetype>collection"`
				Length     *int64    `xml:"propstat>prop>getcontentlength"`
			} `xml:"DAV: response"`
		}
		if xml.Unmarshal(body, &doc) != nil {
			return errBridge
		}
		u, _ := url.Parse(b.base)
		seen := map[string]bool{}
		for _, item := range doc.Items {
			decoded, err := url.PathUnescape(item.Href)
			child, ok := strings.CutPrefix(decoded, u.Path+path)
			dir := item.Collection != nil
			if err != nil || !ok || item.Status != "HTTP/1.1 200 OK" {
				return errBridge
			}
			if child == "" && dir && !seen[""] {
				seen[""] = true
				continue
			}
			if dir {
				child, ok = strings.CutSuffix(child, "/")
				if !ok {
					return errBridge
				}
			}
			if seen[child] || child == "" || child == "." || child == ".." || len(child) > 255 || strings.ContainsAny(child, "/\\") || !utf8.ValidString(child) || strings.IndexFunc(child, unicode.IsControl) >= 0 {
				return errBridge
			}
			seen[child] = true
			row := entry{path: path + child, dir: dir}
			if dir {
				row.path += "/"
			} else {
				if item.Length == nil || *item.Length < 0 {
					return errBridge
				}
				row.size = *item.Length
			}
			rows = append(rows, row)
		}
		if !seen[""] {
			return errBridge
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func (b *bridge) read(ctx context.Context, e entry, buf []byte, off int64) (int, error) {
	if off < 0 || e.dir || b.life.Err() != nil {
		return 0, errBridge
	}
	if off >= e.size || len(buf) == 0 {
		return 0, nil
	}
	n := min(int64(len(buf)), e.size-off)
	span := fmt.Sprintf("%d-%d", off, off+n-1)
	err := b.request(ctx, "GET", e.path, http.Header{"Range": {"bytes=" + span}}, func(resp *http.Response) error {
		if resp.StatusCode != 206 || resp.ContentLength != n || resp.Header.Get("Content-Range") != fmt.Sprintf("bytes %s/%d", span, e.size) || resp.Header.Get("Content-Encoding") != "" {
			return errBridge
		}
		if _, err := io.ReadFull(resp.Body, buf[:n]); err != nil {
			return errBridge
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return int(n), nil
}
