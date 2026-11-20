package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

// lootTaskDir creates an engagement-owned task and its workspace files.
func lootTaskDir(t *testing.T, s *Server, eid int64, files map[string]string) int64 {
	t.Helper()
	expID, err := s.m.pg.CreateExploration("loot task", "")
	if err != nil {
		t.Fatal(err)
	}
	var tid int64
	if err := s.m.pg.QueryRow(`INSERT INTO tasks(name,description,goal,exploration_id,engagement_id) VALUES('loot task','','',$1,$2) RETURNING id`, expID, eid).Scan(&tid); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(s.m.dir, "tasks", fmt.Sprint(tid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return tid
}

func lootWriteGzip(t *testing.T, path string, data []byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	if _, err := gz.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestLootSameUserCrossEngagementRejected(t *testing.T) {
	s, _ := collaborationFixture(t)
	uid, token := collaborationUser(t, s, "loot-owner", false)
	eidA := collaborationEngagement(t, s, "loot-a", uid, "operator")
	eidB := collaborationEngagement(t, s, "loot-b", uid, "operator")
	tidA := lootTaskDir(t, s, eidA, map[string]string{"mine.txt": "mine"})
	tidB := lootTaskDir(t, s, eidB, map[string]string{"secret.txt": "foreign"})
	base := fmt.Sprintf("/api/collab/engagements/%d/loot", eidA)
	foreignDump := fmt.Sprintf("loot-dumps/%d", eidB)
	if err := os.MkdirAll(filepath.Join(s.m.dir, foreignDump), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.m.dir, foreignDump, "secret.txt"), []byte("foreign dump"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Membership in both engagements must not widen either engagement's paths.
	for _, root := range []string{fmt.Sprintf("tasks/%d", tidB), foreignDump} {
		for _, endpoint := range []string{"browse", "stat", "preview", "download"} {
			t.Run(root+"/"+endpoint, func(t *testing.T) {
				path := root
				if endpoint != "browse" {
					path += "/secret.txt"
				}
				w := collaborationRequest(s, token, "GET", base+"/"+endpoint+"?path="+url.QueryEscape(path), "")
				if w.Code != 400 && w.Code != 404 {
					t.Fatalf("foreign path: status=%d body=%s", w.Code, w.Body.String())
				}
			})
		}
		for _, body := range []string{
			fmt.Sprintf(`{"source":%q,"dest":"loot-dumps/%d","name":"foreign-source"}`, root, eidA),
			fmt.Sprintf(`{"source":"tasks/%d","dest":%q,"name":"foreign-dest"}`, tidA, root),
		} {
			w := collaborationRequest(s, token, "POST", base+"/dump", body)
			if w.Code != 400 && w.Code != 404 {
				t.Fatalf("foreign dump source/dest: status=%d body=%s", w.Code, w.Body.String())
			}
		}
	}
	for _, item := range []struct {
		eid int64
		tid int64
	}{{eidA, tidA}, {eidB, tidB}} {
		w := collaborationRequest(s, token, "GET", fmt.Sprintf("/api/collab/engagements/%d/loot/browse?path=tasks/%d", item.eid, item.tid), "")
		if w.Code != 200 {
			t.Fatalf("own task browse: status=%d body=%s", w.Code, w.Body.String())
		}
	}
	_, outsider := collaborationUser(t, s, "loot-outsider", false)
	if w := collaborationRequest(s, outsider, "GET", base, ""); w.Code != 404 {
		t.Fatalf("nonmember inventory: status=%d", w.Code)
	}
	if w := collaborationRequest(s, "", "GET", base, ""); w.Code != 401 {
		t.Fatalf("unauthenticated inventory: status=%d", w.Code)
	}
}

func TestLootSymlinksAndTraversalRejected(t *testing.T) {
	s, _ := collaborationFixture(t)
	uid, token := collaborationUser(t, s, "loot-links", false)
	eid := collaborationEngagement(t, s, "loot-links", uid, "operator")
	tid := lootTaskDir(t, s, eid, map[string]string{"safe.txt": "safe", "nested/inner.txt": "inner"})
	base := fmt.Sprintf("/api/collab/engagements/%d/loot", eid)
	root := fmt.Sprintf("tasks/%d", tid)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.m.dir, root, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(s.m.dir, root, "safe.txt"), filepath.Join(s.m.dir, root, "local-link.txt")); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{"browse", "stat", "preview", "download"} {
		path := root + "/escape"
		if endpoint != "browse" {
			path += "/secret.txt"
		}
		w := collaborationRequest(s, token, "GET", base+"/"+endpoint+"?path="+url.QueryEscape(path), "")
		if w.Code != 400 && w.Code != 404 {
			t.Fatalf("escaping symlink %s: status=%d body=%s", endpoint, w.Code, w.Body.String())
		}
	}
	for _, path := range []string{root + "/local-link.txt", root + "/nested/../safe.txt", root + "/../" + fmt.Sprint(tid) + "/safe.txt", "../" + root + "/safe.txt"} {
		w := collaborationRequest(s, token, "GET", base+"/preview?path="+url.QueryEscape(path), "")
		if w.Code != 400 && w.Code != 404 {
			t.Fatalf("symlink/traversal %q: status=%d body=%s", path, w.Code, w.Body.String())
		}
	}
	fifo := filepath.Join(s.m.dir, root, "pipe.csv")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{"stat", "preview", "download"} {
		t.Run("FIFO/"+endpoint, func(t *testing.T) {
			status := make(chan int, 1)
			go func() {
				status <- collaborationRequest(s, token, "GET", base+"/"+endpoint+"?path="+url.QueryEscape(root+"/pipe.csv"), "").Code
			}()
			select {
			case code := <-status:
				if code != 400 && code != 404 {
					t.Fatalf("FIFO: status=%d", code)
				}
			case <-time.After(5 * time.Second):
				// Release a regressed blocking open before failing the test.
				f, err := os.OpenFile(fifo, os.O_RDWR|syscall.O_NONBLOCK, 0)
				if err == nil {
					f.Close()
				}
				t.Fatalf("FIFO %s blocked before regular-file rejection: unblock err=%v", endpoint, err)
			}
		})
	}
	ownDump := fmt.Sprintf("loot-dumps/%d", eid)
	if err := os.MkdirAll(filepath.Join(s.m.dir, ownDump), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.m.dir, ownDump, "safe.txt"), []byte("safe dump"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Reject symlinks at validated task and dump boundaries, not just below them.
	for _, rel := range []string{root, "tasks", ownDump, "loot-dumps"} {
		t.Run(rel, func(t *testing.T) {
			original := filepath.Join(s.m.dir, rel)
			saved := original + "-saved"
			if err := os.Rename(original, saved); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Remove(original); err != nil {
					t.Error(err)
				}
				if err := os.Rename(saved, original); err != nil {
					t.Error(err)
				}
			})
			if err := os.Symlink(saved, original); err != nil {
				t.Fatal(err)
			}
			boundary := root
			if strings.HasPrefix(rel, "loot-dumps") {
				boundary = ownDump
			}
			for _, endpoint := range []string{"browse", "stat", "preview", "download"} {
				path := boundary
				if endpoint != "browse" {
					path += "/safe.txt"
				}
				w := collaborationRequest(s, token, "GET", base+"/"+endpoint+"?path="+url.QueryEscape(path), "")
				if w.Code != 400 && w.Code != 404 {
					t.Fatalf("symlink boundary %s: status=%d body=%s", endpoint, w.Code, w.Body.String())
				}
			}
		})
	}
}

func TestLootRowsEOFAndBinaryOmission(t *testing.T) {
	s, _ := collaborationFixture(t)
	uid, token := collaborationUser(t, s, "loot-rows", false)
	eid := collaborationEngagement(t, s, "loot-rows", uid, "viewer")
	tid := lootTaskDir(t, s, eid, nil)
	root := fmt.Sprintf("tasks/%d", tid)
	base := fmt.Sprintf("/api/collab/engagements/%d/loot", eid)
	for _, tc := range []struct {
		name string
		data string
		rows int64
	}{
		{"empty.csv", "", 0},
		{"empty.csv.gz", "", 0},
		{"full.csv", "a\nb\n", 2},
		{"full.csv.gz", "a\nb\n", 2},
		{"partial.csv", "a\nb\nc", 3},
		{"partial.csv.gz", "a\nb\nc", 3},
		{"single.jsonl.gz", `{"one":1}`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(s.m.dir, root, tc.name)
			if strings.HasSuffix(tc.name, ".gz") {
				lootWriteGzip(t, path, []byte(tc.data))
			} else if err := os.WriteFile(path, []byte(tc.data), 0o644); err != nil {
				t.Fatal(err)
			}
			w := collaborationRequest(s, token, "GET", base+"/stat?path="+url.QueryEscape(root+"/"+tc.name), "")
			if w.Code != 200 {
				t.Fatalf("stat: status=%d body=%s", w.Code, w.Body.String())
			}
			var st struct {
				Size      int64  `json:"size"`
				Rows      *int64 `json:"rows"`
				RowsExact *bool  `json:"rows_exact"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
				t.Fatal(err)
			}
			if st.Rows == nil || *st.Rows != tc.rows || st.RowsExact == nil || !*st.RowsExact {
				t.Fatalf("want %d exact rows: %s", tc.rows, w.Body.String())
			}
			info, err := os.Stat(path)
			if err != nil || st.Size != info.Size() {
				t.Fatalf("stat size: response=%d err=%v", st.Size, err)
			}
		})
	}
	for _, name := range []string{"binary.png", "binary.dat", "binary.bin.gz", "binary.csv", "binary.csv.gz"} {
		path := filepath.Join(s.m.dir, root, name)
		if strings.HasSuffix(name, ".gz") {
			lootWriteGzip(t, path, []byte{0, 1, 0xff, '\n'})
		} else if err := os.WriteFile(path, []byte{0, 1, 0xff, '\n'}, 0o644); err != nil {
			t.Fatal(err)
		}
		w := collaborationRequest(s, token, "GET", base+"/stat?path="+url.QueryEscape(root+"/"+name), "")
		var st map[string]json.RawMessage
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &st) != nil {
			t.Fatalf("binary stat: status=%d body=%s", w.Code, w.Body.String())
		}
		if _, ok := st["rows"]; ok {
			t.Fatalf("binary rows must be omitted: %s", w.Body.String())
		}
		if _, ok := st["rows_exact"]; ok {
			t.Fatalf("binary rows_exact must be omitted: %s", w.Body.String())
		}
	}

	// Both a bad header and a bad checksum must surface an HTTP error.
	lootWriteGzip(t, filepath.Join(s.m.dir, root, "checksum.csv.gz"), []byte("a\nb\n"))
	corrupt, err := os.ReadFile(filepath.Join(s.m.dir, root, "checksum.csv.gz"))
	if err != nil {
		t.Fatal(err)
	}
	corrupt[len(corrupt)-8] ^= 0xff
	if err := os.WriteFile(filepath.Join(s.m.dir, root, "checksum.csv.gz"), corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.m.dir, root, "header.csv.gz"), []byte{0x1f, 0x8b, 0, 0}, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"header.csv.gz", "checksum.csv.gz"} {
		for _, endpoint := range []string{"stat", "preview"} {
			w := collaborationRequest(s, token, "GET", base+"/"+endpoint+"?path="+url.QueryEscape(root+"/"+name), "")
			if w.Code < 400 || w.Code >= 500 {
				t.Fatalf("corrupt gzip %s/%s: status=%d body=%s", endpoint, name, w.Code, w.Body.String())
			}
		}
	}
}

func TestLootGzipRowBudget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget.csv.gz")
	lootWriteGzip(t, path, []byte("a\nb\nc"))
	for _, tc := range []struct {
		budget int64
		rows   int64
		exact  bool
	}{
		{0, 0, false},
		{3, 1, false},
		{4, 2, false},
		{5, 3, true},
	} {
		t.Run(fmt.Sprint(tc.budget), func(t *testing.T) {
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			rows, exact, binary, err := scanLootRows(context.Background(), f, tc.budget)
			if err != nil || binary || rows != tc.rows || exact != tc.exact {
				t.Fatalf("budget=%d: rows=%d exact=%v binary=%v err=%v; want rows=%d exact=%v", tc.budget, rows, exact, binary, err, tc.rows, tc.exact)
			}
		})
	}
}

func TestLootPreviewCapsAndUTF8Boundary(t *testing.T) {
	s, _ := collaborationFixture(t)
	uid, token := collaborationUser(t, s, "loot-preview", false)
	eid := collaborationEngagement(t, s, "loot-preview", uid, "viewer")
	tid := lootTaskDir(t, s, eid, nil)
	root := fmt.Sprintf("tasks/%d", tid)
	base := fmt.Sprintf("/api/collab/engagements/%d/loot", eid)
	for _, tc := range []struct {
		name      string
		data      string
		want      string
		binary    bool
		truncated bool
	}{
		{name: "empty.txt"},
		{name: "binary.dat", data: string([]byte{0, 1, 0xff}), binary: true},
		{name: "invalid.txt", data: string([]byte{'a', 0xff, 'b'}), binary: true},
		{name: "bytes-exact.txt", data: strings.Repeat("x", 64<<10), want: strings.Repeat("x", 64<<10)},
		{name: "bytes-over.txt", data: strings.Repeat("x", (64<<10)+1), want: strings.Repeat("x", 64<<10), truncated: true},
		{name: "utf8-split.txt", data: strings.Repeat("x", (64<<10)-1) + "éz", want: strings.Repeat("x", (64<<10)-1), truncated: true},
		{name: "utf8-aligned.txt", data: strings.Repeat("é", 32<<10) + "z", want: strings.Repeat("é", 32<<10), truncated: true},
		{name: "lines-exact.txt", data: strings.Repeat("line\n", 200), want: strings.Repeat("line\n", 200)},
		{name: "lines-over.txt", data: strings.Repeat("line\n", 300), want: strings.Repeat("line\n", 200), truncated: true},
		{name: "lines-partial.txt", data: strings.Repeat("line\n", 200) + "tail", want: strings.Repeat("line\n", 200), truncated: true},
		{name: "gzip.csv.gz", data: strings.Repeat("line\n", 300), want: strings.Repeat("line\n", 200), truncated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(s.m.dir, root, tc.name)
			if strings.HasSuffix(tc.name, ".gz") {
				lootWriteGzip(t, path, []byte(tc.data))
			} else if err := os.WriteFile(path, []byte(tc.data), 0o644); err != nil {
				t.Fatal(err)
			}
			w := collaborationRequest(s, token, "GET", base+"/preview?path="+url.QueryEscape(root+"/"+tc.name), "")
			if w.Code != 200 {
				t.Fatalf("preview: status=%d body=%s", w.Code, w.Body.String())
			}
			var pr struct {
				Content   string `json:"content"`
				Binary    bool   `json:"binary"`
				Truncated bool   `json:"truncated"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &pr); err != nil {
				t.Fatal(err)
			}
			if pr.Binary != tc.binary || pr.Truncated != tc.truncated || pr.Content != tc.want {
				t.Fatalf("preview: binary=%v truncated=%v bytes=%d; want binary=%v truncated=%v bytes=%d", pr.Binary, pr.Truncated, len(pr.Content), tc.binary, tc.truncated, len(tc.want))
			}
			if !utf8.ValidString(pr.Content) || len(pr.Content) > 64<<10 || strings.Count(pr.Content, "\n") > 200 {
				t.Fatal("preview exceeded UTF-8/byte/line limits")
			}
		})
	}
}

func TestLootDumpChosenFolderContentsAndCleanup(t *testing.T) {
	s, _ := collaborationFixture(t)
	uid, token := collaborationUser(t, s, "loot-dumper", false)
	eid := collaborationEngagement(t, s, "loot-dump", uid, "operator")
	tid := lootTaskDir(t, s, eid, map[string]string{"root.txt": "root content", "nested/sub.txt": "sub content", "empty.txt": ""})
	base := fmt.Sprintf("/api/collab/engagements/%d/loot", eid)
	source := fmt.Sprintf("tasks/%d", tid)
	dest := fmt.Sprintf("loot-dumps/%d/chosen", eid)
	destPath := filepath.Join(s.m.dir, dest)
	if err := os.MkdirAll(destPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destPath, "loot-dump.tar.gz"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"source":%q,"dest":%q,"name":"loot-dump"}`, source, dest)
	w := collaborationRequest(s, token, "POST", base+"/dump", body)
	if w.Code != 200 {
		t.Fatalf("dump: status=%d body=%s", w.Code, w.Body.String())
	}
	var dump struct {
		OK   bool   `json:"ok"`
		Path string `json:"path"`
		Size int64  `json:"size"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &dump); err != nil {
		t.Fatal(err)
	}
	if !dump.OK || filepath.ToSlash(filepath.Dir(dump.Path)) != dest || !strings.HasPrefix(filepath.Base(dump.Path), "loot-dump-") || !strings.HasSuffix(dump.Path, ".tar.gz") {
		t.Fatalf("chosen destination: %s", w.Body.String())
	}
	archivePath := filepath.Join(s.m.dir, dump.Path)
	archive, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(archive)) != dump.Size || dump.Size == 0 {
		t.Fatalf("archive size=%d response=%d", len(archive), dump.Size)
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	files := map[string]string{}
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Typeflag == tar.TypeDir {
			continue
		}
		if header.Typeflag != tar.TypeReg || header.Name != filepath.ToSlash(filepath.Clean(header.Name)) || strings.HasPrefix(header.Name, "/") || strings.Contains(header.Name, "../") {
			t.Fatalf("unexpected archive entry: %s type=%d", header.Name, header.Typeflag)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := files[header.Name]; exists {
			t.Fatalf("duplicate archive entry: %s", header.Name)
		}
		files[header.Name] = string(data)
	}
	if _, err := io.Copy(io.Discard, gz); err != nil {
		t.Fatalf("archive gzip trailer: %v", err)
	}
	if !reflect.DeepEqual(files, map[string]string{"root.txt": "root content", "nested/sub.txt": "sub content", "empty.txt": ""}) {
		t.Fatalf("archive contents: %v", files)
	}
	w = collaborationRequest(s, token, "GET", base+"/download?path="+url.QueryEscape(dump.Path), "")
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), archive) || !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("archive download: status=%d", w.Code)
	}
	w = collaborationRequest(s, token, "POST", base+"/dump", body)
	second := dump
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &second) != nil || !second.OK || second.Path == dump.Path || filepath.ToSlash(filepath.Dir(second.Path)) != dest {
		t.Fatalf("repeated name must create distinct archive: status=%d body=%s", w.Code, w.Body.String())
	}
	if info, err := os.Stat(filepath.Join(s.m.dir, second.Path)); err != nil || info.Size() != second.Size || second.Size == 0 {
		t.Fatalf("second archive missing/size mismatch: err=%v", err)
	}

	// Failed writes must leave existing files intact and publish no partial archive.
	var failures []string
	for _, name := range []string{"../escape", "nested/name", `nested\name`, "..", "/absolute"} {
		failures = append(failures, fmt.Sprintf(`{"source":%q,"dest":%q,"name":%q}`, source, dest, name))
	}
	failures = append(failures,
		fmt.Sprintf(`{"source":%q,"dest":%q,"name":"self"}`, dest, dest),
		fmt.Sprintf(`{"source":%q,"dest":%q,"name":"descendant"}`, fmt.Sprintf("loot-dumps/%d", eid), dest),
		fmt.Sprintf(`{"source":%q,"dest":%q,"name":"task-self"}`, source, source),
		fmt.Sprintf(`{"source":%q,"dest":%q,"name":"parent"}`, source, dest+"/../chosen"),
		fmt.Sprintf(`{"source":"tasks/99999999","dest":%q,"name":"missing"}`, dest),
	)
	for _, request := range failures {
		w := collaborationRequest(s, token, "POST", base+"/dump", request)
		if w.Code < 400 || w.Code >= 500 {
			t.Fatalf("unsafe dump accepted/internal error: status=%d request=%s body=%s", w.Code, request, w.Body.String())
		}
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.m.dir, source, "zz-escape")); err != nil {
		t.Fatal(err)
	}
	w = collaborationRequest(s, token, "POST", base+"/dump", fmt.Sprintf(`{"source":%q,"dest":%q,"name":"broken"}`, source, dest))
	if w.Code < 400 || w.Code >= 500 {
		t.Fatalf("escaping source entry: status=%d body=%s", w.Code, w.Body.String())
	}
	if err := os.Remove(filepath.Join(s.m.dir, source, "zz-escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.m.dir, fmt.Sprintf("loot-dumps/%d", eid), "escape")); err != nil {
		t.Fatal(err)
	}
	for _, request := range []string{
		fmt.Sprintf(`{"source":%q,"dest":"loot-dumps/%d/escape","name":"dest-link"}`, source, eid),
		fmt.Sprintf(`{"source":"loot-dumps/%d/escape","dest":%q,"name":"source-link"}`, eid, dest),
	} {
		w := collaborationRequest(s, token, "POST", base+"/dump", request)
		if w.Code < 400 || w.Code >= 500 {
			t.Fatalf("symlink dump accepted/internal error: status=%d request=%s body=%s", w.Code, request, w.Body.String())
		}
	}
	entries, err := os.ReadDir(destPath)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, entry := range entries {
		names[entry.Name()] = true
	}
	if !reflect.DeepEqual(names, map[string]bool{"loot-dump.tar.gz": true, filepath.Base(dump.Path): true, filepath.Base(second.Path): true}) {
		t.Fatalf("partial/temp output survived: %v", names)
	}
	unchanged, err := os.ReadFile(archivePath)
	if err != nil || !bytes.Equal(unchanged, archive) {
		t.Fatalf("existing archive overwritten: err=%v", err)
	}
	keep, err := os.ReadFile(filepath.Join(destPath, "loot-dump.tar.gz"))
	if err != nil || string(keep) != "keep" {
		t.Fatalf("destination file altered: err=%v", err)
	}
	outsideEntries, err := os.ReadDir(outside)
	if err != nil || len(outsideEntries) != 1 {
		t.Fatalf("symlink destination received output: entries=%v err=%v", outsideEntries, err)
	}
	var count int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM collaboration_audit WHERE engagement_id=$1 AND action='loot.dump'`, eid).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("audit must record only successful dumps: rows=%d", count)
	}
	uidV, viewer := collaborationUser(t, s, "loot-viewer", false)
	if _, err := s.m.pg.Exec(`INSERT INTO engagement_members(engagement_id,user_id,role) VALUES($1,$2,'viewer')`, eid, uidV); err != nil {
		t.Fatal(err)
	}
	if w := collaborationRequest(s, viewer, "POST", base+"/dump", body); w.Code != 403 {
		t.Fatalf("viewer dump: status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestLootInventoryRetainsUnmappedDataAndAssociations(t *testing.T) {
	s, _ := collaborationFixture(t)
	uid, token := collaborationUser(t, s, "loot-inventory", false)
	eid := collaborationEngagement(t, s, "loot-inventory", uid, "viewer")
	base := fmt.Sprintf("/api/collab/engagements/%d/loot", eid)
	w := collaborationRequest(s, token, "GET", base, "")
	var empty map[string]json.RawMessage
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &empty) != nil {
		t.Fatalf("empty inventory: status=%d body=%s", w.Code, w.Body.String())
	}
	for _, field := range []string{"targets", "tasks", "dumps"} {
		if string(empty[field]) != "[]" {
			t.Fatalf("empty %s must be []: %s", field, w.Body.String())
		}
	}
	tid := lootTaskDir(t, s, eid, map[string]string{"agg.example.com/a.txt": "aaaa", "sub/b.txt": "bb"})
	emptyTask := lootTaskDir(t, s, eid, nil)
	var aid int64
	if err := s.m.pg.QueryRow(`INSERT INTO assets(type,task_ids,domain) VALUES('subdomain',$1,'agg.example.com') RETURNING id`, []int64{tid}).Scan(&aid); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.Exec(`INSERT INTO assets(type,task_ids,domain) VALUES('subdomain',$1,'empty.example.com')`, []int64{tid}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.Exec(`INSERT INTO findings(task_id,name,severity,status,summary,asset_ids) VALUES($1,'linked','high','pending','sum',$2),($1,'unmapped','low','pending','unmapped','[]')`, tid, []byte(fmt.Sprintf("[%d]", aid))); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.Exec(`INSERT INTO task_credentials(task_id,domain,username,password,source,note) VALUES($1,'agg.example.com','linked-user','linked-secret','user','n'),($1,'unmatched.example.net','unmapped-user','unmapped-secret','user','n')`, tid); err != nil {
		t.Fatal(err)
	}
	dumpPath := fmt.Sprintf("loot-dumps/%d/chosen/saved.tar.gz", eid)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(s.m.dir, dumpPath)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.m.dir, dumpPath), []byte("dump"), 0o644); err != nil {
		t.Fatal(err)
	}
	type file struct {
		Path string `json:"path"`
		Name string `json:"name"`
		Dir  bool   `json:"dir"`
		Size int64  `json:"size"`
	}
	type group struct {
		Path        string `json:"path"`
		Label       string `json:"label"`
		Files       []file `json:"files"`
		Credentials []struct {
			Domain   string `json:"domain"`
			Username string `json:"username"`
			Password string `json:"password"`
		} `json:"credentials"`
		Findings []struct {
			Name string `json:"name"`
		} `json:"findings"`
		Size int64 `json:"size"`
	}
	var inventory struct {
		Targets   []group `json:"targets"`
		Tasks     []group `json:"tasks"`
		Dumps     []file  `json:"dumps"`
		Truncated bool    `json:"truncated"`
	}
	w = collaborationRequest(s, token, "GET", base, "")
	if w.Code != 200 {
		t.Fatalf("inventory: status=%d body=%s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &inventory); err != nil {
		t.Fatal(err)
	}
	if inventory.Targets == nil || inventory.Tasks == nil || inventory.Dumps == nil || inventory.Truncated {
		t.Fatalf("small inventory null/truncated: %s", w.Body.String())
	}
	if len(inventory.Targets) != 2 || len(inventory.Tasks) != 2 {
		t.Fatalf("inventory groups: targets=%d tasks=%d", len(inventory.Targets), len(inventory.Tasks))
	}
	for _, groups := range [][]group{inventory.Targets, inventory.Tasks} {
		for _, item := range groups {
			if item.Files == nil || item.Credentials == nil || item.Findings == nil {
				t.Fatalf("nested arrays must be non-null: %+v", item)
			}
		}
	}
	for _, target := range inventory.Targets {
		switch target.Label {
		case "agg.example.com":
			if len(target.Findings) != 1 || target.Findings[0].Name != "linked" || len(target.Credentials) != 1 || target.Credentials[0].Username != "linked-user" || target.Credentials[0].Password != "linked-secret" {
				t.Fatalf("target associations: %+v", target)
			}
			found := false
			for _, item := range target.Files {
				if item.Path == fmt.Sprintf("tasks/%d/agg.example.com/a.txt", tid) && !item.Dir && item.Size == 4 {
					found = true
				}
			}
			if !found || target.Size != 4 {
				t.Fatalf("known target file/size: %+v", target)
			}
		case "empty.example.com":
			if len(target.Files)+len(target.Credentials)+len(target.Findings) != 0 || target.Size != 0 {
				t.Fatalf("unrelated target received associations: %+v", target)
			}
		default:
			t.Fatalf("unexpected target: %+v", target)
		}
	}
	for _, task := range inventory.Tasks {
		switch task.Path {
		case fmt.Sprintf("tasks/%d", tid):
			if len(task.Credentials) != 2 || len(task.Findings) != 2 || task.Size != 6 {
				t.Fatalf("task must retain unmapped data without double-counting directories: %+v", task)
			}
			credentials := map[string]string{}
			for _, credential := range task.Credentials {
				credentials[credential.Username] = credential.Password
			}
			findings := map[string]bool{}
			for _, finding := range task.Findings {
				findings[finding.Name] = true
			}
			if credentials["linked-user"] != "linked-secret" || credentials["unmapped-user"] != "unmapped-secret" || !findings["linked"] || !findings["unmapped"] {
				t.Fatalf("unmapped records lost: %+v", task)
			}
		case fmt.Sprintf("tasks/%d", emptyTask):
			if len(task.Files)+len(task.Credentials)+len(task.Findings) != 0 || task.Size != 0 {
				t.Fatalf("empty task received data: %+v", task)
			}
		default:
			t.Fatalf("unexpected task path: %s", task.Path)
		}
	}
	foundDump := false
	for _, item := range inventory.Dumps {
		if item.Path == dumpPath && item.Name == "saved.tar.gz" && !item.Dir && item.Size == 4 {
			foundDump = true
		}
		if item.Path == "" || item.Name == "" {
			t.Fatalf("dumps must be flat LootFile entries: %+v", item)
		}
	}
	if !foundDump {
		t.Fatalf("saved dump missing from flat inventory: %+v", inventory.Dumps)
	}
}

func TestLootDownloadCookieAndHiddenTemporaryFiles(t *testing.T) {
	s, _ := collaborationFixture(t)
	uid, token := collaborationUser(t, s, "loot-download", true)
	eid := collaborationEngagement(t, s, "Loot download", uid, "manager")
	tempName := ".loot-fixture.tmp"
	tid := lootTaskDir(t, s, eid, map[string]string{"ready.txt": "complete", tempName: "partial"})
	base := fmt.Sprintf("/api/collab/engagements/%d/loot", eid)
	dir := fmt.Sprintf("tasks/%d", tid)
	download := base + "/download?path=" + dir + "/ready.txt"
	r := httptest.NewRequest("GET", download, nil)
	r.AddCookie(&http.Cookie{Name: "artex_token", Value: token})
	r.Header.Set("Range", "bytes=0-3")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 206 || w.Body.String() != "comp" {
		t.Fatalf("cookie range request: status=%d body=%q", w.Code, w.Body.String())
	}
	r = httptest.NewRequest("GET", download+"&token="+url.QueryEscape(token), nil)
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatalf("query-only authorization: status=%d", w.Code)
	}
	for _, endpoint := range []string{"browse", "stat", "preview", "download"} {
		w = collaborationRequest(s, token, "GET", base+"/"+endpoint+"?path="+dir+"/"+tempName, "")
		if w.Code != 400 && w.Code != 404 {
			t.Errorf("%s: temporary file is readable: status=%d", endpoint, w.Code)
		}
	}
	for _, endpoint := range []string{"", "/browse?path=" + dir} {
		w = collaborationRequest(s, token, "GET", base+endpoint, "")
		if w.Code != 200 || strings.Contains(w.Body.String(), tempName) || !strings.Contains(w.Body.String(), "ready.txt") {
			t.Errorf("%s: inventory leaked staging data or lost published file (status=%d)", endpoint, w.Code)
		}
	}
}
