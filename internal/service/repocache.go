package service

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"mini-workflow/internal/model"
)

const (
	repoCacheDirName        = "_repo_cache"
	repoDecomposeTmpDirName = "_decompose"
	repoIndexTimeout        = 2 * time.Minute
)

type repoCacheEntry struct {
	key      string
	treeDir  string
	ready    chan struct{}
	done     chan struct{}
	building bool
	deleting bool
	refs     int
}

type repoCacheMeta struct {
	RepoID    string `json:"repo_id"`
	Branch    string `json:"branch"`
	CommitSHA string `json:"commit_sha"`
	SizeBytes int64  `json:"size_bytes"`
	Files     int    `json:"files"`
	BuiltAt   string `json:"built_at"`
}

func (s *Service) managedWorkspaceRoot() string {
	root := strings.TrimSpace(s.Config.SandboxWorkspaceRoot)
	if root == "" {
		root = "data/workspaces"
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	_ = os.MkdirAll(root, 0o755)
	return root
}

func (s *Service) repoCacheRoot() string {
	return filepath.Join(s.managedWorkspaceRoot(), repoCacheDirName)
}

func (s *Service) decomposeTmpRoot() string {
	return filepath.Join(s.managedWorkspaceRoot(), repoDecomposeTmpDirName)
}

func (s *Service) repoCacheTTL() time.Duration {
	if s.Config.RepoCacheTTL > 0 {
		return s.Config.RepoCacheTTL
	}
	return 24 * time.Hour
}

func (s *Service) repoCacheMaxBytes() int64 {
	if s.Config.RepoCacheMaxBytes > 0 {
		return s.Config.RepoCacheMaxBytes
	}
	return 2 << 30
}

func safeRepoCacheSegment(v string) string {
	v = strings.TrimSpace(v)
	var b strings.Builder
	for _, r := range v {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), ".")
	if out == "" {
		out = "repo"
	}
	if len(out) > 96 {
		sum := sha256.Sum256([]byte(v))
		out = out[:80] + "-" + hex.EncodeToString(sum[:8])
	}
	return out
}

func (s *Service) repoCacheEntryDir(repoID, commitSHA string) string {
	repoKeyRaw := sha256.Sum256([]byte(repoID))
	repoKey := safeRepoCacheSegment(hex.EncodeToString(repoKeyRaw[:8]))
	commit := safeRepoCacheSegment(commitSHA)
	if commit == "repo" {
		commit = "unknown"
	}
	return filepath.Join(s.repoCacheRoot(), repoKey, commit)
}

func repoCacheMarker(treeDir string) string   { return treeDir + ".ready" }
func repoCacheMetaPath(treeDir string) string { return treeDir + ".meta.json" }

func repoCacheTreeReady(treeDir string) bool {
	st, err := os.Stat(treeDir)
	if err != nil || !st.IsDir() {
		return false
	}
	if _, err := os.Stat(repoCacheMarker(treeDir)); err != nil {
		return false
	}
	entries, err := os.ReadDir(treeDir)
	return err == nil && len(entries) > 0
}

func readRepoCacheMeta(treeDir string) (repoCacheMeta, bool) {
	var m repoCacheMeta
	raw, err := os.ReadFile(repoCacheMetaPath(treeDir))
	if err != nil {
		return m, false
	}
	if json.Unmarshal(raw, &m) != nil {
		return m, false
	}
	return m, true
}

func writeRepoCacheMeta(treeDir string, m repoCacheMeta) {
	raw, err := json.Marshal(m)
	if err != nil {
		return
	}
	_ = os.WriteFile(repoCacheMetaPath(treeDir), raw, 0o644)
}

func closedChan() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

func (s *Service) repoCacheRelease(ent *repoCacheEntry) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			s.cacheMu.Lock()
			if ent.refs > 0 {
				ent.refs--
			}
			s.cacheMu.Unlock()
		})
	}
}

func (s *Service) withRepoFetchSlot(ctx context.Context, fn func() error) error {
	if s.repoFetchSem == nil {
		return fn()
	}
	select {
	case s.repoFetchSem <- struct{}{}:
		defer func() { <-s.repoFetchSem }()
		return fn()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// acquireRepoTree resolves the branch commit and pins a commit-addressed cache
// tree. The returned release function must be called after indexing or
// workspace materialization finishes so cache GC cannot remove it mid-use.
func (s *Service) acquireRepoTree(ctx context.Context, c *giteaClient, repo model.Repository, branch string) (string, string, func(), error) {
	owner, name, err := splitRepoFullName(repo.FullName)
	if err != nil {
		return "", "", nil, err
	}
	branch = strings.TrimSpace(branch)
	if branch == "" {
		branch = repo.DefaultBranch
	}
	if branch == "" {
		branch = "main"
	}
	br, err := c.getBranchCtx(ctx, owner, name, branch)
	if err != nil {
		return "", "", nil, giteaToAPIError(err)
	}
	commit := strings.TrimSpace(br.Commit.ID)
	if commit == "" {
		return "", "", nil, fmt.Errorf("仓库 %s 分支 %s 没有可用的 commit sha", repo.FullName, branch)
	}
	treeDir := s.repoCacheEntryDir(repo.ID, commit)
	for {
		if err := ctx.Err(); err != nil {
			return "", "", nil, err
		}
		s.cacheMu.Lock()
		if s.cacheEntries == nil {
			s.cacheEntries = map[string]*repoCacheEntry{}
		}
		ent := s.cacheEntries[treeDir]
		if ent != nil {
			if ent.deleting {
				done := ent.done
				s.cacheMu.Unlock()
				select {
				case <-done:
					continue
				case <-ctx.Done():
					return "", "", nil, ctx.Err()
				}
			}
			if ent.building {
				ready := ent.ready
				s.cacheMu.Unlock()
				select {
				case <-ready:
					continue
				case <-ctx.Done():
					return "", "", nil, ctx.Err()
				}
			}
			ent.refs++
			s.cacheMu.Unlock()
			return commit, treeDir, s.repoCacheRelease(ent), nil
		}
		if repoCacheTreeReady(treeDir) {
			ent = &repoCacheEntry{key: treeDir, treeDir: treeDir, ready: closedChan(), refs: 1}
			s.cacheEntries[treeDir] = ent
			s.cacheMu.Unlock()
			return commit, treeDir, s.repoCacheRelease(ent), nil
		}
		ent = &repoCacheEntry{key: treeDir, treeDir: treeDir, ready: make(chan struct{}), building: true, refs: 1}
		s.cacheEntries[treeDir] = ent
		s.cacheMu.Unlock()

		buildErr := s.withRepoFetchSlot(ctx, func() error {
			return s.buildRepoCacheEntry(ctx, c, repo, branch, commit, treeDir)
		})

		s.cacheMu.Lock()
		ent.building = false
		if buildErr != nil {
			delete(s.cacheEntries, treeDir)
		}
		close(ent.ready)
		s.cacheMu.Unlock()
		release := s.repoCacheRelease(ent)
		if buildErr != nil {
			release()
			return "", "", nil, buildErr
		}
		return commit, treeDir, release, nil
	}
}

func (s *Service) ensureCacheBudget() error {
	maxBytes := s.repoCacheMaxBytes()
	if maxBytes <= 0 {
		return nil
	}
	_, used := s.repoCacheStats()
	if used+dshMaxArchiveBytes <= maxBytes {
		return nil
	}
	_ = s.pruneRepoCacheBySize()
	_, used = s.repoCacheStats()
	if used+dshMaxArchiveBytes > maxBytes {
		return fmt.Errorf("仓库缓存磁盘预算不足: used=%dMB max=%dMB", used>>20, maxBytes>>20)
	}
	return nil
}

func (s *Service) buildRepoCacheEntry(ctx context.Context, c *giteaClient, repo model.Repository, branch, commit, treeDir string) error {
	if err := s.ensureCacheBudget(); err != nil {
		return err
	}
	parent := filepath.Dir(treeDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	owner, name, err := splitRepoFullName(repo.FullName)
	if err != nil {
		return err
	}
	archive, err := os.CreateTemp(parent, ".archive-*.tar.gz")
	if err != nil {
		return err
	}
	archivePath := archive.Name()
	_ = archive.Close()
	defer os.Remove(archivePath)
	if err := c.downloadArchiveFile(ctx, owner, name, branch, archivePath, dshMaxArchiveBytes); err != nil {
		return fmt.Errorf("下载仓库 %s(%s)归档失败: %w", repo.FullName, branch, err)
	}
	tmpDir, err := os.MkdirTemp(parent, ".extract-*")
	if err != nil {
		return err
	}
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(tmpDir)
		}
	}()
	if err := extractTarFile(ctx, archivePath, tmpDir, dshMaxExtractBytes); err != nil {
		return fmt.Errorf("解压仓库 %s 失败: %w", repo.FullName, err)
	}
	_ = filepath.WalkDir(tmpDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return nil
		}
		if d.Type().IsRegular() {
			_ = os.Chmod(p, 0o444)
		}
		return nil
	})
	files, total := walkTreeStats(tmpDir)
	if err := os.Rename(tmpDir, treeDir); err != nil {
		if !repoCacheTreeReady(treeDir) {
			return err
		}
		_ = os.RemoveAll(tmpDir)
	}
	published = true
	_ = os.WriteFile(repoCacheMarker(treeDir), []byte(commit+"\n"), 0o644)
	writeRepoCacheMeta(treeDir, repoCacheMeta{
		RepoID: repo.ID, Branch: branch, CommitSHA: commit,
		SizeBytes: total, Files: files, BuiltAt: nowRFC(),
	})
	return nil
}

func (s *Service) materializeRepoTree(src, dest string) error {
	mode := strings.ToLower(strings.TrimSpace(s.Config.RepoCacheMaterialize))
	useHardlink := mode == "hardlink"
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if useHardlink {
			if err := os.Link(p, target); err == nil {
				return nil
			}
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}

func extractTarFile(ctx context.Context, archivePath, dest string, maxTotal int64) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("不是有效的 tar.gz 归档: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	entries := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("读取归档失败: %w", err)
		}
		entries++
		if entries > dshMaxArchiveEntries {
			return fmt.Errorf("归档文件数量超过上限")
		}
		raw := strings.ReplaceAll(hdr.Name, "\\", "/")
		clean := path.Clean("/" + raw)
		if clean == "/" || clean == "." {
			continue
		}
		rel := strings.TrimPrefix(clean, "/")
		target := filepath.Join(dest, filepath.FromSlash(rel))
		if !pathInside(dest, target) {
			return fmt.Errorf("归档包含非法路径: %s", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
			if err != nil {
				return err
			}
			remain := maxTotal - total
			if remain < 0 {
				remain = 0
			}
			n, copyErr := io.Copy(out, io.LimitReader(tr, remain+1))
			closeErr := out.Close()
			total += n
			if total > maxTotal {
				return fmt.Errorf("仓库解压后超过大小上限(%d MB)", maxTotal>>20)
			}
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
		default:
			// Symlinks and special files are intentionally skipped.
		}
	}
	return flattenSingleTopDir(dest)
}

func walkTreeStats(root string) (files int, total int64) {
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if d.Type().IsRegular() {
			if info, ierr := d.Info(); ierr == nil {
				files++
				total += info.Size()
			}
		}
		return nil
	})
	return files, total
}

func dirSize(p string) int64 {
	_, total := walkTreeStats(p)
	return total
}

// removeRepoCacheEntry deletes one cached tree only when no reader/indexer has
// pinned it. It also coordinates with concurrent acquirers through the cache map.
func (s *Service) removeRepoCacheEntry(treeDir string) bool {
	s.cacheMu.Lock()
	if s.cacheEntries == nil {
		s.cacheEntries = map[string]*repoCacheEntry{}
	}
	ent := s.cacheEntries[treeDir]
	if ent == nil {
		ent = &repoCacheEntry{key: treeDir, treeDir: treeDir, ready: closedChan(), done: make(chan struct{}), deleting: true}
		s.cacheEntries[treeDir] = ent
	} else {
		if ent.building || ent.deleting || ent.refs > 0 {
			s.cacheMu.Unlock()
			return false
		}
		ent.deleting = true
		ent.done = make(chan struct{})
	}
	done := ent.done
	s.cacheMu.Unlock()

	_ = os.Remove(repoCacheMarker(treeDir))
	_ = os.Remove(repoCacheMetaPath(treeDir))
	_ = os.RemoveAll(treeDir)

	s.cacheMu.Lock()
	if cur := s.cacheEntries[treeDir]; cur == ent {
		delete(s.cacheEntries, treeDir)
	}
	close(done)
	s.cacheMu.Unlock()
	return true
}

type repoCacheDiskEntry struct {
	path  string
	size  int64
	files int
	mtime time.Time
	meta  *repoCacheMeta
}

func (s *Service) repoCacheDiskEntries() []repoCacheDiskEntry {
	root := s.repoCacheRoot()
	var out []repoCacheDiskEntry
	repoDirs, err := os.ReadDir(root)
	if err != nil {
		return out
	}
	for _, repoDir := range repoDirs {
		if !repoDir.IsDir() {
			continue
		}
		repoPath := filepath.Join(root, repoDir.Name())
		entries, _ := os.ReadDir(repoPath)
		for _, ent := range entries {
			if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
				continue
			}
			treeDir := filepath.Join(repoPath, ent.Name())
			if !repoCacheTreeReady(treeDir) {
				continue
			}
			info, ierr := ent.Info()
			if ierr != nil {
				continue
			}
			de := repoCacheDiskEntry{path: treeDir, mtime: info.ModTime()}
			if meta, ok := readRepoCacheMeta(treeDir); ok {
				de.size = meta.SizeBytes
				de.files = meta.Files
				de.meta = &meta
			} else {
				de.files, de.size = walkTreeStats(treeDir)
			}
			out = append(out, de)
		}
	}
	return out
}

func (s *Service) repoCacheStats() (entries int, bytes int64) {
	for _, ent := range s.repoCacheDiskEntries() {
		entries++
		bytes += ent.size
	}
	return entries, bytes
}

func (s *Service) cleanupRepoCache() {
	now := time.Now()
	ttl := s.repoCacheTTL()
	root := s.repoCacheRoot()
	if repoDirs, err := os.ReadDir(root); err == nil {
		for _, repoDir := range repoDirs {
			if !repoDir.IsDir() {
				continue
			}
			repoPath := filepath.Join(root, repoDir.Name())
			entries, _ := os.ReadDir(repoPath)
			remaining := 0
			for _, ent := range entries {
				p := filepath.Join(repoPath, ent.Name())
				info, ierr := ent.Info()
				if ierr != nil {
					continue
				}
				if strings.HasPrefix(ent.Name(), ".") {
					if now.Sub(info.ModTime()) > time.Hour {
						_ = os.RemoveAll(p)
					}
					continue
				}
				if strings.HasSuffix(ent.Name(), ".ready") || strings.HasSuffix(ent.Name(), ".meta.json") {
					treeName := strings.TrimSuffix(strings.TrimSuffix(ent.Name(), ".ready"), ".meta.json")
					if st, serr := os.Stat(filepath.Join(repoPath, treeName)); serr != nil || !st.IsDir() {
						_ = os.Remove(p)
						continue
					}
					remaining++
					continue
				}
				if !ent.IsDir() {
					remaining++
					continue
				}
				if now.Sub(info.ModTime()) > ttl {
					if s.removeRepoCacheEntry(p) {
						continue
					}
				}
				remaining++
			}
			if remaining == 0 {
				_ = os.Remove(repoPath)
			}
		}
	}
	tmpRoot := s.decomposeTmpRoot()
	if entries, err := os.ReadDir(tmpRoot); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			if info, ierr := ent.Info(); ierr == nil && now.Sub(info.ModTime()) > time.Hour {
				_ = os.RemoveAll(filepath.Join(tmpRoot, ent.Name()))
			}
		}
	}
	_ = s.pruneRepoCacheBySize()
}

func (s *Service) pruneRepoCacheBySize() error {
	maxBytes := s.repoCacheMaxBytes()
	if maxBytes <= 0 {
		return nil
	}
	entries := s.repoCacheDiskEntries()
	var total int64
	for _, ent := range entries {
		total += ent.size
	}
	if total <= maxBytes {
		return nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].mtime.Before(entries[j].mtime) })
	for _, ent := range entries {
		if total <= maxBytes {
			break
		}
		if time.Since(ent.mtime) < 10*time.Minute {
			continue
		}
		if s.removeRepoCacheEntry(ent.path) {
			total -= ent.size
		}
	}
	return nil
}
