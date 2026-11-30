// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradetest

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
)

// The helper as a test binary (kingres/verifier/cmd/kingres-upgrade-helper-teststub): the real code of the helper behind a Unix socket of its own, run by an ordinary user, with
// a stand-in for dpkg or rpm that keeps what is installed in a file, records its calls and fails on demand. The real package managers are tested by the container tests.

// Installed is a package that the stand-in has installed (the files of the stand-in are JSON; see verifier/internal/upgrade/standin).
type Installed struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Release string `json:"release,omitempty"`
	Status  string `json:"status,omitempty"`
}

// Rule makes a call of the stand-in fail ("fail"), half-complete ("half") or wait ("slow"); Match is a substring of the command line and Times 0 means every time.
type Rule struct {
	Match   string `json:"match"`
	Mode    string `json:"mode"`
	Times   int    `json:"times,omitempty"`
	Output  string `json:"output,omitempty"`
	DelayMS int    `json:"delay_ms,omitempty"`
}

// VerifierDir is the directory of the verifier module of this tree.
func VerifierDir() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("the place of the source is not known")
	}
	// <kingres>/control-plane/internal/upgradetest/helper.go
	dir := filepath.Join(filepath.Dir(file), "..", "..", "..", "verifier")
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
		return "", fmt.Errorf("the verifier module is not at %s: %w", dir, err)
	}
	return filepath.Clean(dir), nil
}

// BuildHelper builds the test binary of the helper into dir and returns its path. It needs the go tool on the path and no network (the verifier module has no dependency
// outside the standard library).
func BuildHelper(dir string) (string, error) {
	goTool, err := exec.LookPath("go")
	if err != nil {
		return "", errors.New("the go tool is not on the path")
	}
	src, err := VerifierDir()
	if err != nil {
		return "", err
	}
	out := filepath.Join(dir, "kingres-upgrade-helper-teststub")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command(goTool, "build", "-o", out, "./cmd/kingres-upgrade-helper-teststub")
	cmd.Dir = src
	if b, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("building the helper: %w: %s", err, b)
	}
	return out, nil
}

// Helper is a running test helper.
type Helper struct {
	Socket, State, StandInState, StandInCalls, StandInFail string
	// FreeFile holds the number of free bytes that the helper sees while it exists (SetFree, ClearFree).
	FreeFile string
	Manager                                                string
	cmd                                                    *exec.Cmd
	// Client reaches the helper as kingresd does.
	Client *helperclient.Client
}

// HelperOptions says how to start it.
type HelperOptions struct {
	// Manager is dpkg (default) or rpm.
	Manager string
	// Release is trusted as a shipped key (nil: no key is trusted).
	Release *Release
	// Installed is what the stand-in has installed at the start.
	Installed []Installed
	// Socket is the path of the socket (default: helper.sock in dir); a unix socket path is at most about 100 characters, so a test that has a long directory gives a short one.
	Socket string
}

// StartHelper starts the binary, with its files under dir, and waits until the socket accepts connections.
func StartHelper(bin, dir string, o HelperOptions) (*Helper, error) {
	if o.Manager == "" {
		o.Manager = "dpkg"
	}
	h := &Helper{Socket: filepath.Join(dir, "helper.sock"), State: filepath.Join(dir, "state"), StandInState: filepath.Join(dir, "standin-state.json"),
		StandInCalls: filepath.Join(dir, "standin-calls.jsonl"), StandInFail: filepath.Join(dir, "standin-fail.json"), FreeFile: filepath.Join(dir, "free-bytes"), Manager: o.Manager}
	if o.Socket != "" {
		h.Socket = o.Socket
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := h.SetInstalled(o.Installed...); err != nil {
		return nil, err
	}
	if err := h.SetRules(); err != nil {
		return nil, err
	}
	args := []string{"-socket", h.Socket, "-state", h.State, "-manager", o.Manager, "-standin-state", h.StandInState, "-standin-calls", h.StandInCalls, "-standin-fail", h.StandInFail, "-free-file", h.FreeFile}
	if o.Release != nil {
		kf, err := o.Release.KeyFile(filepath.Join(dir, "keys"))
		if err != nil {
			return nil, err
		}
		args = append(args, "-trust-key-file", kf)
	}
	h.cmd = exec.Command(bin, args...)
	h.cmd.Stderr = os.Stderr
	if err := h.cmd.Start(); err != nil {
		return nil, err
	}
	h.Client = &helperclient.Client{Socket: h.Socket, Server: "test", Timeout: time.Minute}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(h.Socket); err == nil {
			return h, nil
		}
	}
	h.Stop()
	return nil, errors.New("the helper did not open its socket")
}

// Stop ends the process.
func (h *Helper) Stop() {
	if h.cmd != nil && h.cmd.Process != nil {
		_ = h.cmd.Process.Kill()
		_, _ = h.cmd.Process.Wait()
	}
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// SetInstalled replaces what the stand-in says is installed.
func (h *Helper) SetInstalled(p ...Installed) error {
	return writeJSON(h.StandInState, map[string]any{"installed": p})
}

// SetRules replaces the rules that make calls of the stand-in fail; with none, every call succeeds.
func (h *Helper) SetRules(r ...Rule) error {
	if r == nil {
		r = []Rule{}
	}
	return writeJSON(h.StandInFail, r)
}

// Installed reads what the stand-in has installed now.
func (h *Helper) Installed() ([]Installed, error) {
	b, err := os.ReadFile(h.StandInState)
	if err != nil {
		return nil, err
	}
	var s struct {
		Installed []Installed `json:"installed"`
	}
	return s.Installed, json.Unmarshal(b, &s)
}

// Calls reads the commands that the helper has given the stand-in, in order.
func (h *Helper) Calls() ([][]string, error) {
	f, err := os.Open(h.StandInCalls)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out [][]string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var argv []string
		if err := json.Unmarshal(sc.Bytes(), &argv); err != nil {
			return nil, err
		}
		out = append(out, argv)
	}
	return out, sc.Err()
}

// SetFree makes the volume look as if n bytes were free to the helper (a full volume is 0); ClearFree gives it the volume's own answer back.
func (h *Helper) SetFree(n int64) error {
	return os.WriteFile(h.FreeFile, []byte(fmt.Sprint(n)+"\n"), 0o600)
}

// ClearFree removes the number.
func (h *Helper) ClearFree() error {
	if err := os.Remove(h.FreeFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// SetServerFree makes the volume of a kingresd of the cluster tests look as if n bytes were free (the file that the build with the tag kingres_testhooks reads); ClearServerFree
// removes it. dataDir is the data directory of the server.
func SetServerFree(dataDir string, n int64) error {
	if err := os.MkdirAll(filepath.Join(dataDir, "upgrade"), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dataDir, "upgrade", "free-bytes"), []byte(fmt.Sprint(n)+"\n"), 0o600)
}

// ClearServerFree gives the server the volume's own answer back.
func ClearServerFree(dataDir string) error {
	if err := os.Remove(filepath.Join(dataDir, "upgrade", "free-bytes")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
