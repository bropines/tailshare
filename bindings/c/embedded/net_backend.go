// SPDX-License-Identifier: BSD-3-Clause
package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"time"
)

type networkConfig struct {
	ListPeers          bool   `json:"list_peers,omitempty"`
	Mode               string `json:"mode"`
	Hostname           string `json:"hostname,omitempty"`
	ControlURL         string `json:"control_url,omitempty"`
	AllowCustomControl bool   `json:"allow_custom_control,omitempty"`
	AuthKeyFile        string `json:"auth_key_file,omitempty"`
	Ephemeral          bool   `json:"ephemeral,omitempty"`
}

type networkBackend struct {
	peers    func(int) result
	dial     func(context.Context, string) (net.Conn, error)
	identify func(context.Context, net.Conn) (string, error)
	listen   func(string) (net.Listener, error)
	secret   func(os.FileInfo) bool
	status   func() any
	close    func() error
}

// Only the optional Full build installs a provider. Unknown modes always
// fail closed, including an explicit Tailscale request in Lite.
var openTSNet func(*instance, *networkConfig, string) int

func (s *instance) initNetwork(c *networkConfig, dir string) int {
	if c == nil {
		return ok
	}
	if c.Mode != "tsnet" || openTSNet == nil {
		return invalid
	}
	return openTSNet(s, c, dir)
}
func (s *instance) closeNetwork() {
	if s.network != nil {
		_ = s.network.close()
	}
}
func (s *instance) networkSecret(st os.FileInfo) bool {
	if st == nil {
		return true
	}
	if s.dir != "" {
		key, err := os.Lstat(filepath.Join(s.dir, "tsnet.auth"))
		if !os.IsNotExist(err) && (err != nil || os.SameFile(st, key)) {
			return true
		}
	}
	return s.network != nil && s.network.secret(st)
}
func (s *instance) netStatus() any {
	if s.network != nil {
		return s.network.status()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.login != nil {
		return *s.login
	}
	return map[string]string{"mode": "tcp"}
}
func (s *instance) dialNetwork(ctx context.Context, address string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if s.network != nil {
		return s.network.dial(ctx, address)
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp", address)
}
func (s *instance) listenNetwork(address string) (net.Listener, error) {
	if s.network != nil {
		return s.network.listen(address)
	}
	return net.Listen("tcp", address)
}

type networkLogin struct {
	Mode    string `json:"mode"`
	Ready   bool   `json:"ready"`
	Pending bool   `json:"pending"`
	URL     string `json:"login_url,omitempty"`
	Self    any    `json:"self,omitempty"`
}

type loginRequest struct {
	Op                 string `json:"op"`
	Hostname           string `json:"hostname,omitempty"`
	ControlURL         string `json:"control_url,omitempty"`
	AllowCustomControl bool   `json:"allow_custom_control,omitempty"`
}

var loginTSNet func(context.Context, string, loginRequest, func(string)) any

func (s *instance) networkLogin(data []byte) result {
	var r loginRequest
	if loginTSNet == nil || s.network != nil || len(s.peers) != 0 || s.address != "" || !decode(data, &r) || r.Op != "network_login" {
		return result{Code: "invalid"}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return result{Code: "closed"}
	}
	if s.login != nil {
		return result{Code: "busy"}
	}
	s.login = &networkLogin{Mode: "tsnet", Pending: true}
	s.workers.Go(func() {
		ctx, cancel := context.WithTimeout(s.ctx, 2*time.Minute)
		defer cancel()
		self := loginTSNet(ctx, s.dir, r, func(url string) { s.mu.Lock(); s.login.URL = url; s.mu.Unlock() })
		s.mu.Lock()
		*s.login = networkLogin{Mode: "tsnet", Ready: self != nil, Self: self}
		s.mu.Unlock()
	})
	return result{Code: "ok"}
}
