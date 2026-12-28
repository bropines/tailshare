package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type pinStore struct {
	mu   sync.RWMutex
	path string
	pins map[string]string
}

func validPin(pin string) bool {
	raw, err := hex.DecodeString(pin)
	return err == nil && len(raw) == 32 && pin == strings.ToLower(pin)
}

func openPins(dir string) (*pinStore, error) {
	p := &pinStore{path: filepath.Join(dir, "pins.json"), pins: make(map[string]string)}
	contents, err := os.ReadFile(p.path)
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(contents, &p.pins); err != nil || p.pins == nil {
		return nil, errors.New("invalid trust store")
	}
	for id, pin := range p.pins {
		if id == "" || !validPin(pin) {
			return nil, errors.New("invalid trust entry")
		}
	}
	return p, nil
}

func (p *pinStore) get(id string) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.pins[id]
}

func (p *pinStore) update(id, pin string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if id == "" || (pin != "" && !validPin(pin)) {
		return errors.New("expected peer ID and full SHA-256 fingerprint")
	}
	if pin != "" && p.pins[id] != "" && p.pins[id] != pin {
		return errors.New("pin conflict, unpin first")
	}
	next := make(map[string]string, len(p.pins)+1)
	for k, v := range p.pins {
		if pin != "" && k != id && v == pin {
			return errors.New("fingerprint already belongs to another peer")
		}
		if k != id {
			next[k] = v
		}
	}
	if pin != "" {
		next[id] = pin
	}
	f, err := os.CreateTemp(filepath.Dir(p.path), ".pins-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(next)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(f.Name(), p.path); err != nil {
		return err
	}
	p.pins = next
	return nil
}
