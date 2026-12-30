package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/bropines/tailshare"
)

type settings struct {
	QUIC        bool              `json:"quic,omitempty"`
	Prehash     bool              `json:"prehash,omitempty"`
	RAM         int64             `json:"ram,omitempty"`
	Disk        int64             `json:"disk,omitempty"`
	Prefetch    bool              `json:"prefetch,omitempty"`
	Compression bool              `json:"compression,omitempty"`
	Eco         bool              `json:"eco,omitempty"`
	AutoNetwork string            `json:"autoNetwork,omitempty"`
	Quota       int64             `json:"quota"`
	Rate        int64             `json:"rate"`
	Streams     int               `json:"streams,omitempty"`
	Apps        map[string]string `json:"apps,omitempty"`
}

func (s settings) validate() error {
	if s.RAM < 0 || s.RAM > 512 || s.Disk < 0 || s.Disk > 65536 {
		return errors.New("invalid cache limits")
	}
	if s.Streams < 0 || s.Streams > tailshare.StreamLimit {
		return fmt.Errorf("Укажите максимум от 1 до %d потоков или 0 для автоподбора", tailshare.StreamLimit)
	}
	if s.Quota < 1<<20 || s.Quota > 8<<40 || s.Rate < 0 || s.Rate > 1<<40 || (s.Rate != 0 && s.Rate < 64<<10) {
		return errors.New("Квота от 1 МиБ до 8 ТиБ, скорость от 64 КиБ/с до 1 ТиБ/с или 0 без ограничения")
	}
	return nil
}
func loadSettings(dir string) (settings, error) {
	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if errors.Is(err, os.ErrNotExist) {
		return settings{Quota: 8 << 30}, nil
	}
	var s settings
	if err != nil {
		return s, err
	}
	if err = json.Unmarshal(data, &s); err != nil {
		return s, err
	}
	return s, s.validate()
}
func (s settings) save(dir string) error {
	if err := s.validate(); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".settings-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(s)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, "settings.json"))
}
