// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/setup"
)

// Issue 64: Join looks at the internal API of the existing server before it makes a task. A port with nothing behind it (the existing server was
// started without internal-listen) is an UnreachableError that names the address and the setting, and no task exists afterwards.
func TestJoinProbesTheInternalAPIBeforeItMakesATask(t *testing.T) {
	svc := newFingerprintService(t, setup.Uninitialized)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	internalPort := l.Addr().(*net.TCPAddr).Port
	_ = l.Close() // the internal API is off: nothing listens
	rest := net.JoinHostPort("127.0.0.1", strconv.Itoa(internalPort-1))
	_, err = svc.Join(api.JoinClusterRequest{ExistingNodeAddress: rest, Admin: api.AdminAccount{Username: "root_admin", Password: "very-secret-password"}}, "")
	var ue *UnreachableError
	if !errors.As(err, &ue) {
		t.Fatalf("join to a closed internal port: %v", err)
	}
	want := net.JoinHostPort("127.0.0.1", strconv.Itoa(internalPort))
	if ue.Address != want || !strings.Contains(ue.Message, "nothing listens on "+want) || !strings.Contains(ue.Message, "KINGRES_INTERNAL_LISTEN") {
		t.Errorf("message %+v", ue)
	}
	if strings.Contains(err.Error(), "very-secret-password") {
		t.Error("the password is in the error")
	}
	if tasks, _ := svc.initEngine.List(t.Context(), 10); len(tasks) != 0 {
		t.Errorf("a task was made: %v", tasks)
	}
}
