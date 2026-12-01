// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package secretstore keeps the secrets that the control plane must hand to a server process, first of all the bind password of an LDAP rule (phase 16, design
// 4.3a). It is a new store, modelled on the anchor credential store and not a reuse of it: one sealed file per slot, two slots per secret (the active one that the
// render uses, and the staged one that waits for the activation), a key per server that the server makes itself, and a tuple inside the authenticated data that says
// where the secret may be sent. The store never writes a secret anywhere but its own files and never returns one except to the caller that opens the active slot.
package secretstore

import (
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
)

// Password is a secret value. It prints as [redacted] with every verb and in JSON; Reveal gives the text to the one place that needs it.
type Password struct{ v string }

// NewPassword wraps a value.
func NewPassword(v string) Password { return Password{v: v} }

// Reveal returns the text.
func (p Password) Reveal() string { return p.v }

// String, GoString and MarshalJSON hide the value.
func (Password) String() string               { return "[redacted]" }
func (Password) GoString() string             { return "[redacted]" }
func (Password) MarshalJSON() ([]byte, error) { return []byte(`"[redacted]"`), nil }
func (Password) MarshalText() ([]byte, error) { return []byte("[redacted]"), nil }
func (p Password) Equal(o Password) bool      { return p.v == o.v }

// UnmarshalJSON reads the one request member that carries a password. It accepts a JSON string only; a decode error never repeats the value.
func (p *Password) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return errors.New("the password must be a string")
	}
	p.v = s
	return nil
}

// Tuple says where a secret may be sent (design 4.3a A.2): the reference, the directory servers, the scheme, the port, startTls and the bind and base DNs. The
// filter, the attribute, the prefix and the suffix are not part of it: they decide which entry is found, not where the password goes.
type Tuple struct {
	SecretID string
	Servers  []string
	Scheme   string // ldap or ldaps
	Port     int    // 0 takes the default of the scheme
	StartTLS bool
	BindDN   string
	BaseDN   string
}

var idRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Errors.
var (
	ErrBadID           = errors.New("secretstore: the name of a secret is 1 to 64 letters, digits, - and _")
	ErrBadTuple        = errors.New("secretstore: the tuple is not valid")
	ErrNotFound        = errors.New("secretstore: no such secret")
	ErrUnreadable      = errors.New("secretstore: the secret cannot be opened")
	ErrKeyLost         = errors.New("secretstore: the key is missing and sealed files exist")
	ErrOlderGeneration = errors.New("secretstore: the generation is not above the ones that exist")
	ErrTupleChange     = errors.New("secretstore: a reference never changes its tuple; use a new reference name")
	ErrTombstoned      = errors.New("secretstore: the secret was deleted and this generation is not above the deletion")
	ErrNothingStaged   = errors.New("secretstore: no staged generation matches")
)

// ValidID reports whether the name is a safe name of a secret.
func ValidID(id string) bool { return idRE.MatchString(id) }

// Canonical is the one text of a tuple that is compared and authenticated: the id, the servers lower-cased in their order, the scheme, the port with the default
// made explicit, startTls, bindDn and baseDn. The DNs are exact text.
func (t Tuple) Canonical() (string, error) {
	if !ValidID(t.SecretID) {
		return "", ErrBadID
	}
	if len(t.Servers) == 0 || len(t.Servers) > 8 {
		return "", ErrBadTuple
	}
	scheme := t.Scheme
	if scheme == "" {
		scheme = "ldaps"
		if t.StartTLS {
			scheme = "ldap"
		}
	}
	if scheme != "ldap" && scheme != "ldaps" {
		return "", ErrBadTuple
	}
	port := t.Port
	if port == 0 {
		port = 636
		if scheme == "ldap" {
			port = 389
		}
	}
	if port < 1 || port > 65535 || t.BindDN == "" {
		return "", ErrBadTuple
	}
	servers := make([]string, len(t.Servers))
	for i, h := range t.Servers {
		if h == "" || strings.ContainsAny(h, " \t\r\n\x00\"") {
			return "", ErrBadTuple
		}
		servers[i] = strings.ToLower(h)
	}
	if strings.ContainsAny(t.BindDN+t.BaseDN, "\x00\r\n") {
		return "", ErrBadTuple
	}
	// A length-prefixed text, so that no member can shift into the next one.
	var b strings.Builder
	put := func(s string) { b.WriteString(strconv.Itoa(len(s))); b.WriteByte(':'); b.WriteString(s) }
	put(t.SecretID)
	put(strings.Join(servers, ","))
	put(scheme)
	put(strconv.Itoa(port))
	put(strconv.FormatBool(t.StartTLS))
	put(t.BindDN)
	put(t.BaseDN)
	return b.String(), nil
}
