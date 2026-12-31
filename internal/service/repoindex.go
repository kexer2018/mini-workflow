package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"mini-workflow/internal/model"
)

// repoSnapshotTTL bounds how long an indexed repo snapshot is reused before a
// background refresh is scheduled.
const repoSnapshotTTL = 10 * time.Minute

// RepoSnapshotFile is one indexed chunk of a repository snapshot, built from
// the real file tree and file contents read through the Gitea API.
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

func selectIndexCandidates(entries []giteaTreeEntry) []giteaTreeEntry {
	type cand struct {
		e   giteaTreeEntry
		pri int
	}
	var cands []cand
	for _, e := range entries {
		if e.Type != "blob" {
			continue
		}
		if e.Size > 512<<10 {
			continue
		}
		if !isIndexablePath(e.Path) {
			continue
		}
		pri := indexFilePriority(e.Path)
		if pri > 5 {
			continue
		}
		cands = append(cands, cand{e: e, pri: pri})
	}
	// stable sort by priority then path depth/name
	for i := 1; i < len(cands); i++ {
		for j := i; j > 0; j-- {
			a, b := cands[j-1], cands[j]
			swap := a.pri > b.pri
			if a.pri == b.pri {
				if strings.Count(a.e.Path, "/") != strings.Count(b.e.Path, "/") {
					swap = strings.Count(a.e.Path, "/") > strings.Count(b.e.Path, "/")
				} else {
					swap = a.e.Path > b.e.Path
				}
			}
			if !swap {
				break
			}
			cands[j-1], cands[j] = cands[j], cands[j-1]
		}
	}
	if len(cands) > indexMaxFiles {
		cands = cands[:indexMaxFiles]
	}
	out := make([]giteaTreeEntry, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.e)
	}
	return out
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
			// keep markdown headings, strip leading # markers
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

func (s *Service) snapshotStatus(repoID string) (status, indexedAt string) {
	_ = s.DB.QueryRow(`SELECT status, indexed_at FROM repo_snapshots WHERE repo_id=?`, repoID).Scan(&status, &indexedAt)
	return
}

func (s *Service) setRepoSnapshotStatus(repoID, status, errMsg string) {
	now := nowRFC()
	_, _ = s.DB.Exec(`INSERT INTO repo_snapshots(repo_id,status,error,updated_at) VALUES(?,?,?,?)
		ON CONFLICT(repo_id) DO UPDATE SET status=excluded.status, error=excluded.error, updated_at=excluded.updated_at`,
		repoID, status, errMsg, now)
}

func (s *Service) markRepoIndexFailed(run model.Run, msg string) {
	if run.Kind == model.RunKindRepoIndex && run.RepositoryID != "" {
		s.setRepoSnapshotStatus(run.RepositoryID, "failed", msg)
	}
}

// ensureRepoIndex schedules a repo_index run when the snapshot is missing,
// stale, or previously failed. Ready+fresh snapshots are reused across runs.
func (s *Service) ensureRepoIndex(repoID string) {
	s.enqueueRepoIndex(repoID, "")
}

func (s *Service) enqueueRepoIndex(repoID, reqID string) {
	if repoID == "" {
		return
	}
	if s.activeRunExists(model.RunKindRepoIndex, "", "", "", repoID, "") {
		return
	}
	status, indexedAt := s.snapshotStatus(repoID)
	if status == "ready" {
		if t, err := time.Parse(time.RFC3339, indexedAt); err == nil && time.Since(t) < repoSnapshotTTL {
			return
		}
	}
	repo, err := s.getRepo(repoID)
	if err != nil {
		return
	}
	s.setRepoSnapshotStatus(repoID, "queued", "")
	_, _, _ = s.enqueueRun(enqueueOpts{
		Kind: model.RunKindRepoIndex, RequirementID: reqID, RepositoryID: repoID, Summary: "仓库索引: " + repo.Name,
	})
}

func (s *Service) ensureRequirementRepoIndex(reqID string) {
	repos, _ := s.requirementRepos(reqID)
	if len(repos) == 0 {
		repos, _ = s.ListRepos("", false, false)
	}
	for _, r := range repos {
		s.enqueueRepoIndex(r.ID, reqID)
	}
}

// decomposeWaitingForIndex reports whether any bound repo still lacks a usable
// snapshot (missing/queued/indexing). Failed repos do not block: decompose
// proceeds with metadata-only matching and records the fallback.
func (s *Service) decomposeWaitingForIndex(reqID string) bool {
	repos, _ := s.requirementRepos(reqID)
	if len(repos) == 0 {
		repos, _ = s.ListRepos("", false, false)
	}
	for _, r := range repos {
		status, _ := s.snapshotStatus(r.ID)
		if status != "ready" && status != "failed" {
			return true
		}
	}
	return false
}

func (s *Service) repoSnapshotFiles(repoID string) ([]RepoSnapshotFile, bool) {
	var status, filesJSON string
	if err := s.DB.QueryRow(`SELECT status, files_json FROM repo_snapshots WHERE repo_id=?`, repoID).Scan(&status, &filesJSON); err != nil {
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
				if r.ID == repo.ID && len(r.BoundBranches) > 0 {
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
	owner, name, err := splitRepoFullName(repo.FullName)
	if err != nil {
		return err
	}
	branch := s.indexBranch(repo, run.RequirementID)
	br, err := c.getBranch(owner, name, branch)
	if err != nil {
		return giteaToAPIError(err)
	}
	entries, err := c.listTree(owner, name, br.Commit.ID)
	if err != nil {
		return giteaToAPIError(err)
	}
	candidates := selectIndexCandidates(entries)
	if len(candidates) == 0 {
		return fmt.Errorf("仓库 %s 分支 %s 没有可索引的文本文件", repo.FullName, branch)
	}
	files := make([]RepoSnapshotFile, 0, len(candidates))
	readmeSummary := ""
	topFiles := []string{}
	for _, e := range candidates {
		raw, rerr := c.getRawFile(owner, name, br.Commit.ID, e.Path)
		if rerr != nil {
			continue
		}
		if len(raw) > indexMaxFileBytes {
			raw = raw[:indexMaxFileBytes]
		}
		if bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw) {
			continue
		}
		kind := repoFileKind(e.Path)
		summary := summarizeRepoContent(e.Path, raw)
		if summary == "" {
			summary = repoFileKind(e.Path) + " 文件"
		}
		symbols := extractSymbols(e.Path, string(raw))
		files = append(files, RepoSnapshotFile{Path: e.Path, Kind: kind, Summary: summary, Symbols: symbols})
		if kind == "readme" && readmeSummary == "" {
			readmeSummary = truncateRunes(summary, 400)
		}
		if len(topFiles) < 8 {
			topFiles = append(topFiles, e.Path)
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
	if _, err := s.DB.Exec(`INSERT INTO repo_snapshots(repo_id,status,branch,commit_sha,files_json,error,indexed_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(repo_id) DO UPDATE SET status='ready', branch=excluded.branch, commit_sha=excluded.commit_sha,
			files_json=excluded.files_json, error='', indexed_at=excluded.indexed_at, updated_at=excluded.updated_at`,
		repo.ID, "ready", branch, br.Commit.ID, string(raw), "", now, now); err != nil {
		return err
	}
	_, _ = s.DB.Exec(`UPDATE repositories SET readme_summary=?, top_files=? WHERE id=?`, readmeSummary, jstr(topFiles), repo.ID)
	s.audit("repo.index", "repository", repo.ID, map[string]any{"files": len(files), "branch": branch, "commit_sha": br.Commit.ID})
	s.runEmitSucceeded(run, map[string]any{"repository_id": repo.ID})
	return nil
}
