// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command kingres-cdc-fetch-drivers is the init container of the sidecar of change data capture on Kubernetes (design
// cdc-kubernetes.md, section 4, option b).  It reads the list of JDBC drivers that the cluster's resource names (kind, https URL,
// SHA-256, optional login for a private mirror), downloads each file, REFUSES a file whose SHA-256 differs from the one in the
// resource (nothing is written and the container fails, so the pod does not start: the choice is fail closed), and hands each
// accepted file to kingres-cdc-driver, which checks that it is a ZIP, never loads it and records name, size, digest and version in
// the manifest that the runner compares at every start.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// maxDriverBytes bounds one download: the largest driver of the trials (ojdbc11) is about 7 MiB.
const maxDriverBytes = 64 << 20

// Driver is one entry of the list; the chart and the operator write the list as JSON from cdc.drivers.
type Driver struct {
	Kind   string `json:"kind"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	// AuthDir is a directory with the files username and password (a mounted Secret); empty for a public file.
	AuthDir string `json:"authDir,omitempty"`
}

func validate(d Driver) error {
	switch d.Kind {
	case "oracle", "db2", "mysql":
	default:
		return fmt.Errorf("kind %q is not oracle, db2 or mysql", d.Kind)
	}
	u, err := url.Parse(d.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("%s: the URL must be an https URL", d.Kind)
	}
	if u.User != nil {
		return fmt.Errorf("%s: the URL must not carry a login (use authSecret)", d.Kind)
	}
	if len(d.SHA256) != 64 || strings.Trim(d.SHA256, "0123456789abcdefABCDEF") != "" {
		return fmt.Errorf("%s: sha256 must be 64 hexadecimal characters", d.Kind)
	}
	return nil
}

// fileName is the name the file gets: the last element of the URL path, limited to the characters kingres-cdc-driver accepts.
func fileName(d Driver) (string, error) {
	u, _ := url.Parse(d.URL)
	n := path.Base(u.Path)
	if n == "" || n == "." || n == "/" || strings.ContainsAny(n, " \t\r\n") || strings.Trim(n, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._+-") != "" || strings.HasPrefix(n, ".") || !strings.HasSuffix(n, ".jar") {
		return "", fmt.Errorf("%s: the URL path must end in a plain file name ending in .jar, got %q", d.Kind, n)
	}
	return n, nil
}

func client() *http.Client {
	return &http.Client{
		Timeout: 5 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" {
				return errors.New("a redirect to a URL that is not https is refused")
			}
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
}

// download fetches the file to dest (mode 0600) and returns its SHA-256; the caller removes it when the digest differs.
func download(c *http.Client, d Driver, dest string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, d.URL, nil)
	if err != nil {
		return "", err
	}
	if d.AuthDir != "" {
		u, e1 := os.ReadFile(filepath.Join(d.AuthDir, "username"))
		p, e2 := os.ReadFile(filepath.Join(d.AuthDir, "password"))
		if e1 != nil || e2 != nil {
			return "", fmt.Errorf("%s: the login of the mirror cannot be read from %s", d.Kind, d.AuthDir)
		}
		req.SetBasicAuth(strings.TrimSpace(string(u)), strings.TrimSpace(string(p)))
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", fmt.Errorf("%s: %v", d.Kind, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: the server answered %s", d.Kind, resp.Status)
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, maxDriverBytes+1))
	cerr := f.Close()
	if err == nil {
		err = cerr
	}
	if err == nil && n > maxDriverBytes {
		err = fmt.Errorf("%s: the file is larger than %d bytes", d.Kind, maxDriverBytes)
	}
	if err != nil {
		_ = os.Remove(dest)
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// run downloads, checks and installs every driver of the list.  tool is kingres-cdc-driver; scratch is a directory on the drivers volume
// (the staged file is removed again whatever happens).  It stops at the first refusal: the pod must not start with a driver that is not the one the resource names.
func run(ds []Driver, c *http.Client, tool, scratch string) error {
	if len(ds) > 6 {
		return errors.New("more than 6 drivers")
	}
	seen := map[string]bool{}
	for _, d := range ds {
		if err := validate(d); err != nil {
			return err
		}
		n, err := fileName(d)
		if err != nil {
			return err
		}
		if seen[d.Kind+"/"+n] || seen[d.Kind] {
			return fmt.Errorf("%s: more than one entry for this kind or file name", d.Kind)
		}
		seen[d.Kind+"/"+n], seen[d.Kind] = true, true
	}
	for _, d := range ds {
		name, _ := fileName(d)
		stage, err := os.MkdirTemp(scratch, ".stage-")
		if err != nil {
			return err
		}
		err = func() error {
			defer os.RemoveAll(stage)
			dest := filepath.Join(stage, name)
			sum, err := download(c, d, dest)
			if err != nil {
				return err
			}
			if !strings.EqualFold(sum, d.SHA256) {
				return fmt.Errorf("%s: SHA-256 of the download is %s, the resource says %s: the file is refused", d.Kind, sum, strings.ToLower(d.SHA256))
			}
			cmd := exec.Command(tool, "add", "--kind", d.Kind, "--sha256", strings.ToLower(d.SHA256), dest)
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			cmd.Env = append(os.Environ(), "KINGRES_CDC_DRIVER_NONROOT=1")
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("%s: kingres-cdc-driver refused the file: %v", d.Kind, err)
			}
			return nil
		}()
		if err != nil {
			return err
		}
	}
	return nil
}

func main() {
	list := flag.String("list", "", "a file with the JSON list of drivers (default: the variable KINGRES_CDC_DRIVERS holds it)")
	tool := flag.String("driver-tool", "/opt/kingres-cdc/bin/kingres-cdc-driver", "kingres-cdc-driver")
	scratch := flag.String("scratch", "/opt/kingres-cdc/drivers", "a directory on the drivers volume for the downloads (removed again)")
	flag.Parse()
	var b []byte
	var err error
	if *list != "" {
		b, err = os.ReadFile(*list)
	} else if v := os.Getenv("KINGRES_CDC_DRIVERS"); v != "" {
		b = []byte(v)
	} else {
		err = errors.New("neither -list nor KINGRES_CDC_DRIVERS is given")
	}
	if err != nil {
		fatal("cannot read the list: %v", err)
	}
	var ds []Driver
	if err := json.Unmarshal(b, &ds); err != nil {
		fatal("the list is not valid: %v", err)
	}
	if err := run(ds, client(), *tool, *scratch); err != nil {
		fatal("%v", err)
	}
	fmt.Printf("kingres-cdc-fetch-drivers: %d driver(s) in place\n", len(ds))
}

func fatal(f string, a ...any) {
	fmt.Fprintf(os.Stderr, "kingres-cdc-fetch-drivers: "+f+"\n", a...)
	os.Exit(1)
}
