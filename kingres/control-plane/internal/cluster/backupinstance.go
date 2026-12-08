// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"errors"
	"path/filepath"
)

// BackupAccess is what a replication backup of a local instance needs to connect as the service role over the private socket of the instance.
type BackupAccess struct {
	// Socket is the directory of the unix socket, Port the port the instance listens on.
	Socket string
	Port   int
	// Password is the service password. It is empty for an instance that is a copy of another server's data, which is reached by peer authentication.
	Password string
}

// BackupAccessOf returns the connection data of the local instance id. The password is a secret: the caller hands it to the child process through its environment and
// never prints it.
func (s *Service) BackupAccessOf(id int) (BackupAccess, error) {
	if !s.Enabled() {
		return BackupAccess{}, ErrDisabled
	}
	var li *LocalInstance
	for _, x := range s.LocalInstances() {
		if x.ID == id {
			x := x
			li = &x
			break
		}
	}
	if li == nil || li.Port == 0 || li.Unfinished {
		return BackupAccess{}, errors.New("cluster: this server has no finished instance " + itoa(id))
	}
	sock, err := s.mgr.SocketDir(id)
	if err != nil {
		return BackupAccess{}, err
	}
	a := BackupAccess{Socket: filepath.ToSlash(sock), Port: li.Port}
	if !s.mgr.IsCopy(id) {
		if a.Password, err = s.readCredentials(); err != nil {
			return BackupAccess{}, errors.New("cluster: no service credentials")
		}
	}
	return a, nil
}
