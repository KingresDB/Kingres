// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"encoding/binary"
	"os"
)

const (
	walPageHeader = 24   // SizeOfXLogShortPHD
	walSwitchInfo = 0x40 // XLOG_SWITCH, of the resource manager 0
)

// segmentWritten says whether the WAL file at path holds the whole segment that begins at the WAL position start. The name proves nothing: PostgreSQL recycles
// an old file by giving it the name of a segment to come, and pg_rewind and a base backup copy such files. What the pages say is what the recovery believes:
//   - every page that was written carries its own position; a page with another one is what the file held before;
//   - a page of zeros was not written, except behind a WAL switch, where PostgreSQL leaves the rest of the segment as zeros.
//
// A file that is not of the size of a segment is none the recovery can read.
func segmentWritten(path string, start, size, page uint64) (bool, error) {
	f, err := os.Open(path) //nolint:gosec // a name read from the pg_wal directory
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return false, err
	}
	if uint64(st.Size()) != size { //nolint:gosec // a file size is not negative
		return false, nil
	}
	var h [walPageHeader]byte
	zeros := uint64(0) // the first page of zeros; the first page of a segment is never one
	for at := uint64(0); at < size; at += page {
		if _, err := f.ReadAt(h[:], int64(at)); err != nil { //nolint:gosec // below the size of a segment
			return false, err
		}
		switch {
		case h == [walPageHeader]byte{}:
			if at == 0 {
				return false, nil
			}
			if zeros == 0 {
				zeros = at
			}
		case zeros != 0 || binary.NativeEndian.Uint16(h[:]) == 0 || binary.NativeEndian.Uint64(h[8:]) != start+at:
			return false, nil
		}
	}
	if zeros == 0 {
		return true, nil
	}
	b := make([]byte, page)
	if _, err := f.ReadAt(b, int64(zeros-page)); err != nil { //nolint:gosec // below the size of a segment
		return false, err
	}
	return endsWithSwitch(b), nil
}

// endsWithSwitch says whether the last record of a page is a WAL switch. The record has no data, and records begin at multiples of 8: the last 8 bytes that are
// not zero are its xl_info, xl_rmid, two bytes of padding and the checksum. (The bytes before them can lie on the page before, so they are not looked at.)
func endsWithSwitch(page []byte) bool {
	for at := len(page) - 8; at >= walPageHeader; at -= 8 {
		if binary.NativeEndian.Uint64(page[at:]) != 0 {
			return page[at]&0xF0 == walSwitchInfo && page[at+1] == 0 && page[at+2] == 0 && page[at+3] == 0
		}
	}
	return false
}
