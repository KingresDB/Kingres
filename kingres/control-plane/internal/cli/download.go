// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strconv"
	"strings"
)

// exportInfo is what the record of an export file says about the file.
type exportInfo struct {
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"sizeBytes"`
}

func validSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// parseContentRange reads "bytes first-last/total".
func parseContentRange(h string) (first, total int64, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(h), "bytes ")
	if !found {
		return 0, 0, false
	}
	span, tot, found := strings.Cut(rest, "/")
	if !found {
		return 0, 0, false
	}
	a, b, found := strings.Cut(span, "-")
	if !found {
		return 0, 0, false
	}
	f, err1 := strconv.ParseInt(a, 10, 64)
	l, err2 := strconv.ParseInt(b, 10, 64)
	t, err3 := strconv.ParseInt(tot, 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || f < 0 || l < f || t <= l {
		return 0, 0, false
	}
	return f, t, true
}

// downloadExport saves an export file. Everything happens in "<out>.part": the
// final name appears only after the size and the SHA-256 were checked, so a
// file with that name is always a whole, checked file. A broken download is
// continued by running the command again (a range request; the answer must
// start where the partial file ends and name the size of the export).
//
// An export record without a SHA-256 cannot be verified: that is refused unless
// allowUnverified says the operator accepts a check of the size alone.
func (c *Ctx) downloadExport(id, out string, allowUnverified bool) error {
	cl, err := c.Client()
	if err != nil {
		return err
	}
	meta, err := cl.Call(c.Ctx, "getDataExport", Request{Path: map[string]string{"exportId": id}})
	if err != nil {
		return c.problem(err)
	}
	var info exportInfo
	if err := meta.JSON(&info); err != nil {
		return exitf(ExitFailure, "the export answer is not JSON: %v", err)
	}
	verified := validSHA256(info.SHA256)
	if !verified {
		if !allowUnverified {
			return exitf(ExitFailure, "the record of export %s has no SHA-256, so the file cannot be verified and is not downloaded; --allow-unverified downloads it and checks only its size", id)
		}
		c.Infof("warning: export %s has no SHA-256; the file is checked by its size only", id)
	}
	if out == "-" {
		return c.streamExport(cl, id, info, verified)
	}
	if _, err := os.Lstat(out); err == nil {
		return usagef("%s exists already; choose another name or remove it", out)
	}
	part := out + ".part"
	var have int64
	if st, err := os.Lstat(part); err == nil {
		if !st.Mode().IsRegular() {
			return usagef("%s is not a regular file; remove it", part)
		}
		have = st.Size()
		if info.SizeBytes > 0 && have > info.SizeBytes {
			return usagef("%s is larger than the export (%d of %d bytes); remove it", part, have, info.SizeBytes)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return exitf(ExitFailure, "%v", err)
	}
	if info.SizeBytes <= 0 || have < info.SizeBytes {
		if err := c.fetchInto(cl, id, part, &have, info); err != nil {
			return err
		}
	}
	// The file is whole only if it has the size of the export and its SHA-256.
	sum, size, err := hashFile(part)
	if err != nil {
		return exitf(ExitFailure, "%v", err)
	}
	if info.SizeBytes > 0 && size != info.SizeBytes {
		return exitf(ExitConnect, "the file has %d of %d bytes; run the same command again to continue (the partial file is %s)", size, info.SizeBytes, part)
	}
	if verified && !strings.EqualFold(sum, info.SHA256) {
		return exitf(ExitFailure, "the SHA-256 of the download (%s) is not the one of the export (%s); the file was NOT put in place; remove %s and download again", sum, info.SHA256, part)
	}
	if err := moveNoReplace(part, out); err != nil {
		return exitf(ExitFailure, "%v", err)
	}
	state := "sha256 " + sum
	if !verified {
		state = "NOT verified by a SHA-256; size checked, sha256 " + sum
	}
	c.Infof("saved %s (%s, %s)", out, humanBytes(size), state)
	return nil
}

// fetchInto appends the rest of the export to the partial file.
func (c *Ctx) fetchInto(cl *Client, id, part string, have *int64, info exportInfo) error {
	hdr := map[string]string{}
	if *have > 0 {
		hdr["Range"] = fmt.Sprintf("bytes=%d-", *have)
	}
	resp, err := cl.Do(c.Ctx, "downloadDataExport", Request{Path: map[string]string{"exportId": id}, Header: hdr})
	if err != nil {
		return c.problem(err)
	}
	defer resp.Body.Close()
	flags := os.O_WRONLY
	switch {
	case resp.StatusCode == http.StatusPartialContent && *have > 0:
		first, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || first != *have || (info.SizeBytes > 0 && total != info.SizeBytes) {
			return exitf(ExitFailure, "the server answered a range that does not continue the partial file (Content-Range %q, wanted %d-/%d); remove %s and download again", resp.Header.Get("Content-Range"), *have, info.SizeBytes, part)
		}
		flags |= os.O_APPEND
	case resp.StatusCode == http.StatusOK:
		if info.SizeBytes > 0 && resp.ContentLength >= 0 && resp.ContentLength != info.SizeBytes {
			return exitf(ExitFailure, "the server announces %d bytes for an export of %d bytes", resp.ContentLength, info.SizeBytes)
		}
		*have = 0
		flags |= os.O_TRUNC | os.O_CREATE
	default:
		return exitf(ExitFailure, "unexpected answer %d to the download", resp.StatusCode)
	}
	if *have == 0 {
		// A new file is made with O_EXCL unless a regular partial file is there to be overwritten.
		if _, err := os.Lstat(part); errors.Is(err, fs.ErrNotExist) {
			flags |= os.O_EXCL
		}
	}
	f, err := os.OpenFile(part, flags, 0o600) //nolint:gosec // the operator names the file
	if err != nil {
		return exitf(ExitFailure, "%v", err)
	}
	n, err := io.Copy(f, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return exitf(ExitConnect, "download interrupted after %s: %v\nrun the same command again to continue (the partial file is %s)", humanBytes(*have+n), err, part)
	}
	*have += n
	return nil
}

// streamExport writes the export to the standard output, hashing it on the way.
// The exit code is non-zero when the body is short or its hash is wrong, but
// what was written to the standard output before that cannot be taken back.
func (c *Ctx) streamExport(cl *Client, id string, info exportInfo, verified bool) error {
	resp, err := cl.Do(c.Ctx, "downloadDataExport", Request{Path: map[string]string{"exportId": id}})
	if err != nil {
		return c.problem(err)
	}
	defer resp.Body.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(c.Out(), h), resp.Body)
	if err != nil {
		return exitf(ExitConnect, "download: %v (the data already written to the standard output is partial)", err)
	}
	if info.SizeBytes > 0 && n != info.SizeBytes {
		return exitf(ExitConnect, "the download has %d of %d bytes (the data written to the standard output is partial)", n, info.SizeBytes)
	}
	if verified && !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), info.SHA256) {
		return exitf(ExitFailure, "the SHA-256 of the download is not the one of the export (the data written to the standard output must not be used)")
	}
	return nil
}

// hashFile returns the SHA-256 and the size of a file.
func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path) //nolint:gosec // the operator names the file
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

// moveNoReplace gives a file its final name without ever replacing a file
// that appeared in the meantime: a hard link fails if the name exists; on a
// file system without links the rename is used after a last look.
func moveNoReplace(from, to string) error {
	if err := os.Link(from, to); err == nil {
		return os.Remove(from)
	} else if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s appeared while downloading; the file is left as %s", to, from)
	}
	if _, err := os.Lstat(to); err == nil {
		return fmt.Errorf("%s appeared while downloading; the file is left as %s", to, from)
	}
	return os.Rename(from, to)
}
