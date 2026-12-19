// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"strings"
)

func loginCommand() *Command {
	var (
		user, passFile string
		noSave, print  bool
	)
	return &Command{
		Name:  "login",
		Short: "sign in with a PostgreSQL role and remember the session",
		Usage: "--url https://host:8091 [--user NAME] [flags]",
		Ops:   []string{"login"},
		Long: "The password is read from --password-file ('-' is the standard input), from the environment variable\n" +
			"KINGRES_PASSWORD, or from a prompt on the terminal; it is never taken from an argument.\n" +
			"The session token is kept in the config file of the user (mode 0600) under the profile name, together with the\n" +
			"server address and the TLS settings, so that later commands need only the command. Use --ca-file for a\n" +
			"server whose certificate was not signed by a public CA, and --server-name when the address differs from the\n" +
			"name in the certificate.",
		Flags: func(fs *flag.FlagSet) {
			fs.StringVar(&user, "user", "", "PostgreSQL role (or KINGRES_USER; asked for on a terminal)")
			fs.StringVar(&passFile, "password-file", "", "file with the password on its first line ('-' is the standard input)")
			fs.BoolVar(&noSave, "no-save", false, "do not store the session in the config file")
			fs.BoolVar(&print, "print-token", false, "print the bearer token on the standard output (for a CI job: KINGRES_TOKEN=$(kingres-cli login --no-save --print-token ...))")
		},
		Run: func(c *Ctx, args []string) error {
			if len(args) != 0 {
				return usagef("login takes no arguments")
			}
			conn, err := c.connection(false)
			if err != nil {
				return err
			}
			conn.Token = ""
			if !strings.HasPrefix(conn.URL, "https://") && !isLoopback(conn.URL) {
				c.Infof("warning: %s is not https: the password and the token cross the network in clear text", conn.URL)
			}
			name := user
			if name == "" {
				name = c.App.env("KINGRES_USER")
			}
			if name == "" {
				if !c.App.terminal() {
					return usagef("no user name: use --user or KINGRES_USER")
				}
				fmt.Fprint(c.App.Stderr, "User: ")
				line, lerr := c.readLine()
				if lerr != nil {
					return exitf(ExitCanceled, "interrupted")
				}
				name = strings.TrimSpace(line)
			}
			if name == "" {
				return usagef("the user name is empty")
			}
			pass, err := c.readSecret(passFile, "KINGRES_PASSWORD", "password for "+name)
			if err != nil {
				return err
			}
			cl, err := NewClient(conn)
			if err != nil {
				return err
			}
			resp, err := cl.Call(c.Ctx, "login", Request{Body: map[string]any{"username": name, "password": pass, "issueToken": true}, NoAuth: true})
			if err != nil {
				return c.problem(err)
			}
			var sess map[string]any
			if err := resp.JSON(&sess); err != nil {
				return exitf(ExitFailure, "the answer of login is not JSON: %v", err)
			}
			token, _ := sess["token"].(string)
			if token == "" {
				return exitf(ExitFailure, "the server sent no token")
			}
			expires, _ := sess["expiresAt"].(string)
			if !noSave {
				cf, path, err := c.loadConfig()
				if err != nil {
					return err
				}
				pname := cf.ProfileName(c.G.Profile, c.App.env)
				// A relative path would name another file (or none) when a later command runs in another directory, as the
				// MCP client does with 'mcp serve': the profile keeps the absolute path.
				caFile := conn.CAFile
				if caFile != "" {
					if abs, err := filepath.Abs(caFile); err == nil {
						caFile = abs
					}
				}
				cf.Profiles[pname] = Profile{URL: conn.URL, CAFile: caFile, ServerName: conn.ServerName, Username: name, Token: token, ExpiresAt: expires}
				cf.Current = pname
				if err := cf.Save(path); err != nil {
					return err
				}
			}
			delete(sess, "token")
			delete(sess, "csrfToken")
			if print {
				fmt.Fprintln(c.Out(), token)
				return nil
			}
			if c.G.JSON {
				b, _ := json.Marshal(sess)
				writeJSON(c.Out(), b)
				return nil
			}
			fmt.Fprintf(c.Out(), "signed in as %s on %s (cluster %s) until %s\n", name, conn.URL, cell(sess["clusterName"], ""), expires)
			return nil
		},
	}
}

func logoutCommand() *Command {
	return &Command{
		Name:  "logout",
		Short: "end the session and forget the stored token",
		Usage: "",
		Ops:   []string{"logout"},
		Run: func(c *Ctx, args []string) error {
			cf, path, err := c.loadConfig()
			if err != nil {
				return err
			}
			conn, err := c.connection(false)
			if err != nil {
				return err
			}
			name := cf.ProfileName(c.G.Profile, c.App.env)
			// Only the session in use is ended. When it comes from KINGRES_TOKEN or --token-file and the profile holds another
			// one, the stored session is left alone (a script must not sign the operator out of the interactive profile).
			tokens := []string{conn.Token}
			keepStored := false
			if p, ok := cf.Profiles[name]; ok && p.Token != "" && p.Token != conn.Token {
				keepStored = true
			}
			var callErr error
			for _, tok := range tokens {
				if tok == "" {
					continue
				}
				one := conn
				one.Token = tok
				if cl, err := NewClient(one); err == nil {
					if _, err := cl.Call(c.Ctx, "logout", Request{}); err != nil {
						var ae *APIError
						// A session that is gone already is what we wanted.
						if !errors.As(err, &ae) || ae.Status != 401 {
							callErr = err
						}
					}
				}
			}
			if p, ok := cf.Profiles[name]; ok && p.Token != "" && !keepStored {
				p.Token, p.ExpiresAt = "", ""
				cf.Profiles[name] = p
				if err := cf.Save(path); err != nil {
					return err
				}
			}
			if callErr != nil {
				return fmt.Errorf("the token was removed, but the server could not end the session: %w", callErr)
			}
			if !c.G.JSON {
				fmt.Fprintln(c.Out(), "signed out")
				if keepStored {
					fmt.Fprintln(c.App.Stderr, "the token in use (KINGRES_TOKEN or --token-file) was ended; the session stored in the profile was left as it is")
				}
			}
			return nil
		},
	}
}
