package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bropines/tailshare"
	"tailscale.com/client/local"
)

type receiveRule struct {
	ID        string    `json:"id"`
	Profile   string    `json:"profile"`
	Self      string    `json:"self"`
	Peer      string    `json:"peer"`
	Pin       string    `json:"pin"`
	Kind      string    `json:"kind"`
	MaxBytes  int64     `json:"maxBytes"`
	Remaining int       `json:"remaining"`
	Expires   time.Time `json:"expires"`
}

func (r receiveRule) validLimits() bool {
	return r.Peer != "" && strings.TrimSpace(r.Peer) == r.Peer && !strings.HasPrefix(r.Peer, "lan:") &&
		(r.Kind == "file" || r.Kind == "image") && r.MaxBytes > 0 && r.MaxBytes <= 1<<40 && r.Remaining > 0 && r.Remaining <= 100
}

func parseRule(args []string) (receiveRule, error) {
	var r receiveRule
	fs := flag.NewFlagSet("rules create", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&r.Peer, "peer", "", "")
	fs.StringVar(&r.Kind, "kind", "", "")
	fs.Int64Var(&r.MaxBytes, "max-bytes", 0, "")
	fs.IntVar(&r.Remaining, "count", 1, "")
	ttl := fs.Duration("ttl", 0, "")
	accept := fs.Bool("accept", false, "")
	if fs.Parse(args) != nil || fs.NArg() != 0 || !*accept || !r.validLimits() || *ttl <= 0 || *ttl > 24*time.Hour {
		return receiveRule{}, errUsage
	}
	r.ID = rand.Text()
	r.Expires = time.Now().UTC().Add(*ttl)
	return r, nil
}

type ruleSet map[string]receiveRule

// Hold the lock only for a transaction. A waiting listener must allow removal.
func withRules(dir, profile string, edit func(ruleSet) error) (ruleSet, error) {
	root := filepath.Join(dir, "rules")
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	lock, err := lockInbox(root)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	path := filepath.Join(root, "rules.json")
	rules := make(ruleSet)
	b, err := os.ReadFile(path)
	if err == nil {
		if json.Unmarshal(b, &rules) != nil || rules == nil {
			return nil, errors.New("invalid receive rules")
		}
		for id, r := range rules {
			if id == "" || id != r.ID || r.Profile != profile || !validPin(r.Pin) || !validPin(r.Self) || !r.validLimits() || r.Expires.IsZero() || r.Expires.After(time.Now().Add(24*time.Hour)) {
				return nil, errors.New("invalid receive rule or mismatched profile")
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if edit == nil {
		return rules, nil
	}
	if err = edit(rules); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(root, ".rules-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(rules); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	return rules, os.Rename(f.Name(), path)
}

func rulePins(dir, id string) (string, string, error) {
	pins, err := openPins(dir)
	if err != nil {
		return "", "", err
	}
	p := pins.get(id)
	if p == "" {
		return "", "", tailshare.ErrUntrusted
	}
	cert, err := tailshare.LoadIdentity(filepath.Join(dir, "identity.pem"))
	if err != nil {
		return "", "", err
	}
	return p, tailshare.Fingerprint(cert), nil
}

type ruleKey struct{}

func checkRuleBinding(ctx context.Context, profile, id, pin, self string) error {
	r, ok := ctx.Value(ruleKey{}).(receiveRule)
	if !ok {
		return nil
	}
	if profile != r.Profile || id != r.Peer || pin != r.Pin || self != r.Self {
		return tailshare.ErrUntrusted
	}
	if !time.Now().Before(r.Expires) {
		return tailshare.ErrExpired
	}
	return ctx.Err()
}

// Commit before Accept. A lost receipt, crash or failed transfer cannot
// silently extend consent. An obsolete listener cannot spend a changed rule.
func consumeRule(ctx context.Context) error {
	r, ok := ctx.Value(ruleKey{}).(receiveRule)
	if !ok {
		return nil
	}
	dir, err := configDir(r.Profile)
	if err != nil {
		return err
	}
	_, err = withRules(dir, r.Profile, func(rs ruleSet) error {
		if rs[r.ID] != r {
			return tailshare.ErrRejected
		}
		pin, self, err := rulePins(dir, r.Peer)
		if err != nil {
			return err
		}
		if err = checkRuleBinding(ctx, r.Profile, r.Peer, pin, self); err != nil {
			return err
		}
		r.Remaining--
		if r.Remaining == 0 {
			delete(rs, r.ID)
		} else {
			rs[r.ID] = r
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !time.Now().Before(r.Expires) {
		return tailshare.ErrExpired
	}
	return ctx.Err()
}

func runRules(ctx context.Context, args []string) error {
	return rulesCLI(ctx, &local.Client{}, args, os.Stdout, os.Stderr)
}

func rulesCLI(ctx context.Context, api localAPI, args []string, out, diag io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}
	var r receiveRule
	var err error
	switch args[0] {
	case "create":
		r, err = parseRule(args[1:])
		if err != nil {
			return err
		}
	case "run", "remove":
		if len(args) != 2 || args[1] == "" {
			return errUsage
		}
	case "list":
		if len(args) != 1 {
			return errUsage
		}
	default:
		return errUsage
	}
	init, cancel := context.WithTimeout(ctx, 5*time.Second)
	st, err := api.Status(init)
	cancel()
	if err != nil {
		return err
	}
	profile, _, err := current(st)
	if err != nil {
		return err
	}
	dir, err := configDir(profile)
	if err != nil {
		return err
	}
	var edit func(ruleSet) error
	switch args[0] {
	case "create":
		if _, err = peer(st, r.Peer); err != nil {
			return err
		}
		r.Profile = profile
		r.Pin, r.Self, err = rulePins(dir, r.Peer)
		if err != nil {
			return err
		}
		edit = func(rs ruleSet) error { rs[r.ID] = r; return nil }
	case "remove":
		edit = func(rs ruleSet) error {
			if _, ok := rs[args[1]]; !ok {
				return errors.New("unknown receive rule")
			}
			delete(rs, args[1])
			return nil
		}
	}
	rs, err := withRules(dir, profile, edit)
	if err != nil {
		return err
	}
	switch args[0] {
	case "create":
		return json.NewEncoder(out).Encode(r)
	case "run":
		r, ok := rs[args[1]]
		if !ok {
			return errors.New("unknown receive rule")
		}
		ttl := time.Until(r.Expires)
		if ttl <= 0 {
			return tailshare.ErrExpired
		}
		ctx, cancel := context.WithDeadline(context.WithValue(ctx, ruleKey{}, r), r.Expires)
		defer cancel()
		return oneShot(ctx, api, "receive", []string{"--accept", "--peer", r.Peer, "--kind", r.Kind, "--max-bytes", strconv.FormatInt(r.MaxBytes, 10), "--timeout", ttl.String()}, nil, out, diag)
	default:
		return json.NewEncoder(out).Encode(rs)
	}
}
