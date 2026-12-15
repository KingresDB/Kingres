// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// transferFake is a fake of the upload, export and download operations.
type transferFake struct {
	mu        sync.Mutex
	uploaded  bytes.Buffer
	created   map[string]any
	offsets   []int64 // the offsets of the chunks that arrived
	dropAt    int64   // close the connection of the chunk at this offset once (-1: never)
	dropped   bool
	export    []byte // the content of the export file
	sha       string
	imports   []map[string]any
	rangeSeen []string
	// Faults of the export download.
	noSHA      bool   // the record has no sha256
	rangeHdr   string // Content-Range to send instead of the right one
	cutBy      int    // send this many bytes less than announced (a clean close)
	noOffset   bool   // answer a chunk without Upload-Offset
	sameOffset bool   // answer a chunk with the offset it started at
}

func newTransferFake(t *testing.T, export []byte) (*fake, *transferFake) {
	tf := &transferFake{dropAt: -1, export: export}
	sum := sha256.Sum256(export)
	tf.sha = hex.EncodeToString(sum[:])
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		tf.mu.Lock()
		defer tf.mu.Unlock()
		p := strings.TrimPrefix(r.URL.Path, "/api/v1")
		switch {
		case r.Method == "POST" && p == "/data-uploads":
			tf.created = jsonOf(t, body)
			writeJSONBody(w, 201, `{"uploadId":"42","state":"receiving","sizeBytes":`+fmt.Sprint(tf.created["sizeBytes"])+`,"offset":0,"chunkBytesMax":131072,"chunkAlign":65536,"sha256":null,"expiresAt":"2026-11-30T00:00:00Z"}`)
		case r.Method == "GET" && p == "/data-uploads/42":
			writeJSONBody(w, 200, `{"uploadId":"42","state":"receiving","sizeBytes":`+fmt.Sprint(tf.created["sizeBytes"])+`,"offset":`+strconv.Itoa(tf.uploaded.Len())+`,"chunkBytesMax":131072,"chunkAlign":65536,"sha256":null,"expiresAt":"2026-11-30T00:00:00Z"}`)
		case r.Method == "PATCH" && p == "/data-uploads/42":
			off, _ := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
			if tf.dropAt == off && !tf.dropped {
				tf.dropped = true
				hj := w.(http.Hijacker)
				c, _, _ := hj.Hijack()
				c.Close()
				return
			}
			if off != int64(tf.uploaded.Len()) {
				w.Header().Set("Upload-Offset", strconv.Itoa(tf.uploaded.Len()))
				problem(w, 409, "upload_offset_mismatch", "offset")
				return
			}
			if int64(len(body)) > 131072 || (len(body)%65536 != 0 && off+int64(len(body)) != int64(tf.created["sizeBytes"].(float64))) {
				problem(w, 400, "validation_failed", "chunk size")
				return
			}
			tf.offsets = append(tf.offsets, off)
			if !tf.sameOffset && !tf.noOffset { // a faulty server that ignores the chunk
				tf.uploaded.Write(body)
			}
			switch {
			case tf.sameOffset:
				w.Header().Set("Upload-Offset", strconv.FormatInt(off, 10))
			case !tf.noOffset:
				w.Header().Set("Upload-Offset", strconv.Itoa(tf.uploaded.Len()))
			}
			w.WriteHeader(204)
		case r.Method == "POST" && (strings.HasSuffix(p, "/export")):
			w.Header().Set("Location", "/api/v1/tasks/5")
			writeJSONBody(w, 202, `{"id":5,"kind":"table.export","state":"pending","progress":{"percent":0},"error":null,"subject":null,"detail":null,"cancellable":true,"createdAt":"x","updatedAt":"x","createdBy":"a"}`)
		case r.Method == "GET" && p == "/tasks/5":
			writeJSONBody(w, 200, `{"id":5,"kind":"table.export","state":"done","progress":{"percent":100},"error":null,"subject":null,"detail":"transfer 11","cancellable":false,"createdAt":"x","updatedAt":"x","createdBy":"a"}`)
		case r.Method == "GET" && p == "/data-exports/11":
			sha := `"` + tf.sha + `"`
			if tf.noSHA {
				sha = `null`
			}
			writeJSONBody(w, 200, `{"exportId":"11","kind":"table","state":"ready","sizeBytes":`+strconv.Itoa(len(tf.export))+`,"sha256":`+sha+`,"createdAt":"x","expiresAt":"x"}`)
		case r.Method == "GET" && p == "/data-exports/11/content":
			rg := r.Header.Get("Range")
			tf.rangeSeen = append(tf.rangeSeen, rg)
			data := tf.export
			status := 200
			if rg != "" {
				var from int
				fmt.Sscanf(rg, "bytes=%d-", &from)
				data = data[from:]
				status = 206
				cr := fmt.Sprintf("bytes %d-%d/%d", from, len(tf.export)-1, len(tf.export))
				if tf.rangeHdr != "" {
					cr = tf.rangeHdr
				}
				w.Header().Set("Content-Range", cr)
			}
			w.Header().Set("Content-Type", "text/csv")
			if tf.cutBy == 0 {
				w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			}
			w.WriteHeader(status)
			w.Write(data[:len(data)-tf.cutBy])
		case r.Method == "POST" && (p == "/database-imports" || strings.HasSuffix(p, "/import")):
			tf.imports = append(tf.imports, jsonOf(t, body))
			w.Header().Set("Location", "/api/v1/tasks/6")
			writeJSONBody(w, 202, `{"id":6,"kind":"table.import","state":"pending","progress":{"percent":0},"error":null,"subject":null,"detail":null,"cancellable":true,"createdAt":"x","updatedAt":"x","createdBy":"a"}`)
		case r.Method == "POST" && strings.HasSuffix(p, "/validation"):
			writeJSONBody(w, 202, `{"id":8,"kind":"archive.validate","state":"pending","progress":{"percent":0},"error":null,"subject":null,"detail":null,"cancellable":true,"createdAt":"x","updatedAt":"x","createdBy":"a"}`)
		default:
			problem(w, 404, "not_found", p)
		}
	})
	return f, tf
}

func randomFile(t *testing.T, dir, name string, n int) (string, []byte) {
	b := make([]byte, n)
	rand.New(rand.NewSource(1)).Read(b)
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p, b
}

func TestTableImportUploadsInChunks(t *testing.T) {
	f, tf := newTransferFake(t, nil)
	e := newEnv(t, f)
	size := 3*65536 + 100 // chunks of 131072, 131072 is not reached: 2 chunks of 2*65536 and 65536+100
	path, data := randomFile(t, e.dir, "orders.csv", size)
	code, out, errs := e.run("table", "import", "sales/public.orders", "--file", path, "--delimiter", ";", "--header", "match")
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, out, errs)
	}
	if !bytes.Equal(tf.uploaded.Bytes(), data) {
		t.Fatal("the uploaded bytes differ from the file")
	}
	if len(tf.offsets) != 2 || tf.offsets[0] != 0 || tf.offsets[1] != 131072 {
		t.Fatalf("chunk offsets %v", tf.offsets)
	}
	sum := sha256.Sum256(data)
	if tf.created["sha256"] != hex.EncodeToString(sum[:]) || tf.created["purpose"] != "tableImport" || tf.created["fileName"] != "orders.csv" || int(tf.created["sizeBytes"].(float64)) != size {
		t.Fatalf("upload request %v", tf.created)
	}
	if len(tf.imports) != 1 || tf.imports[0]["uploadId"] != "42" || tf.imports[0]["delimiter"] != ";" || tf.imports[0]["header"] != "match" {
		t.Fatalf("import request %v", tf.imports)
	}
	if !strings.Contains(errs, "uploaded") || !strings.Contains(out, "task 6") {
		t.Fatalf("out %q err %q", out, errs)
	}
	// The path of the last request names the table.
	if got := f.last().URL(); got != "/api/v1/databases/sales/schemas/public/tables/orders/import" {
		t.Fatalf("import path %s", got)
	}
}

func TestUploadResumesAfterABrokenChunk(t *testing.T) {
	f, tf := newTransferFake(t, nil)
	tf.dropAt = 131072
	e := newEnv(t, f)
	path, data := randomFile(t, e.dir, "big.csv", 5*65536+7)
	code, _, errs := e.run("table", "import", "sales/public.orders", "--file", path)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, errs)
	}
	if !bytes.Equal(tf.uploaded.Bytes(), data) || !tf.dropped {
		t.Fatalf("uploaded %d bytes of %d, dropped=%v", tf.uploaded.Len(), len(data), tf.dropped)
	}
}

func TestUploadResumeFlagContinuesAnEarlierUpload(t *testing.T) {
	f, tf := newTransferFake(t, nil)
	e := newEnv(t, f)
	path, data := randomFile(t, e.dir, "big.csv", 3*65536)
	// The first 65536 bytes are there already.
	tf.created = map[string]any{"sizeBytes": float64(len(data))}
	tf.uploaded.Write(data[:65536])
	code, _, errs := e.run("table", "import", "sales/public.orders", "--file", path, "--resume-upload", "42")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, errs)
	}
	if !bytes.Equal(tf.uploaded.Bytes(), data) || tf.offsets[0] != 65536 {
		t.Fatalf("offsets %v", tf.offsets)
	}
	// A file of another size is refused.
	other, _ := randomFile(t, e.dir, "other.csv", 100)
	if code, _, _ := e.run("table", "import", "sales/public.orders", "--file", other, "--resume-upload", "42"); code != ExitUsage {
		t.Fatalf("size mismatch: %d", code)
	}
}

func TestImportErrors(t *testing.T) {
	f, _ := newTransferFake(t, nil)
	e := newEnv(t, f)
	if code, _, _ := e.run("table", "import", "sales/public.orders"); code != ExitUsage {
		t.Fatalf("no file: %d", code)
	}
	if code, _, _ := e.run("table", "import", "sales/public.orders", "--file", filepath.Join(e.dir, "missing.csv")); code != ExitFailure {
		t.Fatalf("missing file: %d", code)
	}
	if code, _, _ := e.run("table", "import", "sales/public.orders", "--file", e.dir); code != ExitUsage {
		t.Fatalf("directory: %d", code)
	}
	// The server refuses the upload (data transfer disabled).
	f2 := newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
		problem(w, 403, "data_transfer_disabled", "off")
	})
	e2 := newEnv(t, f2)
	path, _ := randomFile(t, e2.dir, "x.csv", 10)
	if code, _, errs := e2.run("table", "import", "sales/public.orders", "--file", path); code != ExitForbidden || !strings.Contains(errs, "data_transfer_disabled") {
		t.Fatalf("refused: %d %q", code, errs)
	}
}

func TestTableExportDownloadsAndChecksTheFile(t *testing.T) {
	content := bytes.Repeat([]byte("id,name\n1,Ada\n"), 5000)
	f, tf := newTransferFake(t, content)
	e := newEnv(t, f)
	out := filepath.Join(e.dir, "orders.csv")
	code, stdout, errs := e.run("table", "export", "sales/public.orders", "--out", out, "--compression", "none", "--header=false", "--retention-hours", "2")
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, stdout, errs)
	}
	got, _ := os.ReadFile(out)
	if !bytes.Equal(got, content) {
		t.Fatal("the downloaded file differs")
	}
	if _, err := os.Stat(out + ".part"); err == nil {
		t.Fatal("the partial file is left")
	}
	if !strings.Contains(errs, "saved") || !strings.Contains(errs, tf.sha) {
		t.Fatalf("message %q", errs)
	}
	// The export request carried the options.
	var body map[string]any
	for _, r := range f.reqs {
		if r.Method == "POST" && strings.HasSuffix(r.Path, "/export") {
			body = jsonOf(t, r.Body)
		}
	}
	if body["compression"] != "none" || body["header"] != false || body["retentionHours"] != float64(2) {
		t.Fatalf("export body %v", body)
	}
	// An existing target is not overwritten.
	if code, _, errs := e.run("export", "download", "11", "--out", out); code != ExitUsage || !strings.Contains(errs, "exists") {
		t.Fatalf("overwrite: %d %q", code, errs)
	}
	// Without --out the export only starts.
	code, stdout, _ = e.run("table", "export", "sales/public.orders")
	if code != 0 || !strings.Contains(stdout, "task 5") {
		t.Fatalf("no out: %d %q", code, stdout)
	}
}

func TestDownloadContinuesAPartialFile(t *testing.T) {
	content := bytes.Repeat([]byte("0123456789"), 1000)
	f, tf := newTransferFake(t, content)
	e := newEnv(t, f)
	out := filepath.Join(e.dir, "x.csv")
	os.WriteFile(out+".part", content[:3000], 0o600)
	code, _, errs := e.run("export", "download", "11", "--out", out)
	if code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	got, _ := os.ReadFile(out)
	if !bytes.Equal(got, content) {
		t.Fatal("the continued file differs")
	}
	if len(tf.rangeSeen) != 1 || tf.rangeSeen[0] != "bytes=3000-" {
		t.Fatalf("ranges %v", tf.rangeSeen)
	}
	// A partial file whose bytes are wrong fails the checksum and is kept for a look.
	os.Remove(out)
	os.WriteFile(out+".part", bytes.Repeat([]byte("x"), 3000), 0o600)
	code, _, errs = e.run("export", "download", "11", "--out", out)
	if code != ExitFailure || !strings.Contains(errs, "SHA-256") {
		t.Fatalf("checksum: %d %q", code, errs)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("a file with a wrong checksum was moved into place")
	}
	// To the standard output.
	code, stdout, _ := e.run("export", "download", "11", "--out", "-")
	if code != 0 || stdout != string(content) {
		t.Fatalf("stdout download: %d %d bytes", code, len(stdout))
	}
}

func TestDatabaseArchiveCommands(t *testing.T) {
	archive := bytes.Repeat([]byte("PK"), 4096)
	f, tf := newTransferFake(t, archive)
	e := newEnv(t, f)
	path, _ := randomFile(t, e.dir, "sales.kdb", 70000)
	code, out, errs := e.run("database", "import", "--file", path, "--name", "sales2", "--keep-on-failure", "--on-foreign-key-violation", "keepNotValid")
	if code != 0 {
		t.Fatalf("import: %d %s", code, errs)
	}
	if tf.created["purpose"] != "databaseArchive" || len(tf.imports) != 1 || tf.imports[0]["database"] != "sales2" || tf.imports[0]["keepOnFailure"] != true || tf.imports[0]["uploadId"] != "42" {
		t.Fatalf("created %v imports %v", tf.created, tf.imports)
	}
	if !strings.Contains(out, "task 6") {
		t.Fatalf("out %q", out)
	}
	if got := f.last().URL(); got != "/api/v1/database-imports" {
		t.Fatalf("path %s", got)
	}
	// Validate only.
	tf.uploaded.Reset()
	if code, out, errs := e.run("database", "validate-archive", "--file", path); code != 0 || !strings.Contains(out, "task 8") {
		t.Fatalf("validate: %d %q %q", code, out, errs)
	}
	if got := f.last().URL(); got != "/api/v1/data-uploads/42/validation" {
		t.Fatalf("path %s", got)
	}
	// Export with a download.
	out2 := filepath.Join(e.dir, "sales-export.kdb")
	if code, _, errs := e.run("database", "export", "sales", "--out", out2, "--data-mode", "none"); code != 0 {
		t.Fatalf("export: %d %s", code, errs)
	}
	if b, _ := os.ReadFile(out2); !bytes.Equal(b, archive) {
		t.Fatal("archive differs")
	}
}

// The hint printed after a validation names a command that exists.
func TestValidateArchiveHintNamesARealCommand(t *testing.T) {
	archive := bytes.Repeat([]byte("PK"), 4096)
	f, _ := newTransferFake(t, archive)
	e := newEnv(t, f)
	path, _ := randomFile(t, e.dir, "sales.kdb", 70000)
	code, out, errs := e.run("database", "validate-archive", "--file", path)
	if code != 0 {
		t.Fatalf("validate: %d %q %q", code, out, errs)
	}
	all := out + errs
	if !strings.Contains(all, "kingres-cli upload show 42") || strings.Contains(all, "upload-show") {
		t.Fatalf("hint %q", all)
	}
	if code, _, errs := e.run("upload", "show", "--help"); code == 2 && strings.Contains(errs, "unknown command") {
		t.Fatalf("upload show is not a command: %s", errs)
	}
}
