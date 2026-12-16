// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import "testing"

// A body field is a JSON Pointer with its leading slash, and the machine code of a check is the code of the field error, not the first words of the sentence.
func TestBackupFieldPointersAndMachineCodes(t *testing.T) {
	for in, want := range map[string]string{"planDigest": "/planDigest", "confirm.word": "/confirm/word", "s3/region": "/s3/region", "/kind": "/kind", "cursor": "cursor"} {
		if got := fieldPointer(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
	code, msg := splitMachineCode("repository_plain_directory_not_acknowledged: /srv/x is not a mount point; confirm it")
	if code != "repository_plain_directory_not_acknowledged" || msg != "/srv/x is not a mount point; confirm it" {
		t.Errorf("%q %q", code, msg)
	}
	if code, msg := splitMachineCode("the directory is not an absolute path"); code != "invalid" || msg != "the directory is not an absolute path" {
		t.Errorf("%q %q", code, msg)
	}
}
