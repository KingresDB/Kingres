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
	return c.uploadVia(path, purpose, resume, uploadOps{create: "createDataUpload", get: "getDataUpload", chunk: "uploadDataChunk"})
}

// uploadOps names the three operations of an upload: the data uploads of phase 14a and the uploads of release files of phase 19 have the same shape.
type uploadOps struct{ create, get, chunk string }

func (c *Ctx) uploadVia(path, purpose, resume string, ops uploadOps) (string, error) {
	f, err := os.Open(path) //nolint:gosec // the operator names the file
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
		resp, err := cl.Call(c.Ctx, ops.get, Request{Path: map[string]string{"uploadId": resume}})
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
		body := map[string]any{"sizeBytes": st.Size(), "fileName": filepath.Base(path), "sha256": sum}
		if purpose != "" {
			body["purpose"] = purpose
		}
		resp, err := cl.Call(c.Ctx, ops.create, Request{Body: body})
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
	if offset < 0 || offset > st.Size() {
		return up.UploadID, exitf(ExitFailure, "the server reports the offset %d for a file of %d bytes", offset, st.Size())
	}
	for offset < st.Size() {
		n := chunk
		if st.Size()-offset < n {
			n = st.Size() - offset
		}
		resp, err := cl.Do(c.Ctx, ops.chunk, Request{
			Path:          map[string]string{"uploadId": up.UploadID},
			Stream:        io.NewSectionReader(f, offset, n),
			ContentLength: n,
			ContentType:   "application/octet-stream",
			Header:        map[string]string{"Upload-Offset": strconv.FormatInt(offset, 10)},
		})
		if err == nil {
			resp.Body.Close()
			// The new offset must lie after the chunk's start and not beyond its end: an answer that
			// does not move forward is a failure, never a reason to send the same bytes for ever.
			v, perr := strconv.ParseInt(resp.Header.Get("Upload-Offset"), 10, 64)
			if perr == nil && v > offset && v <= offset+n {
				offset = v
				failures = 0
				c.Infof("uploaded %s of %s", humanBytes(offset), humanBytes(st.Size()))
				continue
			}
			err = fmt.Errorf("the server answered the offset %q after a chunk of %d bytes at %d", resp.Header.Get("Upload-Offset"), n, offset)
		}
		var ae *APIError
		if errors.As(err, &ae) && ae.Status != 409 {
			return up.UploadID, c.problem(err)
		}
		var ee *ExitError
		if errors.As(err, &ee) && ee.Code == ExitCanceled {
			return up.UploadID, err
		}
		failures++
		if failures > maxChunkFailures {
			return up.UploadID, fmt.Errorf("%w\nthe upload %s keeps what arrived; continue it with --resume-upload %s", err, up.UploadID, up.UploadID)
		}
		c.Infof("chunk at %d failed (%v); asking the server where it is (%d of %d)", offset, err, failures, maxChunkFailures)
		// Ask the server where it is and go on from there.
		r2, gerr := cl.Call(c.Ctx, ops.get, Request{Path: map[string]string{"uploadId": up.UploadID}})
		if gerr != nil {
			return up.UploadID, c.problem(gerr)
		}
		var cur dataUpload
		if r2.JSON(&cur) != nil || cur.Offset < 0 || cur.Offset > st.Size() {
			return up.UploadID, err
		}
		offset = cur.Offset
	}
	return up.UploadID, nil
}

// maxChunkFailures is how many failures in a row the upload takes, with no byte of progress between them.
const maxChunkFailures = 3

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

func exportDownloadCommand() *Command {
	var out string
	var unverified bool
	return &Command{
		Name:  "export download",
		Short: "download an export file (a table CSV or a database archive) and check its SHA-256",
		Usage: "EXPORT-ID --out FILE",
		Ops:   []string{"getDataExport", "downloadDataExport"},
		Long:  "A broken download is continued by running the same command again: the partial file FILE.part is extended with a range request.",
		Flags: func(fs *flag.FlagSet) {
			fs.StringVar(&out, "out", "", "file to write ('-' is the standard output; required)")
			fs.BoolVar(&unverified, "allow-unverified", false, "download an export whose record has no SHA-256 (only its size is checked)")
		},
		Run: func(c *Ctx, args []string) error {
			if len(args) != 1 || out == "" {
				return usagef("export download takes an export id and --out FILE")
			}
			return c.downloadExport(args[0], out, unverified)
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
		tout, tfile, tresume     string
		dout, dfile, dresume     string
		tunverified, dunverified bool
		vfile, vresume           string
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
		fs.BoolVar(&tunverified, "allow-unverified", false, "accept an export whose record has no SHA-256 (only its size is checked)")
	}
	tableExport.Run = func(c *Ctx, args []string) error {
		req, err := teb.request(c, args)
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
		return c.downloadExport(id, tout, tunverified)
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
		req, err := tib.request(c, args)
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
		fs.BoolVar(&dunverified, "allow-unverified", false, "accept an export whose record has no SHA-256 (only its size is checked)")
	}
	databaseExport.Run = func(c *Ctx, args []string) error {
		req, err := deb.request(c, args)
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
		return c.downloadExport(id, dout, dunverified)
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
		req, err := dib.request(c, args)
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
