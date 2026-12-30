// SPDX-License-Identifier: BSD-3-Clause

package extensions

import (
	"bytes"
	"encoding/json"
	"io"
	"unicode/utf8"
)

const MaxACLBytes = 128 << 10

// LoadACL installs a single local startup policy after Register and before
// Grant or Bind. Invalid data grants nothing. Use a fresh registry to reload.
func (r *Registry) LoadACL(data []byte) error {
	if len(data) == 0 || len(data) > MaxACLBytes || !utf8.Valid(data) {
		return ErrInvalid
	}
	// Check duplicate keys (including escaped aliases) before decoding maps.
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if !validJSONValue(dec, 0) {
		return ErrInvalid
	}
	if _, err := dec.Token(); err != io.EOF {
		return ErrInvalid
	}
	var doc map[string]json.RawMessage
	var fallback string
	var grants []map[string]json.RawMessage
	if json.Unmarshal(data, &doc) != nil || len(doc) != 3 ||
		string(doc["version"]) != "1" || json.Unmarshal(doc["default"], &fallback) != nil || fallback != "deny" ||
		json.Unmarshal(doc["grants"], &grants) != nil || grants == nil || len(grants) > 512 {
		return ErrInvalid
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.aclStarted {
		return ErrBusy
	}
	// Existing capability definitions are immutable under r.mu. Build the
	// grant table privately so concurrent Bind can never see a partial policy.
	staged := New(r.consent)
	staged.entries = r.entries
	for _, row := range grants {
		var principal, id, permission string
		var version int
		if len(row) != 4 || json.Unmarshal(row["principal"], &principal) != nil ||
			json.Unmarshal(row["id"], &id) != nil || json.Unmarshal(row["permission"], &permission) != nil ||
			json.Unmarshal(row["version"], &version) != nil || !validPrincipal(principal) || !validID(id) || !validID(permission) || version < 1 || version > 65535 {
			return ErrInvalid
		}
		if p := staged.principals[principal]; p != nil && p.grants[key{id, version}] != nil {
			return ErrInvalid
		}
		if err := staged.Grant(principal, id, version, permission); err != nil {
			return err
		}
	}
	r.principals = staged.principals
	r.aclStarted = true
	return nil
}
