// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"os"
	"strings"
	"testing"
)

func TestRunnerArgsNoDropHasNoSetpriv(t *testing.T) {
	c := config{script: "/opt/kingres-cdc/bin/kingres-cdc-runner", noDrop: true, setpriv: "setpriv", prlimit: "prlimit"}
	got := runnerArgs(c, "", "")
	if len(got) != 1 || got[0] != c.script {
		t.Fatalf("no-drop must run the script alone, got %v", got)
	}
}

func TestRunnerArgsDropKeepsTheUnitsLimits(t *testing.T) {
	c := config{script: "/s", setpriv: "setpriv", prlimit: "prlimit"}
	got := strings.Join(runnerArgs(c, "998", "997"), " ")
	for _, want := range []string{"prlimit --nofile=8192 --core=0 --nproc=4096 --", "setpriv --reuid 998 --regid 997 --clear-groups --no-new-privs --inh-caps=-all --bounding-set=-all -- /s"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
}

func TestRunnerEnvIsClosed(t *testing.T) {
	env := map[string]string{"KINGRES_CDC_CONF": "/etc/kingres/cdc-runner.conf", "AWS_SECRET_ACCESS_KEY": "x", "KINGRES_CDC_TEST_PLAINTEXT": "1"}
	c := config{state: "/var/lib/kingres-cdc/state", peerUser: "kingres", maxChildren: 2}
	got := strings.Join(runnerEnv(c, func(k string) string { return env[k] }), "\n")
	for _, want := range []string{"STATE_DIRECTORY=/var/lib/kingres-cdc/state", "KINGRES_CDC_PEER_USER=kingres", "KINGRES_CDC_MAX_RUNNERS=2", "KINGRES_CDC_CONF=/etc/kingres/cdc-runner.conf", "KINGRES_CDC_TEST_PLAINTEXT=1"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(got, "AWS_SECRET") {
		t.Error("a variable of the container leaked into the runner")
	}
}

func TestSocketDir(t *testing.T) {
	for in, want := range map[string]string{"/run/kingres-cdc/runner.sock": "/run/kingres-cdc", "/x.sock": "/", "x.sock": "."} {
		if got := socketDir(in); got != want {
			t.Errorf("socketDir(%q) = %q, want %q", in, got, want)
		}
	}
}

// The runner's non-heap memory is bounded (review M3): the JVM options in the runner script carry the bounds that the sizing rule (heap + 512 MiB per runner) counts on.
func TestRunnerScriptBoundsTheMemoryThatIsNotHeap(t *testing.T) {
	b, err := os.ReadFile("../kingres-cdc-runner")
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range []string{"-XX:MaxMetaspaceSize=", "-XX:MaxDirectMemorySize=", "-XX:ReservedCodeCacheSize=", "-Xss", "-XX:+ExitOnOutOfMemoryError"} {
		if !strings.Contains(string(b), o) {
			t.Errorf("the runner script lacks %s", o)
		}
	}
}
