package service

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	repoCacheTTL            = 24 * time.Hour
	repoCacheMaxBytes       = 2 << 30 // 2 GiB
	repoIndexTimeout        = 2 * time.Minute
)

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

func (s *Service) lockRepoCache(key string) func() {
	s.cacheMu.Lock()
	if s.cacheLocks == nil {
		s.cacheLocks = map[string]*sync.Mutex{}
	}
	mu := s.cacheLocks[key]
	if mu == nil {
		mu = &sync.Mutex{}
		s.cacheLocks[key] = mu
	}
	s.cacheMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

func repoCacheMarker(treeDir string) string { return treeDir + ".ready" }

func repoCacheTreeReady(treeDir string) bool {
	st, err := os.Stat(treeDir)
	if err != nil || !st.IsDir() {
		return false
	}
	entries, err := os.ReadDir(treeDir)
	return err == nil && len(entries) > 0
}

// ensureRepoTree downloads a branch archive once and extracts it into a
// commit-addressed cache shared by repo_index and DSH decomposition. The
// download is streamed to disk (never an in-memory archive) and the extracted
// tree is published with an atomic rename.
func (s *Service) ensureRepoTree(ctx context.Context, c *giteaClient, repo model.Repository, branch string) (string, string, error) {
	owner, name, err := splitRepoFullName(repo.FullName)
	if err != nil {
		return "", "", err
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
		return "", "", giteaToAPIError(err)
	}
	commit := strings.TrimSpace(br.Commit.ID)
	if commit == "" {
		return "", "", fmt.Errorf("仓库 %s 分支 %s 没有可用的 commit sha", repo.FullName, branch)
	}
	treeDir := s.repoCacheEntryDir(repo.ID, commit)
	if repoCacheTreeReady(treeDir) {
		return commit, treeDir, nil
	}
	unlock := s.lockRepoCache(treeDir)
	defer unlock()
	if repoCacheTreeReady(treeDir) {
		return commit, treeDir, nil
	}
	parent := filepath.Dir(treeDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", "", err
	}
	archive, err := os.CreateTemp(parent, ".archive-*.tar.gz")
	if err != nil {
		return "", "", err
	}
	archivePath := archive.Name()
	_ = archive.Close()
	defer os.Remove(archivePath)
	if err := c.downloadArchiveFile(ctx, owner, name, branch, archivePath, dshMaxArchiveBytes); err != nil {
		return "", "", fmt.Errorf("下载仓库 %s(%s)归档失败: %w", repo.FullName, branch, err)
	}
	tmpDir, err := os.MkdirTemp(parent, ".extract-*")
	if err != nil {
		return "", "", err
	}
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(tmpDir)
		}
	}()
	if err := extractTarFile(ctx, archivePath, tmpDir, dshMaxExtractBytes); err != nil {
		return "", "", fmt.Errorf("解压仓库 %s 失败: %w", repo.FullName, err)
	}
	// Publish atomically. If a concurrent process already published, keep it.
	if err := os.Rename(tmpDir, treeDir); err != nil {
		if st, serr := os.Stat(treeDir); serr == nil && st.IsDir() {
			published = true
			_ = os.WriteFile(repoCacheMarker(treeDir), []byte(commit+"\n"), 0o644)
			return commit, treeDir, nil
		}
		return "", "", err
	}
	published = true
	_ = os.WriteFile(repoCacheMarker(treeDir), []byte(commit+"\n"), 0o644)
	return commit, treeDir, nil
}

// materializeRepoTree populates a per-run workspace with hardlinks to the
// shared read-only cache tree. Hardlinks avoid copying bytes while keeping a
// normal directory layout inside the agent workspace (no symlink traversal).
func materializeRepoTree(src, dest string) error {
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
		if err := os.Link(p, target); err == nil {
			return nil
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

// cleanupRepoCache applies TTL and size budgets to the managed cache and
// removes stale decompose temp directories left by crashes.
func (s *Service) cleanupRepoCache() {
	now := time.Now()
	cacheRoot := s.repoCacheRoot()
	if repoDirs, err := os.ReadDir(cacheRoot); err == nil {
		for _, repoDir := range repoDirs {
			if !repoDir.IsDir() {
				continue
			}
			repoPath := filepath.Join(cacheRoot, repoDir.Name())
			entries, _ := os.ReadDir(repoPath)
			remaining := 0
			for _, ent := range entries {
				p := filepath.Join(repoPath, ent.Name())
				info, ierr := ent.Info()
				if ierr != nil {
					continue
				}
				if now.Sub(info.ModTime()) > repoCacheTTL {
					_ = os.RemoveAll(p)
					continue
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

func dirSize(p string) int64 {
	var total int64
	_ = filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

func (s *Service) pruneRepoCacheBySize() error {
	root := s.repoCacheRoot()
	type entry struct {
		path  string
		size  int64
		mtime time.Time
	}
	var entries []entry
	var total int64
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".ready") {
			return nil
		}
		tree := strings.TrimSuffix(p, ".ready")
		if info, ierr := d.Info(); ierr == nil {
			sz := dirSize(tree)
			total += sz
			entries = append(entries, entry{path: tree, size: sz, mtime: info.ModTime()})
		}
		return nil
	})
	if total <= repoCacheMaxBytes {
		return nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].mtime.Before(entries[j].mtime) })
	for _, ent := range entries {
		if total <= repoCacheMaxBytes {
			break
		}
		if time.Since(ent.mtime) < 10*time.Minute {
			continue
		}
		// Wait for any in-flight ensureRepoTree using this entry before pruning.
		unlock := s.lockRepoCache(ent.path)
		_ = os.Remove(repoCacheMarker(ent.path))
		if os.RemoveAll(ent.path) == nil {
			total -= ent.size
		}
		unlock()
	}
	return nil
}
