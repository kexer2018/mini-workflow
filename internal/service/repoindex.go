package service

import (
	"bytes"
	"container/heap"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"mini-workflow/internal/model"
)

// repoSnapshotTTL bounds how long an indexed repo snapshot is reused before a
// background refresh is scheduled.
const repoSnapshotTTL = 10 * time.Minute

// RepoSnapshotFile is one indexed chunk of a repository snapshot, built from
// the real file tree and file contents read through the shared commit cache.
type RepoSnapshotFile struct {
	Path    string   `json:"path"`
	Kind    string   `json:"kind"` // readme | doc | manifest | source | test | ci
	Summary string   `json:"summary"`
	Symbols []string `json:"symbols,omitempty"`
}

const (
	indexMaxFiles     = 48
	indexMaxFileBytes = 128 << 10
)

var manifestNames = map[string]bool{
	"go.mod": true, "package.json": true, "pyproject.toml": true, "requirements.txt": true,
	"cargo.toml": true, "pom.xml": true, "build.gradle": true, "makefile": true,
	"dockerfile": true, "docker-compose.yml": true, "docker-compose.yaml": true,
	"tsconfig.json": true, "vite.config.ts": true, "setup.py": true, "composer.json": true,
}

var sourceExts = map[string]bool{
	".go": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true, ".mjs": true, ".cjs": true,
	".py": true, ".java": true, ".kt": true, ".rs": true, ".rb": true, ".cs": true, ".php": true,
	".vue": true, ".svelte": true, ".sql": true, ".sh": true, ".yml": true, ".yaml": true,
	".toml": true, ".json": true, ".xml": true, ".html": true, ".css": true, ".scss": true,
	".proto": true, ".graphql": true,
}

var skipExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".ico": true, ".webp": true,
	".pdf": true, ".zip": true, ".gz": true, ".tar": true, ".exe": true, ".dll": true, ".so": true,
	".dylib": true, ".woff": true, ".woff2": true, ".ttf": true, ".eot": true, ".mp3": true,
	".mp4": true, ".wasm": true, ".jar": true, ".bin": true, ".db": true, ".sqlite": true,
	".min.js": true, ".map": true, ".sum": true, ".lock": true, ".svg": true,
}

var skipDirPrefixes = []string{"vendor/", "node_modules/", ".git/", "dist/", "build/", "target/", "third_party/", ".idea/", ".vscode/"}

func isIndexablePath(p string) bool {
	lp := strings.ToLower(strings.TrimPrefix(p, "/"))
	for _, pre := range skipDirPrefixes {
		if strings.HasPrefix(lp, pre) || strings.Contains(lp, "/"+pre) {
			return false
		}
	}
	base := path.Base(lp)
	if strings.HasPrefix(base, ".") && base != ".gitignore" && base != ".golangci.yml" {
		return false
	}
	ext := path.Ext(base)
	if skipExts[ext] {
		return false
	}
	for _, suf := range []string{".min.js", ".min.css", ".lock", ".sum", ".map"} {
		if strings.HasSuffix(base, suf) {
			return false
		}
	}
	return true
}

func indexFilePriority(p string) int {
	lp := strings.ToLower(p)
	base := path.Base(lp)
	switch {
	case strings.HasPrefix(base, "readme"):
		return 0
	case manifestNames[base]:
		return 1
	case strings.Contains(lp, ".gitea/workflows/") || strings.Contains(lp, ".github/workflows/"):
		return 2
	case strings.HasSuffix(base, ".md"):
		return 3
	case strings.Contains(base, "_test.") || strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") || strings.HasPrefix(base, "test_"):
		return 5
	case sourceExts[path.Ext(base)]:
		return 4
	}
	return 9
}

func repoFileKind(p string) string {
	lp := strings.ToLower(p)
	base := path.Base(lp)
	switch {
	case strings.HasPrefix(base, "readme"):
		return "readme"
	case manifestNames[base]:
		return "manifest"
	case strings.Contains(lp, ".gitea/workflows/") || strings.Contains(lp, ".github/workflows/"):
		return "ci"
	case strings.HasSuffix(base, ".md") || strings.HasPrefix(lp, "docs/"):
		return "doc"
	case strings.Contains(base, "_test.") || strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") || strings.HasPrefix(base, "test_"):
		return "test"
	}
	return "source"
}

type indexCandidate struct {
	path  string
	size  int64
	pri   int
	depth int
}

func indexCandidateBetter(a, b indexCandidate) bool {
	if a.pri != b.pri {
		return a.pri < b.pri
	}
	if a.depth != b.depth {
		return a.depth < b.depth
	}
	return a.path < b.path
}

// worstHeap keeps the worst candidate at the root so we retain only the K best
// candidates without sorting the whole tree.
type worstHeap []indexCandidate

func (h worstHeap) Len() int           { return len(h) }
func (h worstHeap) Less(i, j int) bool { return indexCandidateBetter(h[j], h[i]) }
func (h worstHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *worstHeap) Push(x any)        { *h = append(*h, x.(indexCandidate)) }
func (h *worstHeap) Pop() any {
	old := *h
	n := len(old)
	x := old[n-1]
	*h = old[:n-1]
	return x
}

func selectIndexCandidates(ctx context.Context, treeDir string) ([]indexCandidate, error) {
	h := &worstHeap{}
	heap.Init(h)
	err := filepath.WalkDir(treeDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(treeDir, p)
		if err != nil || rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			lp := strings.ToLower(rel) + "/"
			for _, pre := range skipDirPrefixes {
				if strings.HasPrefix(lp, pre) || strings.Contains(lp, "/"+pre) {
					return filepath.SkipDir
				}
			}
			if strings.HasPrefix(path.Base(rel), ".") && rel != ".gitea" && rel != ".github" {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > 512<<10 {
			return nil
		}
		if !isIndexablePath(rel) {
			return nil
		}
		pri := indexFilePriority(rel)
		if pri > 5 {
			return nil
		}
		c := indexCandidate{path: rel, size: info.Size(), pri: pri, depth: strings.Count(rel, "/")}
		if h.Len() < indexMaxFiles {
			heap.Push(h, c)
		} else if indexCandidateBetter(c, (*h)[0]) {
			(*h)[0] = c
			heap.Fix(h, 0)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]indexCandidate, 0, h.Len())
	for _, c := range *h {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return indexCandidateBetter(out[i], out[j]) })
	return out, nil
}

var (
	goSymRe    = regexp.MustCompile(`(?m)^\s*func\s+(?:\([^)]*\)\s*)?([A-Za-z_]\w*)|^\s*type\s+([A-Za-z_]\w*)`)
	jsSymRe    = regexp.MustCompile(`(?m)^\s*(?:export\s+)?(?:default\s+)?(?:async\s+)?function\s+([A-Za-z_$][\w$]*)|^\s*(?:export\s+)?(?:default\s+)?(?:class|interface|type|enum)\s+([A-Za-z_$][\w$]*)|^\s*(?:export\s+)?(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*=`)
	pySymRe    = regexp.MustCompile(`(?m)^\s*(?:async\s+)?(?:def|class)\s+([A-Za-z_]\w*)`)
	typedSymRe = regexp.MustCompile(`(?m)^\s*(?:pub\s+)?(?:public\s+|private\s+|protected\s+)?(?:static\s+)?(?:abstract\s+)?(?:class|interface|enum|struct|fn|func|trait)\s+([A-Za-z_]\w*)`)
)

func extractSymbols(p, content string) []string {
	ext := strings.ToLower(path.Ext(p))
	var res [][][]string
	switch ext {
	case ".go":
		res = append(res, goSymRe.FindAllStringSubmatch(content, -1))
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".vue", ".svelte":
		res = append(res, jsSymRe.FindAllStringSubmatch(content, -1))
	case ".py", ".rb":
		res = append(res, pySymRe.FindAllStringSubmatch(content, -1))
	case ".java", ".kt", ".cs", ".rs", ".php":
		res = append(res, typedSymRe.FindAllStringSubmatch(content, -1))
	}
	seen := map[string]bool{}
	var out []string
	for _, set := range res {
		for _, m := range set {
			for _, g := range m[1:] {
				if g == "" || seen[g] {
					continue
				}
				seen[g] = true
				out = append(out, g)
				if len(out) >= 12 {
					return out
				}
			}
		}
	}
	return out
}

func summarizeRepoContent(p string, raw []byte) string {
	if bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw) {
		return ""
	}
	text := string(raw)
	if len(text) > 24<<10 {
		text = text[:24<<10]
	}
	lines := strings.Split(text, "\n")
	var parts []string
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" || strings.HasPrefix(t, "```") {
			continue
		}
		if strings.HasPrefix(t, "#") && strings.HasPrefix(strings.TrimSpace(strings.TrimLeft(t, "#")), "") {
			t = strings.TrimSpace(strings.TrimLeft(t, "#"))
		}
		if t == "" {
			continue
		}
		parts = append(parts, t)
		if len(parts) >= 6 || len(strings.Join(parts, " ")) > 240 {
			break
		}
	}
	summary := strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
	return truncateRunes(summary, 260)
}

func readIndexFile(treeDir, rel string) ([]byte, error) {
	f, err := os.Open(filepath.Join(treeDir, filepath.FromSlash(rel)))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, indexMaxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > indexMaxFileBytes {
		raw = raw[:indexMaxFileBytes]
	}
	return raw, nil
}

func (s *Service) dshEnabled() bool {
	mode := strings.ToLower(strings.TrimSpace(s.Config.DSHDecomposeMode))
	if mode == "" {
		mode = "dsh"
	}
	return mode != "llm"
}

func uniqueBranches(repo model.Repository) []string {
	def := strings.TrimSpace(repo.DefaultBranch)
	if def == "" {
		def = "main"
	}
	seen := map[string]bool{}
	var out []string
	add := func(b string) {
		b = strings.TrimSpace(b)
		if b != "" && !seen[b] {
			seen[b] = true
			out = append(out, b)
		}
	}
	for _, b := range repo.BoundBranches {
		add(b)
	}
	if len(out) == 0 {
		add(def)
	}
	return out
}

func (s *Service) snapshotStatus(repoID, branch string) (status, indexedAt string) {
	_ = s.DB.QueryRow(`SELECT status, indexed_at FROM repo_snapshots WHERE repo_id=? AND branch=?`, repoID, branch).Scan(&status, &indexedAt)
	return
}

func (s *Service) setRepoSnapshotStatus(repoID, branch, status, errMsg string) {
	now := nowRFC()
	_, _ = s.DB.Exec(`INSERT INTO repo_snapshots(repo_id,branch,status,error,updated_at) VALUES(?,?,?,?,?)
		ON CONFLICT(repo_id,branch) DO UPDATE SET status=excluded.status, error=excluded.error, updated_at=excluded.updated_at`,
		repoID, branch, status, errMsg, now)
}

func (s *Service) markRepoIndexFailed(run model.Run, msg string) {
	if run.Kind == model.RunKindRepoIndex && run.RepositoryID != "" {
		branch, _ := run.Meta["branch"].(string)
		if branch == "" {
			branch = s.indexBranchForRun(run)
		}
		s.setRepoSnapshotStatus(run.RepositoryID, branch, "failed", msg)
	}
}

func (s *Service) indexBranchForRun(run model.Run) string {
	if v, _ := run.Meta["branch"].(string); strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	if repo, err := s.getRepo(run.RepositoryID); err == nil {
		return s.indexBranch(repo, run.RequirementID)
	}
	return "main"
}

// ensureRepoIndex schedules a repo_index run for the repository's default (or
// requirement-bound first) branch.
func (s *Service) ensureRepoIndex(repoID, requester string) {
	if strings.TrimSpace(requester) == "" {
		return
	}
	s.enqueueRepoIndex(repoID, "", "", requester)
}

func (s *Service) enqueueRepoIndex(repoID, reqID, branch, requester string) {
	if repoID == "" {
		return
	}
	repo, err := s.getRepo(repoID)
	if err != nil {
		return
	}
	if strings.TrimSpace(branch) == "" {
		branch = s.indexBranch(repo, reqID)
	}
	if strings.TrimSpace(requester) == "" || s.activeRunExists(model.RunKindRepoIndex, "", "", "", repoID, "") {
		return
	}
	status, indexedAt := s.snapshotStatus(repoID, branch)
	if status == "ready" {
		if t, err := time.Parse(time.RFC3339, indexedAt); err == nil && time.Since(t) < repoSnapshotTTL {
			return
		}
	}
	if _, _, err := s.enqueueRun(enqueueOpts{
		Kind: model.RunKindRepoIndex, RequirementID: reqID, RepositoryID: repoID, Branch: branch,
		Requester: requester, Summary: "仓库索引: " + repo.Name + "@" + branch,
	}); err != nil {
		return
	}
	s.setRepoSnapshotStatus(repoID, branch, "queued", "")
}

func (s *Service) ensureRequirementRepoIndex(reqID, requester string) {
	if s.dshEnabled() {
		return
	}
	repos, _ := s.requirementRepos(reqID)
	if len(repos) == 0 {
		repos, _ = s.ListRepos("", false, false)
	}
	for _, r := range repos {
		for _, branch := range uniqueBranches(r) {
			s.enqueueRepoIndex(r.ID, reqID, branch, requester)
		}
	}
}

// decomposeWaitingForIndex reports whether any bound repo+branch still lacks a
// usable snapshot. Failed repos do not block: decompose proceeds with
// metadata-only matching and records the fallback. DSH runs read source
// archives directly and never wait on repo_index.
func (s *Service) decomposeWaitingForIndex(reqID string) bool {
	if s.dshEnabled() {
		return false
	}
	repos, _ := s.requirementRepos(reqID)
	if len(repos) == 0 {
		repos, _ = s.ListRepos("", false, false)
	}
	for _, r := range repos {
		for _, branch := range uniqueBranches(r) {
			status, _ := s.snapshotStatus(r.ID, branch)
			if status != "ready" && status != "failed" {
				return true
			}
		}
	}
	return false
}

func (s *Service) repoSnapshotFiles(repoID, branch string) ([]RepoSnapshotFile, bool) {
	var status, filesJSON string
	if err := s.DB.QueryRow(`SELECT status, files_json FROM repo_snapshots WHERE repo_id=? AND branch=?`, repoID, branch).Scan(&status, &filesJSON); err != nil {
		return nil, false
	}
	if status != "ready" {
		return nil, false
	}
	var files []RepoSnapshotFile
	if err := json.Unmarshal([]byte(filesJSON), &files); err != nil || len(files) == 0 {
		return nil, false
	}
	return files, true
}

// indexBranch chooses the branch to snapshot: the first branch bound to the
// requirement when the run came from one, otherwise the repository default.
func (s *Service) indexBranch(repo model.Repository, reqID string) string {
	if reqID != "" {
		if repos, err := s.requirementRepos(reqID); err == nil {
			for _, r := range repos {
				if r.ID == repo.ID && len(r.BoundBranches) > 0 && r.BoundBranches[0] != "" {
					return r.BoundBranches[0]
				}
			}
		}
	}
	if repo.DefaultBranch != "" {
		return repo.DefaultBranch
	}
	return "main"
}

func (s *Service) completeRepoIndex(run model.Run) error {
	repo, err := s.getRepo(run.RepositoryID)
	if err != nil {
		return err
	}
	c, err := s.giteaForRepo(run.Requester, repo)
	if err != nil {
		return err
	}
	branch := s.indexBranchForRun(run)
	ctx, cancel := s.runContext(run.ID, repoIndexTimeout)
	defer cancel()
	commit, treeDir, release, err := s.acquireRepoTree(ctx, c, repo, branch)
	if err != nil {
		return err
	}
	defer release()
	treeBytes := int64(0)
	if meta, ok := readRepoCacheMeta(treeDir); ok {
		treeBytes = meta.SizeBytes
	} else {
		treeBytes = dirSize(treeDir)
	}
	s.emitRunProgress(run, 2, "扫描共享源码树并提取符号")
	candidates, err := selectIndexCandidates(ctx, treeDir)
	if err != nil {
		return err
	}
	if len(candidates) == 0 {
		return fmt.Errorf("仓库 %s 分支 %s 没有可索引的文本文件", repo.FullName, branch)
	}
	files := make([]RepoSnapshotFile, 0, len(candidates))
	readmeSummary := ""
	topFiles := []string{}
	for _, e := range candidates {
		if err := ctx.Err(); err != nil {
			return err
		}
		raw, rerr := readIndexFile(treeDir, e.path)
		if rerr != nil {
			continue
		}
		if bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw) {
			continue
		}
		kind := repoFileKind(e.path)
		summary := summarizeRepoContent(e.path, raw)
		if summary == "" {
			summary = kind + " 文件"
		}
		symbols := extractSymbols(e.path, string(raw))
		files = append(files, RepoSnapshotFile{Path: e.path, Kind: kind, Summary: summary, Symbols: symbols})
		if kind == "readme" && readmeSummary == "" {
			readmeSummary = truncateRunes(summary, 400)
		}
		if len(topFiles) < 8 {
			topFiles = append(topFiles, e.path)
		}
	}
	if len(files) == 0 {
		return fmt.Errorf("仓库 %s 分支 %s 的文件均无法读取", repo.FullName, branch)
	}
	raw, err := json.Marshal(files)
	if err != nil {
		return err
	}
	now := nowRFC()
	s.emitRunProgress(run, 3, "写入仓库快照索引")
	if _, err := s.DB.Exec(`INSERT INTO repo_snapshots(repo_id,branch,status,commit_sha,files_json,error,indexed_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(repo_id,branch) DO UPDATE SET status='ready', commit_sha=excluded.commit_sha,
			files_json=excluded.files_json, error='', indexed_at=excluded.indexed_at, updated_at=excluded.updated_at`,
		repo.ID, branch, "ready", commit, string(raw), "", now, now); err != nil {
		return err
	}
	_, _ = s.DB.Exec(`UPDATE repositories SET readme_summary=?, top_files=? WHERE id=?`, readmeSummary, jstr(topFiles), repo.ID)
	s.auditAs(run.Requester, "repo.index", "repository", repo.ID, map[string]any{
		"files": len(files), "branch": branch, "commit_sha": commit, "tree_bytes": treeBytes,
	})
	indexDuration := int64(0)
	if run.StartedAt != "" {
		indexDuration = time.Since(parseRFC(run.StartedAt)).Milliseconds()
	}
	s.mergeRunMeta(run.ID, map[string]any{
		"repo_index": map[string]any{
			"branch": branch, "commit_sha": commit, "files": len(files),
			"tree_bytes": treeBytes, "duration_ms": indexDuration,
		},
	})
	s.runEmitSucceeded(run, map[string]any{
		"repository_id": repo.ID, "branch": branch, "commit_sha": commit, "indexed_files": len(files),
	})
	return nil
}
