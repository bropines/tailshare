package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/bropines/tailshare"
	"github.com/bropines/tailshare/acl"
	"github.com/bropines/tailshare/lan"
)

const noACL = `{"version":1,"default":"ask","devices":{}}`

func readACL(path string, optional bool) ([]byte, error) {
	info, err := os.Lstat(path)
	if optional && os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > acl.MaxSize {
		return nil, errors.New("ACL must be a regular file up to 128 KiB")
	}
	f, _, err := openChecked(path, info)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, acl.MaxSize+1))
	if err != nil {
		return nil, err
	}
	if len(b) > acl.MaxSize || int64(len(b)) != info.Size() {
		return nil, errors.New("ACL changed during read")
	}
	return b, nil
}

// Recheck the file even when its size and timestamp did not change. Only
// parsed policies are cached. A malformed policy must never restore access.
func profileACL(dir string) func(tailshare.AccessRequest) bool {
	path := filepath.Join(dir, "acl.json")
	type cached struct {
		digest [32]byte
		policy *acl.Policy
	}
	var last atomic.Pointer[cached]
	return func(r tailshare.AccessRequest) bool {
		b, err := readACL(path, true)
		if err != nil {
			return false
		}
		if b == nil {
			return true
		}
		sum := sha256.Sum256(b)
		c := last.Load()
		if c == nil || c.digest != sum {
			p, err := acl.Parse(b)
			if err != nil {
				return false
			}
			c = &cached{sum, p}
			last.Store(c)
		}
		return c.policy.Allow(r)
	}
}

func applyACL(dir string, b []byte) error {
	if _, err := acl.Parse(b); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".acl-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, "acl.json"))
}

func aclOperation(dir, action, path, digest string, out io.Writer) error {
	if action == "show" {
		path = filepath.Join(dir, "acl.json")
	}
	b, err := readACL(path, action == "show")
	if err != nil {
		return err
	}
	if b == nil {
		b = []byte(noACL)
	}
	if _, err := acl.Parse(b); err != nil {
		return err
	}
	sum := fmt.Sprintf("%x", sha256.Sum256(b))
	switch action {
	case "apply":
		if digest != sum {
			return errors.New("ACL checksum mismatch. Review the file again. / Сверьте файл ACL заново.")
		}
		if err := editACL(dir, func([]byte) ([]byte, error) { return b, nil }); err != nil {
			return err
		}
	case "show", "check":
	default:
		return errUsage
	}
	return json.NewEncoder(out).Encode(struct {
		Policy json.RawMessage `json:"policy"`
		SHA    string          `json:"sha256"`
	}{b, sum})
}

func aclCLI(ctx context.Context, api localAPI, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}
	fs := flag.NewFlagSet("acl", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	ip := fs.String("lan", "", "")
	digest := fs.String("sha256", "", "")
	if fs.Parse(args[1:]) != nil {
		return errUsage
	}
	if *ip == "" {
		explicit := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "lan" {
				explicit = true
			}
		})
		if explicit {
			return errUsage
		}
	}
	switch args[0] {
	case "check":
		if fs.NArg() != 1 || fs.NFlag() != 0 {
			return errUsage
		}
		return aclOperation("", "check", fs.Arg(0), "", out)
	case "show":
		if fs.NArg() != 0 || *digest != "" {
			return errUsage
		}
	case "apply":
		if fs.NArg() != 1 || !validPin(*digest) {
			return errUsage
		}
	default:
		return errUsage
	}
	var profile string
	if *ip != "" {
		if _, err := lan.Open(*ip); err != nil {
			return err
		}
		profile = lanProfile(*ip)
	} else {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		st, err := api.Status(ctx)
		if err != nil {
			return err
		}
		profile, _, err = current(st)
		if err != nil {
			return err
		}
	}
	dir, err := configDir(profile)
	if err != nil {
		return err
	}
	return aclOperation(dir, args[0], fs.Arg(0), *digest, out)
}

func aclTools() []toolSpec {
	path := toolField{"file", "file", "Policy JSON", "Файл правил JSON", "", false}
	var result []toolSpec
	add := func(id, en, ru, help, desc string, fields ...toolField) {
		result = append(result, toolSpec{id, "Access control", "Права доступа", en, ru, help, desc, append([]toolField{}, fields...), true, false})
	}
	add("acl-show", "Active policy", "Текущие права", "View this profile’s effective policy.", "Показать действующие правила профиля.")
	add("acl-check", "Review policy", "Проверить правила", "Read the entire policy file before applying it. Copy its SHA-256 from the result.", "Прочитайте весь файл перед применением. Скопируйте SHA-256 из результата.", path)
	add("acl-apply", "Replace policy", "Заменить правила", "Replaces all access restrictions for the current profile. Pairing and consent remain required.", "Заменяет все ограничения текущего профиля. Сопряжение и согласие по-прежнему обязательны.", path, textField("sha256", "Reviewed SHA-256", "Проверенный SHA-256"))
	add("acl-device", "Set device permissions", "Настроить права устройства", "Replaces this device’s rule. Empty lists deny. Use comma-separated file, image, batch, text, link, stream or wifi. Empty size uses profile limits.", "Заменяет правило устройства. Пустой список запрещает передачу. Через запятую укажите file, image, batch, text, link, stream или wifi. Без размера действуют лимиты профиля.",
		toolField{"peer", "peer", "Paired device", "Сопряжённое устройство", "", false},
		toolField{"receive", "text", "Receive kinds", "Что принимать", "", true},
		toolField{"send", "text", "Send kinds", "Что отправлять", "", true},
		toolField{"limit", "number", "Maximum MiB", "Лимит, МиБ", "", true},
		toolField{"folder", "text", "Drive root to publish (* for all)", "Имя папки Drive для публикации (* для всех)", "", true},
		switchField("readDrive", "Read remote Drive", "Читать удалённый Drive"))
	return result
}

// A device edit replaces only the selected entry. A profile lock serializes
// read/modify/write with imports from other desktop processes.
func editACL(dir string, update func([]byte) ([]byte, error)) error {
	root := filepath.Join(dir, "acl-lock")
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	l, err := lockInbox(root)
	if err != nil {
		return err
	}
	defer l.Close()
	path := filepath.Join(dir, "acl.json")
	b, err := readACL(path, true)
	if err != nil {
		return err
	}
	if b == nil {
		b = []byte(noACL)
	}
	b, err = update(b)
	if err != nil {
		return err
	}
	return applyACL(dir, b)
}

func setDeviceACL(s *guiSession, c uiCommand, out io.Writer) error {
	o := c.Options
	peer := o["peer"]
	if !validPin(c.FP) || s.pins.get(peer) != c.FP {
		return tailshare.ErrUntrusted
	}
	rule := map[string]any{"pin": c.FP, "readDrive": o["readDrive"] == "true"}
	for _, k := range []string{"send", "receive"} {
		if o[k] != "" {
			parts := strings.Split(o[k], ",")
			for i, v := range parts {
				parts[i] = strings.TrimSpace(v)
			}
			rule[k] = parts
		}
	}
	if o["folder"] != "" {
		rule["drive"] = map[string]string{o["folder"]: "read"}
	}
	if o["limit"] != "" {
		n, err := strconv.ParseInt(o["limit"], 10, 32)
		if err != nil || n < 1 || n > 1<<20 {
			return errUsage
		}
		rule["maxBytes"] = n << 20
	}
	entry, err := json.Marshal(rule)
	if err != nil {
		return err
	}
	err = editACL(s.dir, func(data []byte) ([]byte, error) {
		if _, err := acl.Parse(data); err != nil {
			return nil, err
		}
		var spec struct {
			Version int                        `json:"version"`
			Default string                     `json:"default"`
			Devices map[string]json.RawMessage `json:"devices"`
		}
		if err := json.Unmarshal(data, &spec); err != nil {
			return nil, err
		}
		spec.Devices[peer] = entry
		return json.MarshalIndent(spec, "", "  ")
	})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, string(entry))
	return err
}
