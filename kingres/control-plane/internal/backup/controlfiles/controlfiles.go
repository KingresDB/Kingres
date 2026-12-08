// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package controlfiles collects the files of kingresd that a restore into an empty cluster needs and that no backup of an instance carries (design 10.5): a tar of a fixed list of
// files below the data directory. What is in it and what is left out, and why, is a report of every run.
package controlfiles

import (
	"archive/tar"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The limits that keep a wrong directory from filling the repository.
const (
	MaxFileBytes  = 4 << 20
	MaxTotalBytes = 64 << 20
)

// roots are the directories below the data directory that are read, in the order they are written.
var roots = []string{"pki", "ledger/keys", "failover"}

// Left is something that is not in the tar, and why.
type Left struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Report says what a collection included and left out.
type Report struct {
	Server   string    `json:"server"`
	Key      string    `json:"key,omitempty"`
	At       time.Time `json:"at"`
	Files    int       `json:"files"`
	Bytes    int64     `json:"bytes"`
	Included []string  `json:"included"`
	Left     []Left    `json:"left"`
}

// notRead lists what is not read at all and why; it is part of every report (design 10.5).
var notRead = []Left{
	{"/etc/kingres/kingresd.json, /etc/kingres/kingresd.env", "outside the data directory, not read by the service: back them up with your configuration management"},
	{"credentials of repositories", "never written: a restore into an empty cluster asks for them again"},
	{"transfer.key, backup.key", "per server and temporary"},
	{"instance role and marker files, generated pg_hba rules", "generated"},
}

// Collect writes the tar of the control files of dataDir to w and returns what it did. A private key (a file whose name ends in .key) is never written: the repository of this
// release is not encrypted, and a key beside a plain copy would be the whole of the security of the cluster. A symbolic link and a file over MaxFileBytes are left out and
// said so; a root that does not exist is simply not there.
func Collect(dataDir, server string, at time.Time, w io.Writer) (Report, error) {
	rep := Report{Server: server, At: at.UTC(), Included: []string{}, Left: []Left{}}
	tw := tar.NewWriter(w)
	for _, root := range roots {
		dir := filepath.Join(dataDir, filepath.FromSlash(root))
		if _, err := os.Lstat(dir); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return rep, err
		}
		var files []string
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			files = append(files, p)
			return nil
		})
		if err != nil {
			return rep, fmt.Errorf("reading %s: %w", root, err)
		}
		sort.Strings(files)
		for _, p := range files {
			rel, _ := filepath.Rel(dataDir, p)
			rel = filepath.ToSlash(rel)
			fi, err := os.Lstat(p)
			if err != nil {
				return rep, err
			}
			switch {
			case fi.Mode()&os.ModeSymlink != 0:
				rep.Left = append(rep.Left, Left{rel, "a symbolic link"})
				continue
			case !fi.Mode().IsRegular():
				rep.Left = append(rep.Left, Left{rel, "not a regular file"})
				continue
			case strings.HasSuffix(strings.ToLower(fi.Name()), ".key"):
				rep.Left = append(rep.Left, Left{rel, "a private key is not written to a repository that is not encrypted"})
				continue
			case fi.Size() > MaxFileBytes:
				rep.Left = append(rep.Left, Left{rel, fmt.Sprintf("larger than %d bytes", MaxFileBytes)})
				continue
			case rep.Bytes+fi.Size() > MaxTotalBytes:
				rep.Left = append(rep.Left, Left{rel, fmt.Sprintf("the total would pass %d bytes", MaxTotalBytes)})
				continue
			}
			if err := addFile(tw, p, rel, fi); err != nil {
				return rep, err
			}
			rep.Included = append(rep.Included, rel)
			rep.Files++
			rep.Bytes += fi.Size()
		}
	}
	if err := tw.Close(); err != nil {
		return rep, err
	}
	rep.Left = append(rep.Left, notRead...)
	return rep, nil
}

func addFile(tw *tar.Writer, path, rel string, fi os.FileInfo) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := &tar.Header{Name: rel, Mode: 0o600, Size: fi.Size(), ModTime: fi.ModTime().UTC(), Typeflag: tar.TypeReg, Format: tar.FormatPAX}
	if err := tw.WriteHeader(h); err != nil {
		return err
	}
	n, err := io.Copy(tw, io.LimitReader(f, fi.Size()))
	if err != nil {
		return err
	}
	if n != fi.Size() { // the file changed while it was read
		return fmt.Errorf("%s changed while it was read", rel)
	}
	return nil
}

// Key is the key of the tar of a server in the repository.
func Key(server string, at time.Time) string {
	return "control/" + server + "/" + at.UTC().Format("20060102T150405Z") + ".tar"
}
