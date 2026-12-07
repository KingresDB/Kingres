// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// HBAOptions are the options of a rule whose method needs them (phase 16, section 4.1). Which members are valid depends on the method; renderRule refuses
// the others.
type HBAOptions struct {
	// gss
	IncludeRealm *bool
	KrbRealm     string
	Map          string
	// ldap
	Scheme          string // ldap or ldaps (ldaps when empty and StartTLS is off)
	Servers         []string
	Port            int
	StartTLS        bool
	Prefix, Suffix  string
	BaseDN          string
	SearchAttribute string
	SearchFilter    string
	// BindDN and BindPasswordRef are the service account of a search and bind and the reference of its stored password (design 4.3a): only together, never one alone.
	BindDN          string
	BindPasswordRef string
}

// IsZero reports whether no option is set.
func (o *HBAOptions) IsZero() bool {
	if o == nil {
		return true
	}
	return o.IncludeRealm == nil && o.KrbRealm == "" && o.Map == "" && o.Scheme == "" && len(o.Servers) == 0 && o.Port == 0 && !o.StartTLS &&
		o.Prefix == "" && o.Suffix == "" && o.BaseDN == "" && o.SearchAttribute == "" && o.SearchFilter == "" && o.BindDN == "" && o.BindPasswordRef == ""
}

var (
	realmRE      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,254}$`)
	ldapHostRE   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	ldapAttrRE   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,63}$`)
	maxFreeValue = 1024
)

// hbaValue quotes a free text value of a rule (a prefix, a suffix, a base DN, a filter). In the tokeniser of hba.c a double quote inside a quoted token is
// written twice, a # inside quotes is not a comment and a comma is kept; none of that is relied on: the value may not contain a double quote, a backslash or
// any control character, so that no version of PostgreSQL can read it as the end of a token or of a line, or as another option. A distinguished name that needs
// a backslash escape cannot be used (the guide says so).
func hbaValue(what, v string, allowEmpty bool) (string, error) {
	if v == "" && !allowEmpty {
		return "", invalid("%s must not be empty", what)
	}
	if !utf8.ValidString(v) || len(v) > maxFreeValue {
		return "", invalid("%s is not UTF-8 text of at most %d bytes", what, maxFreeValue)
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == '"' || r == '\\' || r == 0x2028 || r == 0x2029 {
			return "", invalid("%s contains a character that the access file cannot carry (a double quote, a backslash or a control character)", what)
		}
	}
	return `"` + v + `"`, nil
}

// methodOptions renders the options that follow the method on the line (with a leading space each), validated for the method. Methods without options
// refuse any.
func methodOptions(method string, o *HBAOptions, res SecretResolver) (string, error) {
	switch method {
	case "gss":
		return gssOptions(o)
	case "ldap":
		return ldapOptions(o, res)
	case "pam":
		if !o.IsZero() {
			return "", invalid("the method pam takes no options (the service is always %s)", PamService)
		}
		return " pamservice=" + PamService, nil
	case "cert":
		// The map of a cert rule is the field Map of the rule itself (older callers); options are not used.
		if !o.IsZero() {
			return "", invalid("the method cert takes no options")
		}
		return "", nil
	}
	if !o.IsZero() {
		return "", invalid("the method %s takes no options", trunc(method))
	}
	return "", nil
}

func gssOptions(o *HBAOptions) (string, error) {
	var sb strings.Builder
	if o == nil {
		o = &HBAOptions{}
	}
	if o.Scheme != "" || len(o.Servers) > 0 || o.Port != 0 || o.StartTLS || o.Prefix != "" || o.Suffix != "" || o.BaseDN != "" || o.SearchAttribute != "" || o.SearchFilter != "" {
		return "", invalid("the method gss takes includeRealm and krbRealm only")
	}
	// A map of pg_ident.conf is refused for gss until user-defined maps exist: the maps of the file are the product's own (kingres_proxy maps the operating
	// system user of the service to every role, kingres_standby the replication user), and a rule that named one would let a Kerberos principal borrow that
	// mapping. With no map, include_realm=0 would trust a principal of ANY realm, so it needs krbRealm.
	if o.Map != "" {
		return "", invalid("the method gss does not take a map: the maps of pg_ident.conf are not managed by the control plane (use krbRealm with includeRealm false)")
	}
	if o.IncludeRealm != nil && !*o.IncludeRealm && o.KrbRealm == "" {
		return "", invalid("the method gss with includeRealm false needs krbRealm: without it a principal of any realm is accepted under the same role name")
	}
	if o.IncludeRealm != nil {
		sb.WriteString(" include_realm=" + map[bool]string{true: "1", false: "0"}[*o.IncludeRealm])
	}
	if o.KrbRealm != "" {
		if !realmRE.MatchString(o.KrbRealm) {
			return "", invalid("krbRealm %q is not a realm name", trunc(o.KrbRealm))
		}
		sb.WriteString(` krb_realm="` + o.KrbRealm + `"`)
	}
	return sb.String(), nil
}

func ldapOptions(o *HBAOptions, res SecretResolver) (string, error) {
	if o == nil {
		return "", invalid("the method ldap needs its options (servers, and a simple bind or a search)")
	}
	if o.IncludeRealm != nil || o.KrbRealm != "" || o.Map != "" {
		return "", invalid("the method ldap does not take includeRealm, krbRealm or map")
	}
	if len(o.Servers) == 0 || len(o.Servers) > 8 {
		return "", invalid("the method ldap needs one to eight servers")
	}
	for _, h := range o.Servers {
		if !ldapHostRE.MatchString(h) {
			return "", invalid("the directory server %q is not a host name or an address", trunc(h))
		}
	}
	scheme := o.Scheme
	switch scheme {
	case "":
		scheme = "ldaps"
		if o.StartTLS {
			scheme = "ldap"
		}
	case "ldap", "ldaps":
	default:
		return "", invalid("scheme %q must be ldap or ldaps", trunc(scheme))
	}
	// TLS to the directory is required: the password reaches it from here, and plain ldap would send it in clear.
	switch {
	case scheme == "ldaps" && o.StartTLS:
		return "", invalid("startTls cannot be used with the scheme ldaps (PostgreSQL refuses both)")
	case scheme == "ldap" && !o.StartTLS:
		return "", invalid("the method ldap needs the scheme ldaps or startTls: a plain connection to the directory is refused")
	}
	if o.Port < 0 || o.Port > 65535 {
		return "", invalid("port %d is out of range", o.Port)
	}
	if (o.BindDN == "") != (o.BindPasswordRef == "") {
		return "", invalid("bindDn and bindPasswordRef are accepted only together")
	}
	simple := o.Prefix != "" || o.Suffix != ""
	search := o.BaseDN != "" || o.SearchAttribute != "" || o.SearchFilter != "" || o.BindDN != ""
	switch {
	case simple && search:
		return "", invalid("simple bind (prefix, suffix) and search and bind (baseDn, searchAttribute, searchFilter) cannot be mixed")
	case !simple && !search:
		return "", invalid("the method ldap needs prefix or suffix (simple bind) or baseDn (search and bind)")
	case search && o.BaseDN == "":
		return "", invalid("search and bind needs baseDn")
	case o.SearchAttribute != "" && o.SearchFilter != "":
		return "", invalid("searchAttribute and searchFilter cannot be used together")
	case o.SearchFilter != "" && !hasUsername(o.SearchFilter):
		return "", invalid("searchFilter must contain $username at least once and at most %d times", maxUsernameInFilter)
	}
	var sb strings.Builder
	sb.WriteString(` ldapserver="` + strings.Join(o.Servers, " ") + `"`)
	sb.WriteString(" ldapscheme=" + scheme)
	if o.StartTLS {
		sb.WriteString(" ldaptls=1")
	}
	if o.Port != 0 {
		sb.WriteString(" ldapport=" + strconv.Itoa(o.Port))
	}
	add := func(name, what, v string) error {
		q, err := hbaValue(what, v, false)
		if err != nil {
			return err
		}
		sb.WriteString(" " + name + "=" + q)
		return nil
	}
	if o.Prefix != "" {
		if err := add("ldapprefix", "prefix", o.Prefix); err != nil {
			return "", err
		}
	}
	if o.Suffix != "" {
		if err := add("ldapsuffix", "suffix", o.Suffix); err != nil {
			return "", err
		}
	}
	if o.BaseDN != "" {
		if err := add("ldapbasedn", "baseDn", o.BaseDN); err != nil {
			return "", err
		}
	}
	if o.SearchAttribute != "" {
		if !ldapAttrRE.MatchString(o.SearchAttribute) {
			return "", invalid("searchAttribute %q is not an attribute name", trunc(o.SearchAttribute))
		}
		sb.WriteString(` ldapsearchattribute="` + o.SearchAttribute + `"`)
	}
	if o.SearchFilter != "" {
		if err := add("ldapsearchfilter", "searchFilter", o.SearchFilter); err != nil {
			return "", err
		}
	}
	if o.BindDN != "" {
		if err := add("ldapbinddn", "bindDn", o.BindDN); err != nil {
			return "", err
		}
		if res != nil { // a real render: the password of the active slot, only when it is the secret of exactly this tuple
			if !secretstore.StoredPasswordAvailable() {
				return "", errSecretUnavailable // never written while the stored password is held out
			}
			tuple, err := res.tuple(o, scheme)
			if err != nil {
				return "", err
			}
			// Release 0.3.1: the file never carries the password. It carries the reference that the library kingres_ldap_password turns into the password at
			// login (ldap_password_hook): the name of the secret and the digest of its tuple (docs/design/ldap-password-hook-0.3.1.md).
			sb.WriteString(` ldapbindpasswd="` + secretstore.HookMarker(o.BindPasswordRef, tuple) + `"`)
		}
	}
	return sb.String(), nil
}

// UnavailableRules returns the positions (from 0) of the rules whose method the build lacks.
func UnavailableRules(rules []HBARule, caps BuildOptions) []int {
	var out []int
	for i, r := range rules {
		if ExternalMethod(r.Method) && !caps.HasMethod(r.Method) {
			out = append(out, i)
		}
	}
	return out
}

// ruleType validates the connection type against the method and the TLS requirement.
func ruleType(typ, method string, tlsRequired bool) error {
	switch typ {
	case "hostssl":
	case "host", "hostnossl":
		if tlsRequired {
			return invalid("type %s is not allowed while TLS is required", typ)
		}
		if ExternalMethod(method) {
			return invalid("the method %s needs an encrypted connection: use the type hostssl", method)
		}
	case "hostgssenc":
		if method != "gss" {
			return invalid("the type hostgssenc is valid for the method gss only")
		}
	default:
		return invalid("unknown connection type %q", trunc(typ))
	}
	return nil
}

// SecretResolver gives, for a reference, the canonical tuple and the password of the active slot of this server (design 4.3a). An error means that there is no usable
// secret here: missing, unreadable, or stale.
type SecretResolver func(ref string) (tuple, password string, err error)

// errSecretUnavailable makes the renderer write a reject line for the rule.
var errSecretUnavailable = errors.New("the stored bind password is not usable on this server")

// tuple returns the canonical tuple of the secret, only when the secret of the reference is the secret of exactly this tuple and has a password (checked here on
// every server, from the authenticated data of the sealed file, and not at the leader only). The password itself is not kept: the file gets a reference to it.
func (r SecretResolver) tuple(o *HBAOptions, scheme string) (string, error) {
	if !secretstore.StoredPasswordAvailable() {
		return "", errSecretUnavailable // the gate is closed: nothing that names a secret is written (secretstore/gate.go)
	}
	tuple, pw, err := r(o.BindPasswordRef)
	if err != nil || pw == "" {
		return "", errSecretUnavailable
	}
	want, err := secretstore.Tuple{SecretID: o.BindPasswordRef, Servers: o.Servers, Scheme: scheme, Port: o.Port, StartTLS: o.StartTLS, BindDN: o.BindDN, BaseDN: o.BaseDN}.Canonical()
	if err != nil || want != tuple {
		return "", errSecretUnavailable
	}
	return tuple, nil
}

// maxUsernameInFilter is the most that a search filter may name $username (design 4.3a A.6, finding F6).
const maxUsernameInFilter = 8

func hasUsername(filter string) bool {
	n := strings.Count(filter, "$username")
	return n >= 1 && n <= maxUsernameInFilter
}

// HBAValueAllowed says whether the access file can carry the text as one quoted value (the rules of hbaValue: UTF-8, at most 1024 bytes, no double quote, backslash,
// control character, C1 control or line or paragraph separator). The stored bind password uses it, so that a write the file cannot carry is refused at the request and
// can never turn the rules that use it into reject rules on every server.
func HBAValueAllowed(v string) bool {
	_, err := hbaValue("the value", v, true)
	return err == nil
}
