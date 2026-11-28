// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// uploadChunk is the chunk size the CLI asks for; the server's chunkBytesMax
// and chunkAlign (65536) bound it.
const uploadChunk = 64 << 20

// DataUpload is the answer of createDataUpload and getDataUpload.
type dataUpload struct {
	UploadID      string `json:"uploadId"`
	State         string `json:"state"`
	SizeBytes     int64  `json:"sizeBytes"`
	Offset        int64  `json:"offset"`
	ChunkBytesMax int64  `json:"chunkBytesMax"`
	ChunkAlign    int64  `json:"chunkAlign"`
}

func fileSHA256(f *os.File) (string, error) {
	h := sha256.New()
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// uploadFile sends a file to the manager leader in chunks and returns the
// upload id. A chunk that failed on the way is sent again from the offset the
// server reports, up to three times in a row; resume continues an upload
// that was made before.
func (c *Ctx) uploadFile(path, purpose, resume string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", exitf(ExitFailure, "%v", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", exitf(ExitFailure, "%v", err)
	}
	if !st.Mode().IsRegular() {
		return "", usagef("%s is not a regular file", path)
	}
	cl, err := c.Client()
	if err != nil {
		return "", err
	}
	var up dataUpload
	if resume != "" {
		resp, err := cl.Call(c.Ctx, "getDataUpload", Request{Path: map[string]string{"uploadId": resume}})
		if err != nil {
			return "", c.problem(err)
		}
		if err := resp.JSON(&up); err != nil {
			return "", exitf(ExitFailure, "the upload answer is not JSON: %v", err)
		}
		if up.SizeBytes != st.Size() {
			return "", usagef("upload %s was made for a file of %d bytes, %s has %d", resume, up.SizeBytes, path, st.Size())
		}
	} else {
		sum, err := fileSHA256(f)
		if err != nil {
			return "", exitf(ExitFailure, "reading %s: %v", path, err)
		}
		resp, err := cl.Call(c.Ctx, "createDataUpload", Request{Body: map[string]any{"purpose": purpose, "sizeBytes": st.Size(), "fileName": filepath.Base(path), "sha256": sum}})
		if err != nil {
			return "", c.problem(err)
		}
		if err := resp.JSON(&up); err != nil {
			return "", exitf(ExitFailure, "the upload answer is not JSON: %v", err)
		}
		c.Infof("upload %s created for %s (%s)", up.UploadID, filepath.Base(path), humanBytes(st.Size()))
	}
	chunk := int64(uploadChunk)
	if up.ChunkBytesMax > 0 && up.ChunkBytesMax < chunk {
		chunk = up.ChunkBytesMax
	}
	if a := up.ChunkAlign; a > 0 {
		chunk -= chunk % a
		if chunk == 0 {
			chunk = a
		}
	}
	failures := 0
	offset := up.Offset
	for offset < st.Size() {
		n := chunk
		if st.Size()-offset < n {
			n = st.Size() - offset
		}
		resp, err := cl.Do(c.Ctx, "uploadDataChunk", Request{
			Path:          map[string]string{"uploadId": up.UploadID},
			Stream:        io.NewSectionReader(f, offset, n),
			ContentLength: n,
			ContentType:   "application/octet-stream",
			Header:        map[string]string{"Upload-Offset": strconv.FormatInt(offset, 10)},
		})
		if err != nil {
			var ae *APIError
			if errors.As(err, &ae) && ae.Status != 409 {
				return up.UploadID, c.problem(err)
			}
			var ee *ExitError
			if errors.As(err, &ee) && ee.Code == ExitCanceled {
				return up.UploadID, err
			}
			failures++
			if failures > 3 {
				return up.UploadID, fmt.Errorf("%w\nthe upload %s keeps what arrived; continue it with --resume-upload %s", err, up.UploadID, up.UploadID)
			}
			// Ask the server where it is and go on from there.
			r2, gerr := cl.Call(c.Ctx, "getDataUpload", Request{Path: map[string]string{"uploadId": up.UploadID}})
			if gerr != nil {
				return up.UploadID, c.problem(gerr)
			}
			var cur dataUpload
			if r2.JSON(&cur) != nil {
				return up.UploadID, err
			}
			offset = cur.Offset
			continue
		}
		resp.Body.Close()
		failures = 0
		if v, err := strconv.ParseInt(resp.Header.Get("Upload-Offset"), 10, 64); err == nil {
			offset = v
		} else {
			offset += n
		}
		c.Infof("uploaded %s of %s", humanBytes(offset), humanBytes(st.Size()))
	}
	return up.UploadID, nil
}

// exportIDOf reads the id of the export file from the detail of a finished
// export task ("transfer <id>").
func exportIDOf(taskBody []byte) (string, error) {
	v, err := decode(taskBody)
	if err != nil {
		return "", err
	}
	d := cell(lookup(v, "detail"), "")
	if id, ok := strings.CutPrefix(d, "transfer "); ok && id != "" {
		return strings.TrimSpace(id), nil
	}
	return "", fmt.Errorf("the finished task names no export file (detail %q)", d)
}

// downloadExport streams an export file to a local path. A partial file
// "<out>.part" is continued with a range request; at the end the SHA-256 of
// the file is compared with the one the server recorded.
func (c *Ctx) downloadExport(id, out string) error {
	cl, err := c.Client()
	if err != nil {
		return err
	}
	meta, err := cl.Call(c.Ctx, "getDataExport", Request{Path: map[string]string{"exportId": id}})
	if err != nil {
		return c.problem(err)
	}
	var info struct {
		SHA256    string `json:"sha256"`
		SizeBytes int64  `json:"sizeBytes"`
	}
	if err := meta.JSON(&info); err != nil {
		return exitf(ExitFailure, "the export answer is not JSON: %v", err)
	}
	if out == "-" {
		resp, err := cl.Do(c.Ctx, "downloadDataExport", Request{Path: map[string]string{"exportId": id}})
		if err != nil {
			return c.problem(err)
		}
		defer resp.Body.Close()
		if _, err := io.Copy(c.Out(), resp.Body); err != nil {
			return exitf(ExitConnect, "download: %v", err)
		}
		return nil
	}
	if _, err := os.Stat(out); err == nil {
		return usagef("%s exists already; choose another name or remove it", out)
	}
	part := out + ".part"
	var have int64
	if st, err := os.Stat(part); err == nil {
		have = st.Size()
	}
	hdr := map[string]string{}
	if have > 0 && have < info.SizeBytes {
		hdr["Range"] = fmt.Sprintf("bytes=%d-", have)
	} else {
		have = 0
	}
	resp, err := cl.Do(c.Ctx, "downloadDataExport", Request{Path: map[string]string{"exportId": id}, Header: hdr})
	if err != nil {
		return c.problem(err)
	}
	defer resp.Body.Close()
	flags := os.O_WRONLY | os.O_CREATE
	if resp.StatusCode == http.StatusPartialContent && have > 0 {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
		have = 0
	}
	f, err := os.OpenFile(part, flags, 0o600)
	if err != nil {
		return exitf(ExitFailure, "%v", err)
	}
	n, err := io.Copy(f, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return exitf(ExitConnect, "download interrupted after %s: %v\nrun the same command again to continue (the partial file is %s)", humanBytes(have+n), err, part)
	}
	rf, err := os.Open(part)
	if err != nil {
		return exitf(ExitFailure, "%v", err)
	}
	sum, err := fileSHA256(rf)
	rf.Close()
	if err != nil {
		return exitf(ExitFailure, "%v", err)
	}
	if info.SHA256 != "" && !strings.EqualFold(sum, info.SHA256) {
		return exitf(ExitFailure, "the SHA-256 of %s (%s) is not the one of the export (%s); it was left as %s", out, sum, info.SHA256, part)
	}
	if err := os.Rename(part, out); err != nil {
		return exitf(ExitFailure, "%v", err)
	}
	c.Infof("saved %s (%s, sha256 %s)", out, humanBytes(have+n), sum)
	return nil
}

func exportDownloadCommand() *Command {
	var out string
	return &Command{
		Name:  "export download",
		Short: "download an export file (a table CSV or a database archive) and check its SHA-256",
		Usage: "EXPORT-ID --out FILE",
		Ops:   []string{"getDataExport", "downloadDataExport"},
		Long:  "A broken download is continued by running the same command again: the partial file FILE.part is extended with a range request.",
		Flags: func(fs *flag.FlagSet) {
			fs.StringVar(&out, "out", "", "file to write ('-' is the standard output; required)")
		},
		Run: func(c *Ctx, args []string) error {
			if len(args) != 1 || out == "" {
				return usagef("export download takes an export id and --out FILE")
			}
			return c.downloadExport(args[0], out)
		},
	}
}

// startAndWait calls an operation that starts a task and, when the command
// has to deliver a file or must go on after the task, waits for it. It returns
// the last body of the task.
func (c *Ctx) startAndWait(op string, req Request) ([]byte, error) {
	resp, err := c.Call(op, req)
	if err != nil {
		return nil, c.problem(err)
	}
	if resp.Status != 202 {
		return nil, exitf(ExitFailure, "%s answered %d, not a task", op, resp.Status)
	}
	v, err := decode(resp.Body)
	if err != nil {
		return nil, exitf(ExitFailure, "the task answer is not JSON")
	}
	id := cell(lookup(v, "id"), "")
	body, state, werr := c.waitTask(id)
	if werr != nil {
		return body, werr
	}
	if state != "done" {
		msg := cell(lookup(mustDecode(body), "error.message"), "")
		return body, exitf(ExitTaskFailed, "task %s is %s: %s", id, state, msg)
	}
	return body, nil
}

func mustDecode(b []byte) any { v, _ := decode(b); return v }

// transferCommands are the commands of the table and database export and import.
func transferCommands() []*Command {
	csvFlags := []FlagSpec{
		{Name: "delimiter", Body: "delimiter", Kind: "string", Help: "field separator: , ; | : or a tab"},
		{Name: "encoding", Body: "encoding", Kind: "string", Help: "character set of the file (UTF8, LATIN1, WIN1252 ...)"},
		{Name: "null-string", Body: "nullString", Kind: "string", Help: "text that stands for NULL"},
		{Name: "quote", Body: "quote", Kind: "string", Help: "quote character"},
		{Name: "columns", Body: "columns", Kind: "list", Help: "columns to export or import, comma separated"},
		{Name: "compression", Body: "compression", Kind: "string", Help: "none or gzip"},
	}
	exportT := Spec{Name: "table export", Op: "exportTable", Args: []ArgSpec{{Name: "DB/SCHEMA.TABLE", Kind: ArgTable}}, SendBody: true,
		Flags: append([]FlagSpec{
			{Name: "header", Body: "header", Kind: "bool", Help: "write a header line (default true)"},
			{Name: "spreadsheet-safe", Body: "spreadsheetSafe", Kind: "bool", Help: "protect cells that start with = + - @ (default true)"},
			{Name: "utf8-bom", Body: "utf8Bom", Kind: "bool", Help: "start the file with a byte order mark"},
			{Name: "retention-hours", Body: "retentionHours", Kind: "int", Help: "hours the file is kept on the server"},
			{Name: "acknowledge-other-roles-code", Body: "acknowledgeOtherRolesCode", Kind: "bool", Help: "accept that code of other roles runs while the table is read"},
		}, csvFlags[:]...)}
	importT := Spec{Name: "table import", Op: "importTable", Args: []ArgSpec{{Name: "DB/SCHEMA.TABLE", Kind: ArgTable}}, SendBody: true,
		Flags: append([]FlagSpec{
			{Name: "header", Body: "header", Kind: "string", Help: "none, skip or match"},
			{Name: "keep-upload", Body: "keepUpload", Kind: "bool", Help: "keep the uploaded file after the import"},
			{Name: "skip-bom", Body: "skipBom", Kind: "bool", Help: "skip a byte order mark (default true)"},
			{Name: "force-null", Body: "forceNull", Kind: "list", Help: "columns where the NULL text is always NULL"},
			{Name: "force-not-null", Body: "forceNotNull", Kind: "list", Help: "columns where the NULL text is a value"},
		}, csvFlags[:]...)}
	dbExport := Spec{Name: "database export", Op: "exportDatabase", Args: []ArgSpec{{Name: "DATABASE", Kind: ArgDatabase}}, SendBody: true,
		Flags: []FlagSpec{
			{Name: "data-mode", Body: "dataMode", Kind: "string", Help: "all (structure and rows) or none (structure only)"},
			{Name: "retention-hours", Body: "retentionHours", Kind: "int", Help: "hours the archive is kept on the server"},
			{Name: "acknowledge-large-objects-lost", Body: "acknowledgeLargeObjectsLost", Kind: "bool", Help: "accept that large objects are not in the archive"},
		}}
	dbImport := Spec{Name: "database import", Op: "importDatabase", SendBody: true,
		Flags: []FlagSpec{
			{Name: "name", Body: "database", Kind: "string", Help: "name of the new database (default: the name in the archive)"},
			{Name: "expected-sha256", Body: "expectedSha256", Kind: "string", Help: "SHA-256 the archive must have"},
			{Name: "keep-on-failure", Body: "keepOnFailure", Kind: "bool", Help: "keep the private database when the import fails"},
			{Name: "on-foreign-key-violation", Body: "onForeignKeyViolation", Kind: "string", Help: "fail or keepNotValid"},
			{Name: "acknowledge-ledger-restart", Body: "acknowledgeLedgerRestart", Kind: "bool", Help: "accept that ledger chains start again"},
		}}
	validate := Spec{Name: "database validate-archive", Op: "validateDatabaseArchive"}

	var (
		tout, tfile, tresume string
		dout, dfile, dresume string
		vfile, vresume       string
	)
	mk := func(name, short, op string, s Spec, kind string) *Command {
		_ = kind
		return &Command{Name: name, Short: short, Ops: []string{op}}
	}
	_ = mk

	tableExport := &Command{Name: "table export", Short: "export a table to a CSV file (--out downloads it when the task is done)", Usage: "DB/SCHEMA.TABLE [--out FILE] [flags]",
		Ops: []string{"exportTable", "getTask", "getDataExport", "downloadDataExport"}}
	var teb *bound
	tableExport.Flags = func(fs *flag.FlagSet) {
		teb = exportT.bind(fs)
		fs.StringVar(&tout, "out", "", "wait for the export and save the file here")
	}
	tableExport.Run = func(c *Ctx, args []string) error {
		req, err := teb.request(args)
		if err != nil {
			return err
		}
		if tout == "" {
			resp, err := c.Call("exportTable", req)
			if err != nil {
				return c.problem(err)
			}
			return c.show(exportT, resp)
		}
		body, err := c.startAndWait("exportTable", req)
		if err != nil {
			return err
		}
		id, err := exportIDOf(body)
		if err != nil {
			return exitf(ExitFailure, "%v", err)
		}
		return c.downloadExport(id, tout)
	}

	tableImport := &Command{Name: "table import", Short: "upload a CSV file and import it into a table", Usage: "DB/SCHEMA.TABLE --file FILE [flags]",
		Ops: []string{"importTable", "createDataUpload", "getDataUpload", "uploadDataChunk"}}
	var tib *bound
	tableImport.Flags = func(fs *flag.FlagSet) {
		tib = importT.bind(fs)
		fs.StringVar(&tfile, "file", "", "CSV file to import (required)")
		fs.StringVar(&tresume, "resume-upload", "", "continue the upload with this id instead of making a new one")
	}
	tableImport.Run = func(c *Ctx, args []string) error {
		if tfile == "" {
			return usagef("table import needs --file")
		}
		req, err := tib.request(args)
		if err != nil {
			return err
		}
		id, err := c.uploadFile(tfile, "tableImport", tresume)
		if err != nil {
			return err
		}
		body := req.Body.(map[string]any)
		body["uploadId"] = id
		resp, err := c.Call("importTable", req)
		if err != nil {
			return c.problem(err)
		}
		return c.show(importT, resp)
	}

	databaseExport := &Command{Name: "database export", Short: "export a database as an archive (--out downloads it when the task is done)", Usage: "DATABASE [--out FILE] [flags]",
		Ops: []string{"exportDatabase", "getTask", "getDataExport", "downloadDataExport"}}
	var deb *bound
	databaseExport.Flags = func(fs *flag.FlagSet) {
		deb = dbExport.bind(fs)
		fs.StringVar(&dout, "out", "", "wait for the export and save the archive here")
	}
	databaseExport.Run = func(c *Ctx, args []string) error {
		req, err := deb.request(args)
		if err != nil {
			return err
		}
		if dout == "" {
			resp, err := c.Call("exportDatabase", req)
			if err != nil {
				return c.problem(err)
			}
			return c.show(dbExport, resp)
		}
		body, err := c.startAndWait("exportDatabase", req)
		if err != nil {
			return err
		}
		id, err := exportIDOf(body)
		if err != nil {
			return exitf(ExitFailure, "%v", err)
		}
		return c.downloadExport(id, dout)
	}

	databaseImport := &Command{Name: "database import", Short: "upload a database archive and import it as a new database", Usage: "--file ARCHIVE [flags]",
		Ops: []string{"importDatabase", "createDataUpload", "getDataUpload", "uploadDataChunk"}}
	var dib *bound
	databaseImport.Flags = func(fs *flag.FlagSet) {
		dib = dbImport.bind(fs)
		fs.StringVar(&dfile, "file", "", "archive to import (required)")
		fs.StringVar(&dresume, "resume-upload", "", "continue the upload with this id instead of making a new one")
	}
	databaseImport.Run = func(c *Ctx, args []string) error {
		if dfile == "" {
			return usagef("database import needs --file")
		}
		req, err := dib.request(args)
		if err != nil {
			return err
		}
		id, err := c.uploadFile(dfile, "databaseArchive", dresume)
		if err != nil {
			return err
		}
		req.Body.(map[string]any)["uploadId"] = id
		resp, err := c.Call("importDatabase", req)
		if err != nil {
			return c.problem(err)
		}
		return c.show(dbImport, resp)
	}

	validateCmd := &Command{Name: "database validate-archive", Short: "upload a database archive and check it without importing it", Usage: "--file ARCHIVE",
		Ops: []string{"validateDatabaseArchive", "createDataUpload", "getDataUpload", "uploadDataChunk"}}
	validateCmd.Flags = func(fs *flag.FlagSet) {
		fs.StringVar(&vfile, "file", "", "archive to check (required)")
		fs.StringVar(&vresume, "resume-upload", "", "continue the upload with this id")
	}
	validateCmd.Run = func(c *Ctx, args []string) error {
		if vfile == "" {
			return usagef("database validate-archive needs --file")
		}
		id, err := c.uploadFile(vfile, "databaseArchive", vresume)
		if err != nil {
			return err
		}
		resp, err := c.Call("validateDatabaseArchive", Request{Path: map[string]string{"uploadId": id}})
		if err != nil {
			return c.problem(err)
		}
		c.Infof("upload %s; the report is in 'kingres-cli export upload-show %s' once the task is done", id, id)
		return c.show(validate, resp)
	}
	return []*Command{tableExport, tableImport, databaseExport, databaseImport, validateCmd, exportDownloadCommand()}
}
