// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/release"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
)

// VerifySums checks the signed note of a sums file against the trusted keys and returns the entries of the sums. The sums are believed only after
// the note verified: a note that is malformed, that no trusted key signed (a key that is not in the set, a retired key, a signature that does not
// verify) or whose text is not exactly the sums is refused. The sums themselves must be well formed: plain file names, lower case hashes, no name twice.
func VerifySums(sums, note []byte, keys []signednote.Key) ([]release.Entry, error) {
	if len(keys) == 0 {
		return nil, errors.New("no trusted release key")
	}
	n, err := signednote.Parse(note)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", release.ErrNoteMalformed, err)
	}
	if _, err := signednote.Verify(n, keys); err != nil {
		return nil, fmt.Errorf("%w: %v", release.ErrNoteSignature, err)
	}
	if !bytes.Equal(n.Text, sums) {
		return nil, release.ErrNoteText
	}
	return release.ParseSums(sums)
}

// ErrFileTooLarge is a package larger than release.MaxFile, the limit of the release tool and of kingres-verify.
var ErrFileTooLarge = errors.New("the file is larger than 1 GiB")

// CopyHash copies at most limit bytes of r to w and returns the SHA-256 of what it copied and the count. It fails with ErrFileTooLarge when r has
// more than limit bytes. The hash is of the bytes that were written: a file that grows or changes while it is read is judged by what was copied.
func CopyHash(w io.Writer, r io.Reader, limit int64) ([sha256.Size]byte, int64, error) {
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(r, limit+1))
	var sum [sha256.Size]byte
	if err != nil {
		return sum, n, err
	}
	if n > limit {
		return sum, n, ErrFileTooLarge
	}
	copy(sum[:], h.Sum(nil))
	return sum, n, nil
}
