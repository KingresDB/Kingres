// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"errors"
	"net"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// listenTries is how many times a start is made when the instance comes up without one of its listen addresses; listenRetryPause is the wait
// between them (a variable for the tests).
const listenTries = 3

var listenRetryPause = 2 * time.Second

// lostListenAddress says whether the start that just succeeded left an address of this instance unbound because its port was in use. Three things
// must hold, so that a healthy running instance is never stopped on the strength of somebody else's line: the log of this start (the startup log and
// the log directory, which can be shared with other instances) names this instance's own port as in use, a bind failure is among its lines, and a
// connection to one of the addresses the instance is configured to listen on is refused.
func (m *Manager) lostListenAddress(id int, logPath string, logFrom int64, logDir string, logDirBefore map[string]int64) bool {
	s, err := m.Settings(id)
	if err != nil || s.Port <= 0 {
		return false
	}
	tail, _ := startupLogSince(logPath, logFrom)
	if !namesPortInUse(tail+"\n"+logDirSince(logDir, logDirBefore), s.Port) {
		return false
	}
	return lacksTCPListener(s.ListenAddresses, s.Port)
}

// namesPortInUse says whether the log has a bind failure ("Address already in use") together with the hint of PostgreSQL for this very port.
func namesPortInUse(log string, port int) bool {
	return strings.Contains(log, "Address already in use") &&
		strings.Contains(log, "Is another postmaster already running on port "+strconv.Itoa(port)+"?")
}

// lacksTCPListener says whether a connection to port on one of the listen addresses is refused. "*" and "0.0.0.0" are tried on 127.0.0.1, "localhost" and
// an empty value too; an address that cannot be tried at all (no IPv6 on the host) or a connection that times out says nothing.
func lacksTCPListener(listen string, port int) bool {
	for _, a := range strings.Split(listen, ",") {
		a = strings.Trim(strings.TrimSpace(a), "[]")
		switch a {
		case "", "*", "0.0.0.0", "localhost":
			a = "127.0.0.1"
		}
		c, err := net.DialTimeout("tcp", net.JoinHostPort(a, strconv.Itoa(port)), time.Second)
		if err == nil {
			_ = c.Close()
			continue
		}
		if errors.Is(err, syscall.ECONNREFUSED) {
			return true
		}
	}
	return false
}
