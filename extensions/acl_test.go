// SPDX-License-Identifier: BSD-3-Clause

package extensions

import (
	"fmt"
	"strings"
	"testing"
)

const row = `{"principal":"alice","id":"example.status","version":1,"permission":"read.status"}`

func policy(rows ...string) string {
	return `{"version":1,"default":"deny","grants":[` + strings.Join(rows, ",") + `]}`
}

func TestStartupPolicy(t *testing.T) {
	r := New(nil)
	c := testCapability()
	if err := r.Register(c); err != nil {
		t.Fatal(err)
	}
	doc := []byte(policy(row, strings.Replace(row, "alice", "bob", 1)))
	if err := r.LoadACL(doc); err != nil {
		t.Fatal(err)
	}
	for _, principal := range []string{"alice", "bob"} {
		list, err := r.Bind(principal).List(t.Context())
		if err != nil || len(list) != 1 || list[0].ID != c.ID || list[0].Version != c.Version {
			t.Fatal(principal, list, err)
		}
		r.Revoke(principal)
	}
	if err := r.LoadACL(doc); err != ErrBusy {
		t.Fatal("reloaded after revoke", err)
	}
	for _, before := range []string{"bind", "grant", "empty"} {
		r := New(nil)
		if err := r.Register(c); err != nil {
			t.Fatal(err)
		}
		switch before {
		case "bind":
			r.Bind("bob")
		case "grant":
			if err := r.Grant("bob", c.ID, 1, c.Permission); err != nil {
				t.Fatal(err)
			}
			r.Revoke("bob")
		case "empty":
			if err := r.LoadACL([]byte(policy())); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.LoadACL(doc); err != ErrBusy {
			t.Fatal(before, err)
		}
	}
}

func TestInvalidPolicyIsAtomic(t *testing.T) {
	bob := strings.Replace(row, "alice", "bob", 1)
	bad := []string{
		"", "null", "{}", `{"version":1,"default":"deny","grants":null}`,
		policy(row, row), policy(row, "null"), policy(row) + "{}", policy(row) + "x",
		strings.Replace(policy(row), "deny", "allow", 1),
		strings.Replace(policy(row), "default", "Default", 1),
		strings.Replace(policy(row), "1", `1,"\u0076ersion":1`, 1),
		strings.Replace(policy(row), "1", `1,"other":2`, 1),
		strings.Repeat(" ", MaxACLBytes) + policy(row),
	}
	for old, s := range map[string]string{
		"principal": "Principal", "bob": "*", "id": "ID", "status": "unknown", "read.status": "read.*", "permission": "Permission", "1": "2",
		`"bob"`: `"bob","\u0070rincipal":"bob"`, `"example.status"`: `null`,
	} {
		bad = append(bad, policy(row, strings.Replace(bob, old, s, 1)))
	}
	bad = append(bad, policy(row, strings.Replace(bob, "read.status", "wrong", 1)))
	many := []string{row}
	for i := range maxPrincipals {
		many = append(many, strings.Replace(bob, "bob", fmt.Sprintf("peer%d", i), 1))
	}
	bad = append(bad, policy(many...))
	for i, s := range bad {
		r := New(nil)
		if err := r.Register(testCapability()); err != nil {
			t.Fatal(err)
		}
		if err := r.LoadACL([]byte(s)); err == nil {
			t.Fatal("accepted", i)
		}
		if len(r.principals) != 0 {
			t.Fatal("partial grant", i)
		}
		if err := r.LoadACL([]byte(policy(row))); err != nil {
			t.Fatal("retry", i, err)
		}
	}
}
