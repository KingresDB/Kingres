// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package hostfacts

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil { //nolint:gosec // test file
		t.Fatal(err)
	}
}

func statOf(fi FileInfo, err error) func(string) (FileInfo, error) {
	return func(string) (FileInfo, error) { return fi, err }
}

func TestKeytabStates(t *testing.T) {
	reg := os.FileMode(0o640)
	cases := []struct {
		name string
		fi   FileInfo
		err  error
		read bool
		want string
	}{
		{"missing", FileInfo{}, os.ErrNotExist, true, api.FileMissing},
		{"cannot be judged", FileInfo{}, errors.New("io"), true, api.FileUnknown},
		{"a directory", FileInfo{IsDir: true, Mode: os.ModeDir | 0o755}, nil, true, api.FileMissing},
		{"empty", FileInfo{Mode: reg, Size: 0}, nil, true, api.FileEmpty},
		{"owned by a user", FileInfo{Mode: reg, Size: 100, UID: 1000}, nil, true, api.FileWrongOwner},
		{"world readable", FileInfo{Mode: 0o644, Size: 100}, nil, true, api.FileTooOpen},
		{"group writable", FileInfo{Mode: 0o660, Size: 100}, nil, true, api.FileTooOpen},
		{"owner execute", FileInfo{Mode: 0o740, Size: 100}, nil, true, api.FileTooOpen},
		{"the service cannot read it", FileInfo{Mode: reg, Size: 100, GID: 100}, nil, false, api.FileNotReadable},
		{"root 0640 in the service group", FileInfo{Mode: reg, Size: 100, GID: 100}, nil, true, api.FileOK},
		{"root 0640 in another group", FileInfo{Mode: reg, Size: 100, GID: 0}, nil, true, api.FileTooOpen},
		{"root 0440 in another group", FileInfo{Mode: 0o440, Size: 100, GID: 4}, nil, true, api.FileTooOpen},
		{"root 0600 in another group: no group may read it", FileInfo{Mode: 0o600, Size: 100, GID: 4}, nil, true, api.FileOK},
		{"root 0600", FileInfo{Mode: 0o600, Size: 100}, nil, true, api.FileOK},
		{"root 0440 in the service group", FileInfo{Mode: 0o440, Size: 100, GID: 100}, nil, true, api.FileOK},
		{"a link", FileInfo{Mode: os.ModeSymlink | 0o777, Size: 10}, nil, true, api.FileMissing},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			read := c.read
			r := Reader{Stat: statOf(c.fi, c.err), CanRead: func(string) bool { return read }, ServiceGID: func() int { return 100 }}
			got := r.KeytabState()
			if got.State != c.want || got.Path != KeytabPath {
				t.Fatalf("%+v, want %s", got, c.want)
			}
		})
	}
}

func TestKeytabIsNeverRead(t *testing.T) {
	// the check opens the file for the right to read it and closes it; its content is not asked for. A keytab with content that would fail a parse is ok.
	p := filepath.Join(t.TempDir(), "krb5.keytab")
	write(t, p, "secret key material")
	r := Reader{Keytab: p, Stat: statOf(FileInfo{Mode: 0o640, Size: 19}, nil), ServiceGID: func() int { return 0 }}
	if got := r.KeytabState(); got.State != api.FileOK {
		t.Fatalf("%+v", got)
	}
	if got := (Reader{Keytab: p, Stat: statOf(FileInfo{Mode: 0o640, Size: 19}, nil), CanRead: func(string) bool { return false }, ServiceGID: func() int { return 0 }}).KeytabState(); got.State != api.FileNotReadable {
		t.Fatalf("%+v", got)
	}
}

func TestPamStates(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "kingres")
	r := Reader{Pam: p}
	if got := r.PamState(); got.State != api.FileMissing {
		t.Fatalf("%+v", got)
	}
	write(t, p, "# KingresDB: denies everything until the administrator edits it\nauth     required  pam_deny.so\naccount  required  pam_deny.so\n")
	if got := r.PamState(); got.State != api.FileDefault {
		t.Fatalf("%+v", got)
	}
	write(t, p, "account required pam_deny.so\n\nauth required pam_deny.so # comment\n")
	if got := r.PamState(); got.State != api.FileDefault {
		t.Fatalf("order and comments do not matter: %+v", got)
	}
	for _, text := range []string{"auth required pam_deny.so\n", "auth sufficient pam_sss.so\naccount required pam_sss.so\n", "auth required pam_deny.so\naccount required pam_deny.so\nauth sufficient pam_permit.so\n", ""} {
		write(t, p, text)
		if got := r.PamState(); got.State != api.FileModified {
			t.Fatalf("%q: %+v", text, got)
		}
	}
}

func TestLdapTLSPrecedence(t *testing.T) {
	dir := t.TempDir()
	sys := filepath.Join(dir, "ldap.conf")
	home := filepath.Join(dir, "home")
	env := map[string]string{}
	r := Reader{LdapConfs: []string{sys}, Home: home, Getenv: func(k string) string { return env[k] }}
	// nothing set: the library demands a valid certificate
	if got := r.LdapTLS(); !got.Verified || got.Request != "demand" || got.Source != "default" {
		t.Fatalf("%+v", got)
	}
	write(t, sys, "URI ldaps://x\nTLS_CACERT /etc/ssl/ca.pem\nTLS_REQCERT never\n")
	if got := r.LdapTLS(); got.Verified || got.Request != "never" || got.Source != "ldap.conf" {
		t.Fatalf("%+v", got)
	}
	// the key is case-insensitive and the last line wins
	write(t, sys, "tls_reqcert allow\nTLS_REQCERT   Demand\n")
	if got := r.LdapTLS(); !got.Verified || got.Request != "demand" {
		t.Fatalf("%+v", got)
	}
	for v, ok := range map[string]bool{"never": false, "allow": false, "try": false, "demand": true, "hard": true} {
		write(t, sys, "TLS_REQCERT "+v+"\n")
		if got := r.LdapTLS(); got.Verified != ok || got.Request != v {
			t.Fatalf("%s: %+v", v, got)
		}
	}
	// the file of the service user wins over the system file
	write(t, sys, "TLS_REQCERT demand\n")
	write(t, filepath.Join(home, ".ldaprc"), "TLS_REQCERT never\n")
	if got := r.LdapTLS(); got.Verified || got.Source != ".ldaprc" {
		t.Fatalf("%+v", got)
	}
	// and the environment of the service wins over both
	env["LDAPTLS_REQCERT"] = "Hard"
	if got := r.LdapTLS(); !got.Verified || got.Request != "hard" || got.Source != "LDAPTLS_REQCERT" {
		t.Fatalf("%+v", got)
	}
	env["LDAPTLS_REQCERT"] = "allow"
	if got := r.LdapTLS(); got.Verified || got.Source != "LDAPTLS_REQCERT" {
		t.Fatalf("%+v", got)
	}
	// a relative LDAPRC is ignored, an absolute one is read
	delete(env, "LDAPTLS_REQCERT")
	rc := filepath.Join(dir, "rc")
	write(t, rc, "TLS_REQCERT try\n")
	env["LDAPRC"] = "rc"
	if got := r.LdapTLS(); got.Request == "try" {
		t.Fatalf("a relative LDAPRC was read: %+v", got)
	}
	env["LDAPRC"] = rc
	if got := r.LdapTLS(); got.Verified || got.Request != "try" {
		t.Fatalf("%+v", got)
	}
}

func TestPackagesAndBuildOptions(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	r := Reader{BinDir: bin, Stat: statOf(FileInfo{}, os.ErrNotExist)}
	st := r.Read()
	if len(st.Packages) != 0 || st.BuildOptions != (api.ServerBuildOptions{}) || st.Keytab.State != api.FileMissing {
		t.Fatalf("an installation without the files: %+v", st)
	}
	write(t, filepath.Join(root, "share", "BUILD-OPTIONS"), "gssapi=enabled\nldap=enabled\npam=enabled\nplpython=enabled\nplperl=enabled\nllvm=enabled\n")
	write(t, filepath.Join(root, "share", "packages", "plpython.json"), `{"name":"plpython","version":"0.3.0+pg18-1","files":[]}`)
	write(t, filepath.Join(root, "share", "packages", "jit.json"), `{"name":"jit","version":"0.3.0+pg18-1"}`)
	write(t, filepath.Join(root, "share", "packages", "plperl.json"), `{"name":"someone-else","version":"1"}`) // the name must match the file
	write(t, filepath.Join(root, "share", "packages", "evil.json"), `{"name":"evil","version":"1"}`)           // not a package of the release
	write(t, filepath.Join(root, "share", "packages", "plperl.txt"), `{"name":"plperl","version":"1"}`)
	st = r.Read()
	if !st.BuildOptions.GSSAPI || !st.BuildOptions.LDAP || !st.BuildOptions.PAM || !st.BuildOptions.PLPython || !st.BuildOptions.PLPerl || !st.BuildOptions.JIT {
		t.Fatalf("%+v", st.BuildOptions)
	}
	if len(st.Packages) != 2 || st.Packages[0].Name != "jit" || st.Packages[1].Name != "plpython" || st.Packages[1].Version != "0.3.0+pg18-1" {
		t.Fatalf("%+v", st.Packages)
	}
	if (Reader{}).Packages() == nil {
		t.Fatal("the list is never null")
	}
}

// Every source of the setting is read (design 4.3a A.9): the system file, the file that LDAPCONF names, ldaprc and .ldaprc of the service user, the file that LDAPRC
// names, ldaprc in the data directory of an instance (a backend runs with it as its current directory) and the variable LDAPTLS_REQCERT. For each of them a value of
// never, allow or try is unverified, and demand verifies.
func TestLdapTLSEverySource(t *testing.T) {
	for _, v := range []string{"never", "allow", "try"} {
		for _, src := range []string{"system", "LDAPCONF", "home ldaprc", "home .ldaprc", "LDAPRC", "data ldaprc", "data .ldaprc", "LDAPTLS_REQCERT"} {
			dir := t.TempDir()
			sys := filepath.Join(dir, "sys.conf")
			home, data := filepath.Join(dir, "home"), filepath.Join(dir, "data")
			env := map[string]string{}
			r := Reader{LdapConfs: []string{sys}, Home: home, Dirs: func() []string { return []string{data} }, Getenv: func(k string) string { return env[k] }}
			set := func(val string) {
				line := "TLS_REQCERT " + val + "\n"
				switch src {
				case "system":
					write(t, sys, line)
				case "LDAPCONF":
					p := filepath.Join(dir, "other.conf")
					write(t, p, line)
					env["LDAPCONF"] = p
				case "home ldaprc":
					write(t, filepath.Join(home, "ldaprc"), line)
				case "home .ldaprc":
					write(t, filepath.Join(home, ".ldaprc"), line)
				case "LDAPRC":
					p := filepath.Join(dir, "rc")
					write(t, p, line)
					env["LDAPRC"] = p
				case "data ldaprc":
					write(t, filepath.Join(data, "ldaprc"), line)
				case "data .ldaprc":
					write(t, filepath.Join(data, ".ldaprc"), line)
				case "LDAPTLS_REQCERT":
					env["LDAPTLS_REQCERT"] = val
				}
			}
			set(v)
			if got := r.LdapTLS(); got.Verified || got.Request != v {
				t.Errorf("%s %s: %+v", src, v, got)
			}
			set("demand")
			if got := r.LdapTLS(); !got.Verified || got.Request != "demand" {
				t.Errorf("%s demand: %+v", src, got)
			}
		}
	}
}

// A file that exists and cannot be read is not "nothing set": it is unverified with the request "unreadable", which the caller turns into a reject only when it
// repeats; a value of the environment decides over it.
func TestLdapTLSUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	if err := os.MkdirAll(filepath.Join(data, "ldaprc"), 0o755); err != nil { // a directory where the file should be: it exists and cannot be read
		t.Fatal(err)
	}
	env := map[string]string{}
	r := Reader{LdapConfs: []string{filepath.Join(dir, "none.conf")}, Home: filepath.Join(dir, "home"), Dirs: func() []string { return []string{data} }, Getenv: func(k string) string { return env[k] }}
	got := r.LdapTLS()
	if got.Verified || got.Request != "unreadable" || !strings.Contains(got.Source, "ldaprc") {
		t.Fatalf("%+v", got)
	}
	env["LDAPTLS_REQCERT"] = "demand"
	if got := r.LdapTLS(); !got.Verified {
		t.Fatalf("%+v", got)
	}
}

// The package of change data capture installs under /opt/kingres-cdc and ships its record there; the capability gate of phase 25 (ops.hasCdcPackage) can only see it
// when the reader lists it. A record whose name differs from its file name, or a file of another name in that directory, is ignored like in the share directory.
func TestPackagesListsTheCdcPackage(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	cdc := filepath.Join(t.TempDir(), "share", "packages")
	r := Reader{BinDir: bin, CdcDir: cdc}
	if got := r.Packages(); len(got) != 0 {
		t.Fatalf("no record, no package: %+v", got)
	}
	write(t, filepath.Join(root, "share", "packages", "jit.json"), `{"name":"jit","version":"0.5.3+pg18-1"}`)
	write(t, filepath.Join(cdc, "kingres-cdc.json"), `{"name":"kingres-cdc","version":"0.5.3+pg18-1","files":[]}`)
	write(t, filepath.Join(cdc, "plpython.json"), `{"name":"plpython","version":"1"}`) // only the cdc package is read from this directory
	got := r.Packages()
	if len(got) != 2 || got[0].Name != "jit" || got[1].Name != api.PackageCDC || got[1].Version != "0.5.3+pg18-1" {
		t.Fatalf("%+v", got)
	}
	write(t, filepath.Join(cdc, "kingres-cdc.json"), `{"name":"other","version":"1"}`)
	if got := r.Packages(); len(got) != 1 || got[0].Name != "jit" {
		t.Fatalf("a record of another name counted: %+v", got)
	}
	// without a binary directory the cdc package is still found (a server whose installation cannot be located)
	write(t, filepath.Join(cdc, "kingres-cdc.json"), `{"name":"kingres-cdc","version":"2"}`)
	if got := (Reader{CdcDir: cdc}).Packages(); len(got) != 1 || got[0].Name != api.PackageCDC {
		t.Fatalf("%+v", got)
	}
}
