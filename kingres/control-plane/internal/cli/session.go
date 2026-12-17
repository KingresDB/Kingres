// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf16"
)

// loadConfig reads the config file once.
func (c *Ctx) loadConfig() (*ConfigFile, string, error) {
	if c.cfg != nil {
		return c.cfg, c.cfgPath, nil
	}
	path, err := ConfigPath(c.G.Config, c.App.env)
	if err != nil {
		return nil, "", err
	}
	cf, err := LoadConfig(path)
	if err != nil {
		return nil, "", err
	}
	c.cfg, c.cfgPath = cf, path
	return cf, path, nil
}

// pick returns the first non-empty value: the flag, the environment, the profile.
func (c *Ctx) pick(flagValue, envName, stored string) string {
	if flagValue != "" {
		return flagValue
	}
	if v := c.App.env(envName); v != "" {
		return v
	}
	return stored
}

// connection resolves where to connect and with which token. The token of a
// stored login is used only for the server it was issued by (a token is valid
// on the server that issued it, and must not be sent anywhere else).
func (c *Ctx) connection(needToken bool) (Conn, error) {
	cf, _, err := c.loadConfig()
	if err != nil {
		return Conn{}, err
	}
	name := cf.ProfileName(c.G.Profile, c.App.env)
	p := cf.Profiles[name]
	url := c.pick(c.G.URL, "KINGRES_URL", p.URL)
	// The CA and the server name of a profile belong to its server: another address gets none of them.
	var storedCA, storedName string
	if p.URL != "" && sameServer(p.URL, url) {
		storedCA, storedName = p.CAFile, p.ServerName
	}
	conn := Conn{
		URL:          url,
		CAFile:       c.pick(c.G.CAFile, "KINGRES_CA_FILE", storedCA),
		ServerName:   c.pick(c.G.ServerName, "KINGRES_SERVER_NAME", storedName),
		Retries:      c.G.Retry,
		Timeout:      c.G.Timeout,
		StallTimeout: c.G.StallTimeout,
		UserAgent:    "kingres-cli/" + Version,
		Transport:    c.App.Transport,
		Sleep:        c.App.Sleep,
		Log:          func(format string, a ...any) { c.Infof(format, a...) },
	}
	if conn.URL == "" {
		return Conn{}, usagef("no server: give --url (or KINGRES_URL), or sign in once with 'kingres-cli login --url https://host:8091'")
	}
	switch {
	case c.G.TokenFile != "":
		f, err := os.Open(c.G.TokenFile)
		if err != nil {
			return Conn{}, exitf(ExitFailure, "token file: %v", err)
		}
		b, err := io.ReadAll(io.LimitReader(f, 64<<10+1))
		_ = f.Close()
		if err != nil {
			return Conn{}, exitf(ExitFailure, "token file: %v", err)
		}
		if len(b) > 64<<10 {
			return Conn{}, exitf(ExitFailure, "token file: %s is larger than 64 KiB, it is not a token", c.G.TokenFile)
		}
		conn.Token = strings.TrimSpace(secretText(b))
	case c.App.env("KINGRES_TOKEN") != "":
		conn.Token = strings.TrimSpace(c.App.env("KINGRES_TOKEN"))
	case p.Token != "" && sameServer(p.URL, conn.URL):
		if p.ExpiresAt != "" {
			if t, err := time.Parse(time.RFC3339, p.ExpiresAt); err == nil && !t.After(c.App.now()) {
				if needToken {
					return Conn{}, exitf(ExitAuth, "the login of profile %q expired at %s: run 'kingres-cli login'", name, p.ExpiresAt)
				}
			} else {
				conn.Token = p.Token
			}
		} else {
			conn.Token = p.Token
		}
	}
	return conn, nil
}

func (a *App) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func sameServer(a, b string) bool {
	ua, err1 := url.Parse(a)
	ub, err2 := url.Parse(b)
	if err1 != nil || err2 != nil {
		return false
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Host, ub.Host)
}

// Client returns the client of this run.
func (c *Ctx) Client() (*Client, error) {
	if c.client != nil {
		return c.client, nil
	}
	conn, err := c.connection(true)
	if err != nil {
		return nil, err
	}
	cl, err := NewClient(conn)
	if err != nil {
		return nil, err
	}
	c.client, c.conn = cl, conn
	return cl, nil
}

// Call makes a call on the context of the run.
func (c *Ctx) Call(id string, r Request) (*Response, error) {
	cl, err := c.Client()
	if err != nil {
		return nil, err
	}
	return cl.Call(c.Ctx, id, r)
}

// readSecret reads a secret from, in this order: a file (path "-" is the
// standard input), the environment variable, a prompt on the terminal. A
// secret is never taken from an argument, so it is not in the process list
// or in the shell history.
func (c *Ctx) readSecret(file, envName, prompt string) (string, error) {
	return c.readSecretMode(file, envName, prompt, false)
}

// readSecretMode is readSecret; strict refuses a file whose mode is wider than 0600, checked on the file that was opened (one open, then fstat: a path that is
// replaced between a check and the open cannot change what is read).
func (c *Ctx) readSecretMode(file, envName, prompt string, strict bool) (string, error) {
	if file != "" {
		var r io.Reader
		if file == "-" {
			r = c.App.Stdin
		} else {
			f, err := os.Open(file) //nolint:gosec // the operator names the file
			if err != nil {
				return "", exitf(ExitFailure, "%v", err)
			}
			defer f.Close()
			if strict {
				if err := checkSecretFileInfo(f, file); err != nil {
					return "", err
				}
			}
			r = f
		}
		line, err := bufio.NewReader(io.LimitReader(r, 64<<10)).ReadString('\n')
		if err != nil && err != io.EOF {
			return "", exitf(ExitFailure, "reading the secret: %v", err)
		}
		line = strings.TrimRight(secretText([]byte(line)), "\r\n")
		if line == "" {
			return "", usagef("the secret in %s is empty", file)
		}
		return line, nil
	}
	if v := c.App.env(envName); v != "" {
		return v, nil
	}
	if !c.App.terminal() || c.App.ReadPassword == nil {
		return "", usagef("no %s: use a file (--...-file, '-' for standard input), the environment variable %s, or run in a terminal to be asked", prompt, envName)
	}
	v, err := c.App.ReadPassword(c.Ctx, prompt+": ", c.App.Stderr)
	if err != nil {
		return "", exitf(ExitCanceled, "reading the %s: %v", prompt, err)
	}
	if v == "" {
		return "", usagef("the %s is empty", prompt)
	}
	return v, nil
}

// confirm asks a yes/no question unless --yes is given; without a terminal and
// without --yes it refuses.
func (c *Ctx) confirm(what string) error {
	if c.G.Yes {
		return nil
	}
	if !c.App.terminal() {
		return usagef("this will %s; repeat it with --yes to confirm", what)
	}
	fmt.Fprintf(c.App.Stderr, "This will %s. Continue? [y/N] ", what)
	line, err := c.readLine()
	if err != nil {
		return exitf(ExitCanceled, "interrupted")
	}
	if a := strings.ToLower(strings.TrimSpace(line)); a == "y" || a == "yes" {
		return nil
	}
	return exitf(ExitCanceled, "not confirmed")
}

// confirmOrWarn is confirm for the commands that asked nothing before release 0.5.2: with a terminal it asks, and
// without a terminal and without --yes it goes on and prints one warning line, because a script that ran them
// must not break in a patch release. From release 0.6.0 it will refuse like confirm.
func (c *Ctx) confirmOrWarn(what string) error {
	if c.G.Yes || c.App.terminal() {
		return c.confirm(what)
	}
	fmt.Fprintf(c.App.Stderr, "warning: this will %s; it runs without a question because it is not run in a terminal, but from release 0.6.0 it will need --yes\n", what)
	return nil
}

// readLine reads one line of the standard input; an interrupt (Ctrl-C) ends the wait for it.
func (c *Ctx) readLine() (string, error) {
	type res struct {
		s   string
		err error
	}
	ch := make(chan res, 1)
	go func() {
		s, err := bufio.NewReader(c.App.Stdin).ReadString('\n')
		if err == io.EOF {
			err = nil
		}
		ch <- res{s, err}
	}()
	select {
	case r := <-ch:
		return r.s, r.err
	case <-c.Ctx.Done():
		return "", c.Ctx.Err()
	}
}

func isLoopback(u string) bool {
	p, err := url.Parse(u)
	if err != nil {
		return false
	}
	h := p.Hostname()
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

var _ = context.Background

// secretText is the text of a secret file without the byte order mark that Windows editors and PowerShell 5.1 write
// at its start (it would be taken for a part of the password). A file in UTF-16 (PowerShell 5.1 '>' writes it) is
// read as its text too.
func secretText(b []byte) string {
	switch {
	case len(b) >= 3 && b[0] == 0xef && b[1] == 0xbb && b[2] == 0xbf:
		return string(b[3:])
	case len(b) >= 2 && b[0] == 0xff && b[1] == 0xfe:
		return utf16Text(b[2:], false)
	case len(b) >= 2 && b[0] == 0xfe && b[1] == 0xff:
		return utf16Text(b[2:], true)
	}
	return string(b)
}

func utf16Text(b []byte, bigEndian bool) string {
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		if bigEndian {
			u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
		} else {
			u = append(u, uint16(b[i+1])<<8|uint16(b[i]))
		}
	}
	return string(utf16.Decode(u))
}
