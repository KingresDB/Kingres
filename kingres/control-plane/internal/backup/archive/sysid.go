// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package archive

import (
	"compress/gzip"
	"context"
	"encoding/binary"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// The first page of a WAL segment has a long header (XLogLongPageHeaderData): magic, info, timeline, page address, remaining length, padding, then the system identifier of
// the database system that wrote it, the segment size and the page size. It is written in the byte order of the host that wrote it, which is the host that archives it.
const (
	longHeaderBytes = 40
	xlpLongHeader   = 0x0002
	xlpMagicMask    = 0xFF00
	xlpMagicFamily  = 0xD100
)

// pageSystemIdentifier reads the system identifier from the first bytes of a segment. ok is false for anything that is not recognised as the first page of a segment.
func pageSystemIdentifier(h []byte) (string, bool) {
	if len(h) < longHeaderBytes {
		return "", false
	}
	magic, info := binary.NativeEndian.Uint16(h[0:2]), binary.NativeEndian.Uint16(h[2:4])
	seg, blk := binary.NativeEndian.Uint32(h[32:36]), binary.NativeEndian.Uint32(h[36:40])
	powerOfTwo := func(v, lo, hi uint32) bool { return v >= lo && v <= hi && v&(v-1) == 0 }
	if magic&xlpMagicMask != xlpMagicFamily || info&xlpLongHeader == 0 || !powerOfTwo(seg, 1<<20, 1<<30) || !powerOfTwo(blk, 1<<10, 1<<16) {
		return "", false
	}
	return strconv.FormatUint(binary.NativeEndian.Uint64(h[24:32]), 10), true
}

func readHeader(r io.Reader) []byte {
	h := make([]byte, longHeaderBytes)
	n, _ := io.ReadFull(r, h)
	return h[:n]
}

// FileSystemIdentifier returns the system identifier that the segment (or .partial) file at path was written by; ok is false for a file that cannot be told: a history or
// backup label file has none, and a file that is not recognised is not judged.
func FileSystemIdentifier(path, name string) (string, bool) {
	w, err := repo.ParseWALName(name)
	if err != nil || w.Kind != repo.WALSegment && w.Kind != repo.WALPartial {
		return "", false
	}
	f, err := os.Open(path) //nolint:gosec // the file PostgreSQL asks to archive
	if err != nil {
		return "", false
	}
	defer f.Close()
	return pageSystemIdentifier(readHeader(f))
}

// ObjectSystemIdentifier returns the system identifier of the segment stored under the key; ok is false when it cannot be told (see FileSystemIdentifier).
func (a Archive) ObjectSystemIdentifier(ctx context.Context, key string) (string, bool, error) {
	rc, info, err := a.Store.Get(ctx, key)
	if err != nil {
		return "", false, err
	}
	defer rc.Close()
	var src io.Reader = rc
	if info.Meta[metaCompress] == Gzip || strings.HasSuffix(key, ".gz") {
		zr, err := gzip.NewReader(rc)
		if err != nil {
			return "", false, nil
		}
		defer zr.Close()
		src = zr
	}
	id, ok := pageSystemIdentifier(readHeader(src))
	return id, ok, nil
}

// Foreign is an object of a lineage that another database system wrote, or (History) a timeline history file, which names no writer.
type Foreign struct {
	Key              string
	SystemIdentifier string
	History          bool
	// Unread is true for a segment whose writer could not be told.
	Unread bool
}

// Foreigners reads the first bytes of every segment of the lineage and returns those that another database system wrote, the ones it could not tell, and every history
// file (to be compared by hand). It changes nothing.
func (a Archive) Foreigners(ctx context.Context) (out []Foreign, segments int, err error) {
	objs, err := a.Store.List(ctx, repo.ArchivePrefix(a.Lineage))
	if err != nil {
		return nil, 0, err
	}
	sort.Slice(objs, func(i, j int) bool { return objs[i].Key < objs[j].Key })
	for _, o := range objs {
		w, perr := repo.ParseWALName(strings.TrimSuffix(o.Key[strings.LastIndex(o.Key, "/")+1:], ".gz"))
		switch {
		case perr != nil:
		case w.Kind == repo.WALHistory:
			out = append(out, Foreign{Key: o.Key, History: true})
		case w.Kind == repo.WALSegment || w.Kind == repo.WALPartial:
			segments++
			id, ok, rerr := a.ObjectSystemIdentifier(ctx, o.Key)
			switch {
			case rerr != nil || !ok:
				out = append(out, Foreign{Key: o.Key, Unread: true})
			case id != a.Lineage.SystemIdentifier:
				out = append(out, Foreign{Key: o.Key, SystemIdentifier: id})
			}
		}
	}
	return out, segments, nil
}
