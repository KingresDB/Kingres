// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The layout of a repository (design 8.1). Below the root there are exactly these places and the identity file; nothing else:
//
//	kingres-repository.json                                  the identity file
//	archive/<group>-<system identifier>/<timeline>/<name>    WAL segments, .partial, .history and .backup files of a lineage
//	backup/<group>-<system identifier>/<label>/data/<path>   the files of a backup, as files (pg_combinebackup reads directories)
//	backup/<group>-<system identifier>/<label>/backup.json   the record of the backup
//	backup/<group>-<system identifier>/<label>/complete      the marker written last: a reader never sees a half backup
//	control/<server>/<time>                                  the sealed control files (a later step)
//	kingres/catalog/<time>-<kind>-<name>.json                catalogue objects, what a rebuild of the catalogue reads
//	kingres/key-canary                                       a small object of an encrypted repository, sealed with its key: what the check of the recovery sheet opens
//	probe/<server>-<nonce>                                   the markers of a probe, removed again
const (
	IdentityKey    = "kingres-repository.json"
	ArchiveDir     = "archive"
	BackupDir      = "backup"
	ControlDir     = "control"
	CatalogDir     = "kingres/catalog"
	CanaryKey      = "kingres/key-canary"
	ProbeDir       = "probe"
	CompleteName   = "complete"
	BackupInfoName = "backup.json"
	BackupDataDir  = "data"
)

// Lineage is the unit of a repository: one shard group and one system identifier (design R5). A failover continues a lineage on a new timeline; an instance made by a
// new initdb is a new lineage.
type Lineage struct {
	GroupID          int    `json:"groupId"`
	SystemIdentifier string `json:"systemIdentifier"`
}

var sysidRE = regexp.MustCompile(`^[0-9]{1,20}$`)

// Validate checks the system identifier (a decimal number of PostgreSQL) and the group.
func (l Lineage) Validate() error {
	if l.GroupID < 0 {
		return fmt.Errorf("lineage: negative group %d", l.GroupID)
	}
	if !sysidRE.MatchString(l.SystemIdentifier) {
		return fmt.Errorf("lineage: system identifier %q is not a decimal number", l.SystemIdentifier)
	}
	return nil
}

// Dir is the name of the lineage in a key: <group>-<system identifier>.
func (l Lineage) Dir() string { return strconv.Itoa(l.GroupID) + "-" + l.SystemIdentifier }

// ParseLineageDir is the inverse of Dir.
func ParseLineageDir(s string) (Lineage, error) {
	g, id, ok := strings.Cut(s, "-")
	n, err := strconv.Atoi(g)
	l := Lineage{GroupID: n, SystemIdentifier: id}
	if !ok || err != nil || l.Validate() != nil {
		return Lineage{}, fmt.Errorf("%q is not the directory of a lineage", s)
	}
	return l, nil
}

// WAL file names. PostgreSQL writes upper-case hexadecimal.
var (
	segmentRE = regexp.MustCompile(`^([0-9A-F]{8})([0-9A-F]{8})([0-9A-F]{8})(\.partial)?$`)
	historyRE = regexp.MustCompile(`^([0-9A-F]{8})\.history$`)
	backupRE  = regexp.MustCompile(`^([0-9A-F]{8})([0-9A-F]{8})([0-9A-F]{8})\.[0-9A-F]{8}\.backup$`)
)

// WALKind says what a WAL file name is.
type WALKind int

// The kinds of WAL file.
const (
	WALSegment WALKind = iota + 1
	WALPartial
	WALHistory
	WALBackupLabel
)

// ErrBadWALName means a file name is none of the forms that PostgreSQL archives. Nothing that is not one of them may reach a repository key (design 9.2).
var ErrBadWALName = errors.New("not a WAL file name")

// WALName is a parsed WAL file name.
type WALName struct {
	Name     string
	Kind     WALKind
	Timeline uint32
	// Seg is the segment number counted from the start of the WAL (log id * segments per log + segment), 0 for a history file; it needs the segment size to be
	// turned into an LSN, see SegmentStartLSN.
	LogID, SegID uint32
}

// ParseWALName validates a file name given by PostgreSQL's %f and says what it is. A "/", a "..", a lower-case digit or any other form is refused.
func ParseWALName(name string) (WALName, error) {
	if m := segmentRE.FindStringSubmatch(name); m != nil {
		w := WALName{Name: name, Kind: WALSegment, Timeline: hex32(m[1]), LogID: hex32(m[2]), SegID: hex32(m[3])}
		if m[4] != "" {
			w.Kind = WALPartial
		}
		return w, nil
	}
	if m := historyRE.FindStringSubmatch(name); m != nil {
		return WALName{Name: name, Kind: WALHistory, Timeline: hex32(m[1])}, nil
	}
	if m := backupRE.FindStringSubmatch(name); m != nil {
		return WALName{Name: name, Kind: WALBackupLabel, Timeline: hex32(m[1]), LogID: hex32(m[2]), SegID: hex32(m[3])}, nil
	}
	return WALName{}, fmt.Errorf("%w: %q", ErrBadWALName, shorten(name))
}

func hex32(s string) uint32 {
	v, _ := strconv.ParseUint(s, 16, 32)
	return uint32(v)
}

// TimelineDir is the name of the directory of a timeline below a lineage: the eight hexadecimal digits that begin every WAL file name.
func TimelineDir(tli uint32) string { return fmt.Sprintf("%08X", tli) }

// ArchivePrefix is the key prefix of the archive of a lineage.
func ArchivePrefix(l Lineage) string { return ArchiveDir + "/" + l.Dir() + "/" }

// ArchiveKey is the key of a WAL file in the archive of a lineage; ext is the suffix of the compression (".gz", or "" for none).
func ArchiveKey(l Lineage, w WALName, ext string) string {
	return ArchivePrefix(l) + TimelineDir(w.Timeline) + "/" + w.Name + ext
}

// SegmentName returns the name of the segment that holds lsn on a timeline, for a segment size in bytes (a power of two).
func SegmentName(tli uint32, lsn uint64, segSize uint64) string {
	segsPerLog := uint64(0x100000000) / segSize
	n := lsn / segSize
	return fmt.Sprintf("%08X%08X%08X", tli, uint32(n/segsPerLog), uint32(n%segsPerLog))
}

// ParseLSN reads the "X/Y" form of PostgreSQL.
func ParseLSN(s string) (uint64, error) {
	hi, lo, ok := strings.Cut(s, "/")
	if !ok {
		return 0, fmt.Errorf("%q is not an LSN", s)
	}
	h, err1 := strconv.ParseUint(hi, 16, 32)
	l, err2 := strconv.ParseUint(lo, 16, 32)
	if err1 != nil || err2 != nil {
		return 0, fmt.Errorf("%q is not an LSN", s)
	}
	return h<<32 | l, nil
}

// FormatLSN writes an LSN in the form of PostgreSQL.
func FormatLSN(lsn uint64) string { return fmt.Sprintf("%X/%X", lsn>>32, lsn&0xffffffff) }

// Backup labels: the UTC time to the second and the kind, so that a listing sorts by time. A second backup in the same second of the same lineage is a collision that
// the caller resolves by waiting for the next second.
var labelRE = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[FI]$`)

// NewLabel returns the label of a backup taken at t.
func NewLabel(t time.Time, incremental bool) string {
	k := "F"
	if incremental {
		k = "I"
	}
	return t.UTC().Format("20060102T150405Z") + "-" + k
}

// ValidLabel checks a label.
func ValidLabel(label string) error {
	if !labelRE.MatchString(label) {
		return fmt.Errorf("%q is not a backup label", shorten(label))
	}
	return nil
}

// BackupPrefix is the key prefix of one backup, with a trailing slash.
func BackupPrefix(l Lineage, label string) string {
	return BackupDir + "/" + l.Dir() + "/" + label + "/"
}

// BackupLineagePrefix is the key prefix of the backups of a lineage.
func BackupLineagePrefix(l Lineage) string { return BackupDir + "/" + l.Dir() + "/" }

// BackupDataKey is the key of one file of a backup; rel is a path inside the data directory.
func BackupDataKey(l Lineage, label, rel string) string {
	return BackupPrefix(l, label) + BackupDataDir + "/" + rel
}

// CleanMemberName turns the name of a tar member of a base backup into a path inside the data directory and refuses one that could leave it: absolute, "..", NUL,
// backslash, or an element the store keeps for itself. A trailing slash (a directory) is removed.
func CleanMemberName(name string) (string, error) {
	n := strings.TrimSuffix(name, "/")
	n = strings.TrimPrefix(n, "./")
	if n == "" || n == "." || path.IsAbs(n) || path.Clean(n) != n {
		return "", fmt.Errorf("%w: tar member %q", ErrBadKey, shorten(name))
	}
	if err := ValidKey(n); err != nil {
		return "", err
	}
	return n, nil
}

// CatalogKey is the key of a catalogue object: kind is "backup", "restorepoint" or "timeline"; name distinguishes the object (a label, a point name).
func CatalogKey(t time.Time, kind, name string) string {
	return CatalogDir + "/" + t.UTC().Format("20060102T150405.000Z") + "-" + kind + "-" + name + ".json"
}

// ProbeKey is the key of the marker that a server writes for a probe.
func ProbeKey(server, nonce string) string { return ProbeDir + "/" + server + "-" + nonce }

// SegmentNumber is the number of a segment counted from the start of the WAL, for a segment size in bytes: the LSN of its first byte divided by the size.
func SegmentNumber(w WALName, segSize uint64) uint64 {
	return uint64(w.LogID)*(0x100000000/segSize) + uint64(w.SegID)
}
