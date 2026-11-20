package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	lootMaxPreviewBytes = 64 << 10
	lootMaxPreviewLines = 200
	lootMaxDecompress   = 256 << 20
	lootMaxEntries      = 20000
	lootDumpBudget      = int64(8 << 30)
)

type lootFile struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Dir   bool   `json:"dir"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
}
type lootFindingDTO struct {
	ID       int64  `json:"id"`
	TaskID   int64  `json:"task_id"`
	Name     string `json:"name"`
	Severity string `json:"severity"`
	Status   string `json:"status"`
	Summary  string `json:"summary"`
}
type lootCredentialDTO struct {
	ID       int64  `json:"id"`
	TaskID   int64  `json:"task_id"`
	Domain   string `json:"domain"`
	Username string `json:"username"`
	Password string `json:"password"`
	Source   string `json:"source"`
	Note     string `json:"note"`
}
type lootTaskDTO struct {
	ID          int64               `json:"id"`
	Name        string              `json:"name"`
	Path        string              `json:"path"`
	Files       []lootFile          `json:"files"`
	Credentials []lootCredentialDTO `json:"credentials"`
	Findings    []lootFindingDTO    `json:"findings"`
	Size        int64               `json:"size"`
}
type lootTargetDTO struct {
	ID          int64               `json:"id"`
	Type        string              `json:"type"`
	Label       string              `json:"label"`
	URL         string              `json:"url"`
	Files       []lootFile          `json:"files"`
	Credentials []lootCredentialDTO `json:"credentials"`
	Findings    []lootFindingDTO    `json:"findings"`
	Size        int64               `json:"size"`
}
type lootResponse struct {
	Targets   []lootTargetDTO `json:"targets"`
	Tasks     []lootTaskDTO   `json:"tasks"`
	Dumps     []lootFile      `json:"dumps"`
	Size      int64           `json:"size"`
	Truncated bool            `json:"truncated"`
}
type lootStatResponse struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	Rows      *int64 `json:"rows,omitempty"`
	RowsExact *bool  `json:"rows_exact,omitempty"`
}
type lootPreviewResponse struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	Content   string `json:"content"`
	Binary    bool   `json:"binary"`
	Truncated bool   `json:"truncated"`
}

func (s *Server) registerLootRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/collab/engagements/{eid}/loot", s.getLoot)
	m.HandleFunc("GET /api/collab/engagements/{eid}/loot/browse", s.lootBrowse)
	m.HandleFunc("GET /api/collab/engagements/{eid}/loot/stat", s.lootStat)
	m.HandleFunc("GET /api/collab/engagements/{eid}/loot/preview", s.lootPreview)
	m.HandleFunc("GET /api/collab/engagements/{eid}/loot/download", s.lootDownload)
	m.HandleFunc("POST /api/collab/engagements/{eid}/loot/dump", s.lootDump)
}

// Reserve temporary archive names across inventory, browsing, and file access.
func lootStagingName(name string) bool {
	name = strings.ToLower(strings.TrimRight(name, " ."))
	return strings.HasPrefix(name, ".loot-") && strings.HasSuffix(name, ".tmp")
}

// Paths are relative to the workspace. Reject traversal before normalizing.
func lootClean(p string) (string, error) {
	if strings.ContainsAny(p, "\\\x00") || strings.HasPrefix(p, "/") {
		return "", fs.ErrPermission
	}
	for _, segment := range strings.Split(p, "/") {
		if segment == ".." || lootStagingName(segment) {
			return "", fs.ErrPermission
		}
	}
	return path.Clean(p), nil
}

// Reject symlinked scope/destination directories before opening an anchored root.
// Reads beneath an opened task root can never follow a link into another task.
func lootOpenBase(work *os.Root, base string, create bool) (*os.Root, error) {
	current := work
	var owned *os.Root
	defer func() {
		if owned != nil {
			owned.Close()
		}
	}()
	for _, segment := range strings.Split(base, "/") {
		info, err := current.Lstat(segment)
		if errors.Is(err, fs.ErrNotExist) && create {
			if err = current.Mkdir(segment, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
				return nil, err
			}
			info, err = current.Lstat(segment)
		}
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, fs.ErrPermission
		}
		next, err := current.OpenRoot(segment)
		if err != nil {
			return nil, err
		}
		opened, err := next.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			next.Close()
			return nil, fs.ErrPermission
		}
		if owned != nil {
			owned.Close()
		}
		owned = next
		current = next
	}
	result := owned
	owned = nil
	return result, nil
}

func (s *Server) lootSource(ctx context.Context, eid int64, p string) (*os.Root, string, error) {
	clean, err := lootClean(p)
	if err != nil {
		return nil, "", err
	}
	parts := strings.SplitN(clean, "/", 3)
	if len(parts) < 2 {
		return nil, "", fs.ErrPermission
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != parts[1] {
		return nil, "", fs.ErrPermission
	}
	switch parts[0] {
	case "tasks":
		var allowed bool
		if err = s.m.pg.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id=$1 AND engagement_id=$2 AND deleted_at IS NULL)`, id, eid).Scan(&allowed); err != nil {
			return nil, "", err
		}
		if !allowed {
			return nil, "", fs.ErrPermission
		}
	case "loot-dumps":
		if id != eid {
			return nil, "", fs.ErrPermission
		}
	default:
		return nil, "", fs.ErrPermission
	}
	work, err := os.OpenRoot(s.m.dir)
	if err != nil {
		return nil, "", err
	}
	defer work.Close()
	root, err := lootOpenBase(work, parts[0]+"/"+parts[1], false)
	if err != nil {
		return nil, "", err
	}
	name := "."
	if len(parts) == 3 {
		name = parts[2]
	}
	if parent := path.Dir(name); parent != "." {
		nested, e := lootOpenBase(root, parent, false)
		root.Close()
		if e != nil {
			return nil, "", e
		}
		root = nested
		name = path.Base(name)
	}
	info, err := root.Lstat(name)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		root.Close()
		if err == nil {
			err = fs.ErrPermission
		}
		return nil, "", err
	}
	return root, name, nil
}

func lootWriteErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, fs.ErrPermission), errors.Is(err, fs.ErrNotExist):
		writeErr(w, 404, "Not found")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		writeErr(w, 408, "Loot request canceled")
	default:
		writeErr(w, 503, "Loot data unavailable")
	}
}

// Inventory walks do not follow symlinks. One shared budget bounds all task and
// dump entries, including directories. Skipped or unreadable entries are explicit.
func lootScan(root *os.Root, base string, remaining *int) ([]lootFile, int64, bool) {
	out := []lootFile{}
	var size int64
	truncated := false
	err := fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			truncated = true
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if name == "." {
			return nil
		}
		if lootStagingName(entry.Name()) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if *remaining <= 0 {
			truncated = true
			return fs.SkipAll
		}
		if entry.Type()&os.ModeSymlink != 0 {
			truncated = true
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			truncated = true
			return nil
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			truncated = true
			return nil
		}
		*remaining--
		item := lootFile{Path: path.Join(base, name), Name: entry.Name(), Dir: info.IsDir(), Mtime: info.ModTime().UnixMilli()}
		if !item.Dir {
			item.Size = info.Size()
			size += item.Size
		}
		out = append(out, item)
		return nil
	})
	if err != nil {
		truncated = true
	}
	dirs := map[string]int{}
	for i, item := range out {
		if item.Dir {
			dirs[item.Path] = i
		}
	}
	for _, item := range out {
		if !item.Dir {
			for p := path.Dir(item.Path); p != base && p != "."; p = path.Dir(p) {
				if i, ok := dirs[p]; ok {
					out[i].Size += item.Size
				}
			}
		}
	}
	return out, size, truncated
}

func (s *Server) getLoot(w http.ResponseWriter, r *http.Request) {
	eid, ok := s.engagement(w, r, 1)
	if !ok {
		return
	}
	response := lootResponse{Targets: []lootTargetDTO{}, Tasks: []lootTaskDTO{}, Dumps: []lootFile{}}
	ctx := r.Context()
	rows, err := s.m.pg.QueryContext(ctx, `SELECT id,COALESCE(NULLIF(name,''),left(goal,80),'') FROM tasks WHERE engagement_id=$1 AND deleted_at IS NULL ORDER BY id LIMIT $2`, eid, lootMaxEntries+1)
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	tasks := map[int64]int{}
	for rows.Next() {
		var task lootTaskDTO
		if err = rows.Scan(&task.ID, &task.Name); err != nil {
			break
		}
		if len(response.Tasks) == lootMaxEntries {
			response.Truncated = true
			break
		}
		task.Path = fmt.Sprintf("tasks/%d", task.ID)
		task.Files = []lootFile{}
		task.Credentials = []lootCredentialDTO{}
		task.Findings = []lootFindingDTO{}
		tasks[task.ID] = len(response.Tasks)
		response.Tasks = append(response.Tasks, task)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	work, err := os.OpenRoot(s.m.dir)
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	defer work.Close()
	dumpBase := fmt.Sprintf("loot-dumps/%d", eid)
	dumps, err := lootOpenBase(work, dumpBase, true)
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	defer dumps.Close()
	remaining := lootMaxEntries
	for i := range response.Tasks {
		task := &response.Tasks[i]
		root, e := lootOpenBase(work, task.Path, false)
		if errors.Is(e, fs.ErrNotExist) {
			continue
		}
		if e != nil {
			response.Truncated = true
			continue
		}
		var truncated bool
		task.Files, task.Size, truncated = lootScan(root, task.Path, &remaining)
		root.Close()
		response.Truncated = response.Truncated || truncated
		response.Size += task.Size
	}
	var truncated bool
	response.Dumps, _, truncated = lootScan(dumps, dumpBase, &remaining)
	response.Truncated = response.Truncated || truncated
	for _, f := range response.Dumps {
		if !f.Dir {
			response.Size += f.Size
		}
	}
	// Bound association work and emitted duplicates independently of canonical loot.
	comparisons := 2_000_000
	associations := lootMaxEntries
	fileLabels := []struct {
		file  *lootFile
		label string
	}{}
	for i := range response.Tasks {
		for j := range response.Tasks[i].Files {
			file := &response.Tasks[i].Files[j]
			fileLabels = append(fileLabels, struct {
				file  *lootFile
				label string
			}{file, strings.ToLower(file.Path)})
		}
	}
	hostTargets := map[string][]int{}
	rows, err = s.m.pg.QueryContext(ctx, `SELECT a.id,a.type,COALESCE(NULLIF(a.domain,''),NULLIF(a.ip,''),NULLIF(a.app_name,''),NULLIF(a.url,''),a.type||' #'||a.id),COALESCE(a.url,'') FROM assets a WHERE EXISTS(SELECT 1 FROM tasks t WHERE t.engagement_id=$1 AND t.deleted_at IS NULL AND (t.id=ANY(a.task_ids) OR EXISTS(SELECT 1 FROM task_asset_links l WHERE l.asset_id=a.id AND l.task_id=t.id))) ORDER BY a.id LIMIT $2`, eid, lootMaxEntries+1)
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	targets := map[int64]int{}
	for rows.Next() {
		target := lootTargetDTO{Files: []lootFile{}, Credentials: []lootCredentialDTO{}, Findings: []lootFindingDTO{}}
		if err = rows.Scan(&target.ID, &target.Type, &target.Label, &target.URL); err != nil {
			break
		}
		if len(response.Targets) == lootMaxEntries {
			response.Truncated = true
			break
		}
		label := strings.ToLower(target.Label)
		for _, file := range fileLabels {
			if err = ctx.Err(); err != nil {
				break
			}
			if comparisons == 0 || associations == 0 {
				response.Truncated = true
				break
			}
			comparisons--
			if label != "" && strings.Contains(file.label, label) {
				target.Files = append(target.Files, *file.file)
				associations--
				if !file.file.Dir {
					target.Size += file.file.Size
				}
			}
		}
		if err != nil {
			break
		}
		index := len(response.Targets)
		host := lootHost(target.Label)
		if host == "" {
			host = lootHost(target.URL)
		}
		for host != "" {
			if comparisons == 0 {
				response.Truncated = true
				break
			}
			comparisons--
			hostTargets[host] = append(hostTargets[host], index)
			if net.ParseIP(host) != nil {
				break
			}
			_, parent, ok := strings.Cut(host, ".")
			if !ok || !strings.Contains(parent, ".") {
				break
			}
			host = parent
		}
		targets[target.ID] = index
		response.Targets = append(response.Targets, target)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	rows, err = s.m.pg.QueryContext(ctx, `SELECT f.id,f.task_id,f.name,f.severity,f.status,f.summary,f.asset_ids FROM findings f JOIN tasks t ON t.id=f.task_id WHERE t.engagement_id=$1 AND t.deleted_at IS NULL ORDER BY f.id LIMIT $2`, eid, lootMaxEntries+1)
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	count := 0
	for rows.Next() {
		var finding lootFindingDTO
		var raw []byte
		if err = rows.Scan(&finding.ID, &finding.TaskID, &finding.Name, &finding.Severity, &finding.Status, &finding.Summary, &raw); err != nil {
			break
		}
		count++
		if count > lootMaxEntries {
			response.Truncated = true
			break
		}
		if i, ok := tasks[finding.TaskID]; ok {
			response.Tasks[i].Findings = append(response.Tasks[i].Findings, finding)
		}
		var ids []int64
		if json.Unmarshal(raw, &ids) == nil {
			for _, id := range ids {
				if err = ctx.Err(); err != nil {
					break
				}
				if comparisons == 0 || associations == 0 {
					response.Truncated = true
					break
				}
				comparisons--
				if i, ok := targets[id]; ok {
					response.Targets[i].Findings = append(response.Targets[i].Findings, finding)
					associations--
				}
			}
		}
		if err != nil {
			break
		}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	rows, err = s.m.pg.QueryContext(ctx, `SELECT c.id,c.task_id,c.domain,c.username,c.password,c.source,c.note FROM task_credentials c JOIN tasks t ON t.id=c.task_id WHERE t.engagement_id=$1 AND t.deleted_at IS NULL ORDER BY c.id LIMIT $2`, eid, lootMaxEntries+1)
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	count = 0
	for rows.Next() {
		var credential lootCredentialDTO
		if err = rows.Scan(&credential.ID, &credential.TaskID, &credential.Domain, &credential.Username, &credential.Password, &credential.Source, &credential.Note); err != nil {
			break
		}
		count++
		if count > lootMaxEntries {
			response.Truncated = true
			break
		}
		if i, ok := tasks[credential.TaskID]; ok {
			response.Tasks[i].Credentials = append(response.Tasks[i].Credentials, credential)
		}
		domain := lootHost(credential.Domain)
		for _, i := range hostTargets[domain] {
			if err = ctx.Err(); err != nil {
				break
			}
			if comparisons == 0 || associations == 0 {
				response.Truncated = true
				break
			}
			comparisons--
			response.Targets[i].Credentials = append(response.Targets[i].Credentials, credential)
			associations--
		}
		if err != nil {
			break
		}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	writeJSON(w, 200, response)
}

func lootHost(value string) string {
	value = strings.TrimSpace(value)
	if !strings.Contains(value, "://") {
		value = "//" + value
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
}

func (s *Server) lootBrowse(w http.ResponseWriter, r *http.Request) {
	eid, ok := s.engagement(w, r, 1)
	if !ok {
		return
	}
	p, err := lootClean(r.URL.Query().Get("path"))
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	work, err := os.OpenRoot(s.m.dir)
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	defer work.Close()
	dumpBase := fmt.Sprintf("loot-dumps/%d", eid)
	root, err := lootOpenBase(work, dumpBase, true)
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	root.Close()
	entries := []lootFile{}
	admin := requestUser(r).Admin
	// Non-admin root navigation is virtual; no other engagement paths are listed.
	if !admin && (p == "." || p == "tasks" || p == "loot-dumps") {
		if p != "tasks" {
			entries = append(entries, lootFile{Path: dumpBase, Name: "Engagement dumps", Dir: true})
		}
		if p != "loot-dumps" {
			rows, e := s.m.pg.QueryContext(r.Context(), `SELECT id,name FROM tasks WHERE engagement_id=$1 AND deleted_at IS NULL ORDER BY id LIMIT $2`, eid, lootMaxEntries)
			if e != nil {
				lootWriteErr(w, e)
				return
			}
			for rows.Next() {
				var id int64
				var name string
				if e = rows.Scan(&id, &name); e != nil {
					break
				}
				entries = append(entries, lootFile{Path: fmt.Sprintf("tasks/%d", id), Name: fmt.Sprintf("Task #%d %s", id, name), Dir: true})
			}
			if e == nil {
				e = rows.Err()
			}
			rows.Close()
			if e != nil {
				lootWriteErr(w, e)
				return
			}
		}
	} else {
		if !admin {
			root, _, err = s.lootSource(r.Context(), eid, p)
			if err != nil {
				lootWriteErr(w, err)
				return
			}
			root.Close()
		}
		root, err = lootOpenBase(work, p, false)
		if err != nil {
			lootWriteErr(w, err)
			return
		}
		defer root.Close()
		f, e := root.Open(".")
		if e != nil {
			lootWriteErr(w, e)
			return
		}
		list, e := f.ReadDir(lootMaxEntries + 1)
		f.Close()
		if e != nil && e != io.EOF {
			lootWriteErr(w, e)
			return
		}
		for _, entry := range list {
			if lootStagingName(entry.Name()) || entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			info, e := entry.Info()
			if e != nil {
				continue
			}
			if !info.IsDir() && !info.Mode().IsRegular() {
				continue
			}
			item := lootFile{Path: path.Join(p, entry.Name()), Name: entry.Name(), Dir: info.IsDir(), Size: info.Size(), Mtime: info.ModTime().UnixMilli()}
			if item.Dir {
				item.Size = 0
			}
			entries = append(entries, item)
		}
	}
	truncated := len(entries) > lootMaxEntries
	if truncated {
		entries = entries[:lootMaxEntries]
	}
	slices.SortFunc(entries, func(a, b lootFile) int {
		if a.Dir != b.Dir {
			if a.Dir {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	if p == "." {
		p = ""
	}
	writeJSON(w, 200, map[string]any{"path": p, "entries": entries, "truncated": truncated})
}

func (s *Server) lootOpenFile(w http.ResponseWriter, r *http.Request) (*os.File, bool) {
	eid, ok := s.engagement(w, r, 1)
	if !ok {
		return nil, false
	}
	root, name, err := s.lootSource(r.Context(), eid, r.URL.Query().Get("path"))
	if err != nil {
		lootWriteErr(w, err)
		return nil, false
	}
	defer root.Close()
	file, err := openLootRegular(root, name)
	if err != nil {
		lootWriteErr(w, err)
		return nil, false
	}
	return file, true
}

// Nonblocking, no-follow opens prevent mutable task files from trapping a request
// in a FIFO open. The opened descriptor must match the checked regular file.
func openLootRegular(root *os.Root, name string) (*os.File, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fs.ErrPermission
	}
	f, err := root.OpenFile(name, lootOpenFlags, 0)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(before, after) {
		f.Close()
		return nil, fs.ErrPermission
	}
	return f, nil
}

func isGzipMagic(f *os.File) bool {
	var magic [2]byte
	n, _ := f.ReadAt(magic[:], 0)
	return n == 2 && magic[0] == 0x1f && magic[1] == 0x8b
}
func lootTextReader(f *os.File) (io.Reader, io.Closer, error) {
	if !isGzipMagic(f) {
		return f, nil, nil
	}
	reader, err := gzip.NewReader(io.LimitReader(f, lootMaxDecompress+1))
	return reader, reader, err
}

// Rows are line-based, not CSV quote-aware database record counts. At a budget
// cut only completed rows are counted; a final unterminated line counts at EOF.
func scanLootRows(ctx context.Context, f *os.File, budget int64) (rows int64, exact, binary bool, err error) {
	reader, closer, err := lootTextReader(f)
	if err != nil {
		return 0, false, false, err
	}
	if closer != nil {
		defer closer.Close()
	}
	buffer := make([]byte, 64<<10)
	var total int64
	var last byte
	for {
		if err = ctx.Err(); err != nil {
			return rows, false, false, err
		}
		want := min(int64(len(buffer)), budget-total+1)
		n, e := reader.Read(buffer[:want])
		if n > 0 {
			data := buffer[:n]
			if int64(n) > budget-total {
				data = data[:budget-total]
				exact = false
			}
			if bytes.IndexByte(data, 0) >= 0 {
				return 0, false, true, nil
			}
			rows += int64(bytes.Count(data, []byte{'\n'}))
			total += int64(len(data))
			if len(data) > 0 {
				last = data[len(data)-1]
			}
			if int64(n) > int64(len(data)) {
				return rows, false, false, nil
			}
		}
		if e == io.EOF {
			if total > 0 && last != '\n' {
				rows++
			}
			return rows, true, false, nil
		}
		if e != nil {
			return rows, false, false, e
		}
	}
}

func (s *Server) lootStat(w http.ResponseWriter, r *http.Request) {
	f, ok := s.lootOpenFile(w, r)
	if !ok {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	response := lootStatResponse{Path: r.URL.Query().Get("path"), Size: info.Size()}
	name := strings.TrimSuffix(strings.ToLower(info.Name()), ".gz")
	switch path.Ext(name) {
	case ".jsonl", ".ndjson", ".csv", ".tsv", ".sql", ".txt":
		rows, exact, binary, err := scanLootRows(r.Context(), f, lootMaxDecompress)
		if err != nil {
			writeErr(w, 422, "Cannot count rows: invalid or unreadable data")
			return
		}
		if !binary {
			response.Rows = &rows
			response.RowsExact = &exact
		}
	}
	writeJSON(w, 200, response)
}

func (s *Server) lootPreview(w http.ResponseWriter, r *http.Request) {
	f, ok := s.lootOpenFile(w, r)
	if !ok {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	reader, closer, err := lootTextReader(f)
	if err != nil {
		writeErr(w, 422, "Invalid gzip data")
		return
	}
	if closer != nil {
		defer closer.Close()
	}
	raw, err := io.ReadAll(io.LimitReader(reader, lootMaxPreviewBytes+1))
	if err != nil {
		writeErr(w, 422, "Cannot preview invalid or unreadable data")
		return
	}
	truncated := len(raw) > lootMaxPreviewBytes
	if truncated {
		raw = raw[:lootMaxPreviewBytes]
	}
	if truncated && !utf8.Valid(raw) {
		start := len(raw) - 1
		for start > 0 && !utf8.RuneStart(raw[start]) {
			start--
		}
		if !utf8.FullRune(raw[start:]) {
			raw = raw[:start]
		}
	}
	response := lootPreviewResponse{Path: r.URL.Query().Get("path"), Size: info.Size(), Binary: bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw), Truncated: truncated}
	if !response.Binary {
		lines := 0
		for i, b := range raw {
			if b == '\n' {
				lines++
				if lines == lootMaxPreviewLines {
					if i < len(raw)-1 {
						raw = raw[:i+1]
						response.Truncated = true
					}
					break
				}
			}
		}
		response.Content = string(raw)
	}
	writeJSON(w, 200, response)
}

func (s *Server) lootDownload(w http.ResponseWriter, r *http.Request) {
	f, ok := s.lootOpenFile(w, r)
	if !ok {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": info.Name()}))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

func (s *Server) lootDump(w http.ResponseWriter, r *http.Request) {
	eid, ok := s.engagement(w, r, 2)
	if !ok {
		return
	}
	var request struct {
		Source string `json:"source"`
		Dest   string `json:"dest"`
		Name   string `json:"name"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if decode(r, &request) != nil {
		writeErr(w, 400, "Invalid dump request")
		return
	}
	source, err := lootClean(request.Source)
	if err != nil || source == "." {
		writeErr(w, 400, "Invalid dump source")
		return
	}
	dest, err := lootClean(request.Dest)
	if err != nil {
		writeErr(w, 400, "Invalid dump destination")
		return
	}
	if request.Name == "" {
		request.Name = "loot"
	}
	if len(request.Name) > 180 || request.Name == "." || request.Name == ".." || strings.ContainsAny(request.Name, "/\\\x00\r\n") {
		writeErr(w, 400, "Invalid archive name")
		return
	}
	ownDump := fmt.Sprintf("loot-dumps/%d", eid)
	if !requestUser(r).Admin && dest != ownDump && !strings.HasPrefix(dest, ownDump+"/") {
		writeErr(w, 404, "Not found")
		return
	}
	src, name, err := s.lootSource(r.Context(), eid, source)
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	defer src.Close()
	info, err := src.Lstat(name)
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	if info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
		writeErr(w, 400, "Unsupported dump source")
		return
	}
	if info.IsDir() && (dest == source || strings.HasPrefix(dest, source+"/")) {
		writeErr(w, 400, "Destination must be outside the source folder")
		return
	}
	work, err := os.OpenRoot(s.m.dir)
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	defer work.Close()
	dst, err := lootOpenBase(work, dest, dest == ownDump)
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	defer dst.Close()
	token := uuid.NewString()
	final := strings.TrimSuffix(strings.TrimSuffix(request.Name, ".tar.gz"), ".tgz") + "-" + time.Now().UTC().Format("20060102-150405") + "-" + token + ".tar.gz"
	temporary := ".loot-" + token + ".tmp"
	f, err := dst.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	defer f.Close()
	defer dst.Remove(temporary)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	err = writeLootTar(r.Context(), src, name, tw, lootDumpBudget)
	if closeErr := tw.Close(); err == nil {
		err = closeErr
	}
	if closeErr := gz.Close(); err == nil {
		err = closeErr
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		writeErr(w, 422, "Dump failed: "+err.Error())
		return
	}
	result, err := dst.Stat(temporary)
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	tx, err := s.m.pg.BeginTx(r.Context(), nil)
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	defer tx.Rollback()
	if err = s.lockEngagement(r, tx, eid); err != nil {
		lootWriteErr(w, fs.ErrPermission)
		return
	}
	if err = r.Context().Err(); err != nil {
		lootWriteErr(w, err)
		return
	}
	if _, err = dst.Lstat(final); !errors.Is(err, fs.ErrNotExist) {
		writeErr(w, 409, "Archive name already exists")
		return
	}
	output := path.Join(dest, final)
	var auditID int64
	err = tx.QueryRowContext(r.Context(), `INSERT INTO collaboration_audit(actor_id,engagement_id,action,subject) VALUES($1,$2,'loot.dump',$3) RETURNING id`, requestUser(r).ID, eid, source+" -> "+output).Scan(&auditID)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		lootWriteErr(w, err)
		return
	}
	if err = dst.Rename(temporary, final); err != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancel()
		_, cleanupErr := s.m.pg.ExecContext(ctx, `DELETE FROM collaboration_audit WHERE id=$1`, auditID)
		lootWriteErr(w, errors.Join(err, cleanupErr))
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "path": output, "size": result.Size()})
}

func writeLootTar(ctx context.Context, root *os.Root, source string, tw *tar.Writer, budget int64) error {
	buffer := make([]byte, 64<<10)
	baseInfo, err := root.Lstat(source)
	if err != nil {
		return err
	}
	return fs.WalkDir(root.FS(), source, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if lootStagingName(entry.Name()) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("source contains a symlink")
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return errors.New("source contains an unsupported file")
		}
		if name == source && baseInfo.IsDir() {
			return nil
		}
		headerName := path.Base(source)
		if baseInfo.IsDir() {
			headerName = strings.TrimPrefix(name, source+"/")
			if source == "." {
				headerName = name
			}
		}
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name = headerName
		if !info.IsDir() {
			if info.Size() > budget {
				return errors.New("source exceeds the 8 GiB dump budget")
			}
			budget -= info.Size()
		}
		if err = tw.WriteHeader(header); err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		f, err := openLootRegular(root, name)
		if err != nil {
			return err
		}
		defer f.Close()
		remaining := info.Size()
		for remaining > 0 {
			if err = ctx.Err(); err != nil {
				return err
			}
			n, e := io.ReadFull(f, buffer[:min(int64(len(buffer)), remaining)])
			if e != nil {
				return e
			}
			if _, err = tw.Write(buffer[:n]); err != nil {
				return err
			}
			remaining -= int64(n)
		}
		var extra [1]byte
		if n, e := f.Read(extra[:]); n != 0 || e != io.EOF {
			return errors.New("source changed during dump")
		}
		return nil
	})
}
