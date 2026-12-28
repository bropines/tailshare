package lan

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/netip"
	"strings"
	"time"
	"unicode"
)

const discoveryPort = 28117

// Peer is a hint, never a source of trust. ID always comes from the packet source.
type Peer struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
}

const requestPrefix = "tailshare-discover-v1 "
const packetSize = 256

type announcement struct {
	Nonce       string `json:"tailshare_v1"`
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
}

func validHex(s string, n int) bool {
	if len(s) != n || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
func clean(s string) string {
	var b strings.Builder
	for _, r := range s {
		if !unicode.IsPrint(r) || b.Len() >= 48 {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
func (a *Adapter) parseAnnouncement(data []byte, ip netip.Addr, nonce string) (Peer, bool) {
	var reply announcement
	if !a.valid(ip) || len(data) > packetSize || json.Unmarshal(data, &reply) != nil || reply.Nonce != nonce || !validHex(reply.Fingerprint, 64) {
		return Peer{}, false
	}
	return Peer{ID: "lan:" + ip.String(), Name: clean(reply.Name), Fingerprint: reply.Fingerprint}, true
}
func (a *Adapter) socket() (*net.UDPConn, error) {
	return net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(a.subnet.Addr(), 0)))
}

// Discover sends one directed broadcast and accepts at most 32 unique replies.
func (a *Adapter) Discover(ctx context.Context) ([]Peer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c, err := a.socket()
	if err != nil {
		return nil, err
	}
	defer c.Close()
	defer context.AfterFunc(ctx, func() { c.Close() })()
	if err := c.SetDeadline(time.Now().Add(time.Second)); err != nil {
		return nil, err
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	nonce := hex.EncodeToString(raw[:])
	var buf [packetSize + 1]byte
	copy(buf[:], requestPrefix+nonce)
	if _, err = c.WriteToUDPAddrPort(buf[:packetSize], netip.AddrPortFrom(a.broadcast, discoveryPort)); err != nil {
		return nil, err
	}
	peers := []Peer{}
	seen := map[string]bool{}
	for i := 0; i < 128 && len(peers) < 32; i++ {
		n, source, err := c.ReadFromUDPAddrPort(buf[:])
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if e, ok := err.(net.Error); ok && e.Timeout() {
				break
			}
			return nil, err
		}
		if p, ok := a.parseAnnouncement(buf[:n], source.Addr(), nonce); ok && !seen[p.ID] {
			seen[p.ID] = true
			peers = append(peers, p)
		}
	}
	return peers, nil
}

// Respond receives directed broadcasts. A unicast response is sent only
// to the selected subnet, using the explicitly selected interface address.
func (a *Adapter) Respond(ctx context.Context, name, fingerprint string) error {
	if !validHex(fingerprint, 64) {
		return errAddress
	}
	rx, err := net.ListenUDP("udp4", &net.UDPAddr{Port: discoveryPort})
	if err != nil {
		return err
	}
	defer rx.Close()
	defer context.AfterFunc(ctx, func() { rx.Close() })()
	tx, err := a.socket()
	if err != nil {
		return err
	}
	defer tx.Close()
	defer context.AfterFunc(ctx, func() { tx.Close() })()
	var buf [packetSize + 1]byte
	var next time.Time
	for {
		n, source, err := rx.ReadFromUDPAddrPort(buf[:])
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if n != packetSize || !a.valid(source.Addr()) || source.Port() < 1024 || time.Now().Before(next) || !strings.HasPrefix(string(buf[:n]), requestPrefix) {
			continue
		}
		nonce := string(buf[len(requestPrefix) : len(requestPrefix)+32])
		if !validHex(nonce, 32) {
			continue
		}
		next = time.Now().Add(125 * time.Millisecond)
		data, _ := json.Marshal(announcement{nonce, clean(name), fingerprint})
		if len(data) <= packetSize && ctx.Err() == nil {
			_, _ = tx.WriteToUDPAddrPort(data, source)
		}
	}
}
