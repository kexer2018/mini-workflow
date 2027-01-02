package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"mini-workflow/internal/model"
)

// giteaClient is a thin Gitea REST API v1 client bound to one user's token.
type giteaClient struct {
	baseURL  string
	token    string
	user     string // basic-auth fallback for token management
	password string
	hc       *http.Client
}

type giteaError struct {
	Status int
	Body   string
}

func (e *giteaError) Error() string {
	return fmt.Sprintf("gitea HTTP %d: %s", e.Status, e.Body)
}

func newGiteaClient(baseURL, token string) *giteaClient {
	return &giteaClient{baseURL: strings.TrimRight(baseURL, "/"), token: token, hc: &http.Client{Timeout: 20 * time.Second}}
}

func newGiteaBasicClient(baseURL, username, password string) *giteaClient {
	return &giteaClient{baseURL: strings.TrimRight(baseURL, "/"), user: username, password: password, hc: &http.Client{Timeout: 10 * time.Second}}
}

func giteaFlags(code int) bool {
	return code == http.StatusUnauthorized || code == http.StatusForbidden
}

func (c *giteaClient) do(method, apiPath string, q url.Values, body any) ([]byte, int, error) {
	return c.doCtx(context.Background(), method, apiPath, q, body)
}

func (c *giteaClient) doCtx(ctx context.Context, method, apiPath string, q url.Values, body any) ([]byte, int, error) {
	u := c.baseURL + "/api/v1" + apiPath
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "token "+c.token)
	} else if c.user != "" {
		req.SetBasicAuth(c.user, c.password)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("gitea request failed: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 400 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		if msg == "" {
			msg = resp.Status
		}
		return data, resp.StatusCode, &giteaError{Status: resp.StatusCode, Body: msg}
	}
	return data, resp.StatusCode, nil
}

func (c *giteaClient) getJSON(apiPath string, q url.Values, out any) error {
	data, _, err := c.do(http.MethodGet, apiPath, q, nil)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

func giteaPath(parts ...string) string {
	esc := make([]string, len(parts))
	for i, p := range parts {
		esc[i] = url.PathEscape(p)
	}
	return strings.Join(esc, "/")
}

func escapeRepoFilePath(p string) string {
	segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
	return giteaPath(segs...)
}

func splitRepoFullName(full string) (string, string, error) {
	parts := strings.SplitN(strings.TrimSpace(full), "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", errf(http.StatusBadRequest, "INVALID_REPO_FULL_NAME", "仓库 full_name 无效: "+full)
	}
	return parts[0], parts[1], nil
}

// giteaToAPIError converts client/HTTP failures into API errors with actionable codes.
func giteaToAPIError(err error) *APIError {
	if err == nil {
		return nil
	}
	var ae *APIError
	if errors.As(err, &ae) {
		return ae
	}
	var ge *giteaError
	if errors.As(err, &ge) {
		switch {
		case giteaFlags(ge.Status):
			return errf(http.StatusBadGateway, "GITEA_AUTH_FAILED", "Gitea 令牌无效或权限不足，请重新使用 Gitea 账号登录")
		case ge.Status == http.StatusNotFound:
			return errf(http.StatusNotFound, "GITEA_NOT_FOUND", "Gitea 资源不存在: "+ge.Body)
		case ge.Status == http.StatusConflict || ge.Status == http.StatusUnprocessableEntity:
			return errf(http.StatusConflict, "GITEA_CONFLICT", "Gitea 拒绝了请求: "+ge.Body)
		default:
			return errf(http.StatusBadGateway, "GITEA_API_ERROR", "Gitea API 调用失败: "+ge.Body)
		}
	}
	return errf(http.StatusBadGateway, "GITEA_UNREACHABLE", "无法连接 Gitea: "+err.Error())
}

// ---------- auth / tokens ----------

type giteaAccessToken struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	SHA1 string `json:"sha1"`
}

const giteaTokenName = "mini-workflow"

// createGiteaToken replaces the workbench token for a user using their
// username/password (Basic auth). Gitea allows users to manage their own
// tokens through this endpoint.
func createGiteaToken(baseURL, username, password string) (string, error) {
	c := newGiteaBasicClient(baseURL, username, password)
	userPath := "/users" + "/" + giteaPath(username)
	var existing []giteaAccessToken
	if err := c.getJSON(userPath+"/tokens", url.Values{"limit": {"50"}}, &existing); err == nil {
		for _, t := range existing {
			if t.Name == giteaTokenName {
				_, _, _ = c.do(http.MethodDelete, userPath+"/tokens/"+strconv.FormatInt(t.ID, 10), nil, nil)
			}
		}
	}
	body := map[string]any{
		"name":   giteaTokenName,
		"scopes": []string{"write:repository", "write:issue", "write:user"},
	}
	data, _, err := c.do(http.MethodPost, userPath+"/tokens", nil, body)
	if err != nil {
		return "", err
	}
	var tok giteaAccessToken
	if err := json.Unmarshal(data, &tok); err != nil || tok.SHA1 == "" {
		return "", fmt.Errorf("invalid gitea token response")
	}
	return tok.SHA1, nil
}

// ---------- repositories ----------

type giteaRepo struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	FullName      string `json:"full_name"`
	Description   string `json:"description"`
	Language      string `json:"language"`
	DefaultBranch string `json:"default_branch"`
	SSHURL        string `json:"ssh_url"`
	CloneURL      string `json:"clone_url"`
	HTMLURL       string `json:"html_url"`
	OpenIssues    int    `json:"open_issues_count"`
	OpenPRs       int    `json:"open_pr_counter"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
}

func (c *giteaClient) listUserRepos() ([]giteaRepo, error) {
	var all []giteaRepo
	for page := 1; page <= 50; page++ {
		var batch []giteaRepo
		q := url.Values{"limit": {"50"}, "page": {strconv.Itoa(page)}}
		if err := c.getJSON("/user/repos", q, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < 50 {
			break
		}
	}
	return all, nil
}

type giteaBranch struct {
	Name                string   `json:"name"`
	Protected           bool     `json:"protected"`
	StatusCheckContexts []string `json:"status_check_contexts"`
	Commit              struct {
		ID string `json:"id"`
	} `json:"commit"`
}

func (c *giteaClient) listBranches(owner, repo string) ([]giteaBranch, error) {
	var all []giteaBranch
	for page := 1; page <= 20; page++ {
		var batch []giteaBranch
		q := url.Values{"limit": {"50"}, "page": {strconv.Itoa(page)}}
		if err := c.getJSON("/repos/"+giteaPath(owner, repo)+"/branches", q, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < 50 {
			break
		}
	}
	return all, nil
}

func (c *giteaClient) getBranch(owner, repo, branch string) (giteaBranch, error) {
	return c.getBranchCtx(context.Background(), owner, repo, branch)
}

func (c *giteaClient) getBranchCtx(ctx context.Context, owner, repo, branch string) (giteaBranch, error) {
	var b giteaBranch
	data, _, err := c.doCtx(ctx, http.MethodGet, "/repos/"+giteaPath(owner, repo)+"/branches/"+url.PathEscape(branch), nil, nil)
	if err != nil {
		return b, err
	}
	if err := json.Unmarshal(data, &b); err != nil {
		return b, err
	}
	return b, nil
}

// downloadArchiveFile streams a tar.gz snapshot of one repository branch to
// disk without putting credentials into a git remote or workspace.
func (c *giteaClient) downloadArchiveFile(ctx context.Context, owner, repo, ref, dest string, maxBytes int64) error {
	u := c.baseURL + "/api/v1/repos/" + giteaPath(owner, repo) + "/archive/" + url.PathEscape(ref) + ".tar.gz"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "token "+c.token)
	} else if c.user != "" {
		req.SetBasicAuth(c.user, c.password)
	}
	archiveClient := *c.hc
	archiveClient.Timeout = 2 * time.Minute
	resp, err := archiveClient.Do(req)
	if err != nil {
		return fmt.Errorf("gitea archive request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return &giteaError{Status: resp.StatusCode, Body: strings.TrimSpace(string(msg))}
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, maxBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(dest)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(dest)
		return closeErr
	}
	if n > maxBytes {
		_ = os.Remove(dest)
		return fmt.Errorf("仓库归档超过大小上限(%d MB)", maxBytes>>20)
	}
	return nil
}

type giteaContent struct {
	SHA      string `json:"sha"`
	Content  string `json:"content"`
	Encoding string `json:"encoding"`
}

func (c *giteaClient) getContent(owner, repo, ref, filePath string) (string, bool, error) {
	q := url.Values{}
	if ref != "" {
		q.Set("ref", ref)
	}
	data, status, err := c.do(http.MethodGet, "/repos/"+giteaPath(owner, repo)+"/contents/"+escapeRepoFilePath(filePath), q, nil)
	if err != nil {
		if ge, ok := err.(*giteaError); ok && ge.Status == http.StatusNotFound {
			return "", false, nil
		}
		_ = status
		return "", false, err
	}
	var ct giteaContent
	if err := json.Unmarshal(data, &ct); err != nil {
		return "", false, err
	}
	return ct.SHA, true, nil
}

func (c *giteaClient) createBranch(owner, repo, newBranch, oldBranch string) error {
	_, _, err := c.do(http.MethodPost, "/repos/"+giteaPath(owner, repo)+"/branches", nil, map[string]any{
		"new_branch_name": newBranch,
		"old_branch_name": oldBranch,
	})
	return err
}

func (c *giteaClient) putFile(owner, repo, branch, filePath, message string, content []byte, sha string) error {
	body := map[string]any{
		"content": base64.StdEncoding.EncodeToString(content),
		"message": message,
		"branch":  branch,
	}
	if sha != "" {
		body["sha"] = sha
	}
	_, _, err := c.do(http.MethodPut, "/repos/"+giteaPath(owner, repo)+"/contents/"+escapeRepoFilePath(filePath), nil, body)
	return err
}

func (c *giteaClient) deleteFile(owner, repo, branch, filePath, message, sha string) error {
	body := map[string]any{"sha": sha, "message": message, "branch": branch}
	_, _, err := c.do(http.MethodDelete, "/repos/"+giteaPath(owner, repo)+"/contents/"+escapeRepoFilePath(filePath), nil, body)
	return err
}

// ---------- issues ----------

type giteaIssue struct {
	ID      int64  `json:"id"`
	Number  int    `json:"number"`
	State   string `json:"state"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	HTMLURL string `json:"html_url"`
}

func (c *giteaClient) listIssues(owner, repo string) ([]giteaIssue, error) {
	var all []giteaIssue
	for page := 1; page <= 20; page++ {
		var batch []giteaIssue
		q := url.Values{"state": {"all"}, "type": {"issues"}, "limit": {"50"}, "page": {strconv.Itoa(page)}}
		if err := c.getJSON("/repos/"+giteaPath(owner, repo)+"/issues", q, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < 50 {
			break
		}
	}
	return all, nil
}

func (c *giteaClient) createIssue(owner, repo, title, body string) (giteaIssue, error) {
	var issue giteaIssue
	data, _, err := c.do(http.MethodPost, "/repos/"+giteaPath(owner, repo)+"/issues", nil, map[string]any{"title": title, "body": body})
	if err != nil {
		return issue, err
	}
	if err := json.Unmarshal(data, &issue); err != nil {
		return issue, err
	}
	return issue, nil
}

func (c *giteaClient) editIssue(owner, repo string, index int, fields map[string]any) error {
	_, _, err := c.do(http.MethodPatch, "/repos/"+giteaPath(owner, repo)+"/issues/"+strconv.Itoa(index), nil, fields)
	return err
}

// ---------- pull requests ----------

type giteaPRBranch struct {
	Ref string `json:"ref"`
	SHA string `json:"sha"`
}

type giteaPull struct {
	ID             int64         `json:"id"`
	Number         int           `json:"number"`
	Title          string        `json:"title"`
	Body           string        `json:"body"`
	State          string        `json:"state"`
	Merged         bool          `json:"merged"`
	Mergeable      bool          `json:"mergeable"`
	MergeCommitSHA string        `json:"merge_commit_sha"`
	MergedAt       string        `json:"merged_at"`
	MergedBy       *giteaUser    `json:"merged_by"`
	Head           giteaPRBranch `json:"head"`
	Base           giteaPRBranch `json:"base"`
	User           *giteaUser    `json:"user"`
	CreatedAt      string        `json:"created_at"`
	UpdatedAt      string        `json:"updated_at"`
	HTMLURL        string        `json:"html_url"`
}

func (c *giteaClient) listPulls(owner, repo, state string) ([]giteaPull, error) {
	q := url.Values{"state": {state}, "limit": {"50"}, "sort": {"recentupdate"}}
	var out []giteaPull
	err := c.getJSON("/repos/"+giteaPath(owner, repo)+"/pulls", q, &out)
	return out, err
}

func (c *giteaClient) getPull(owner, repo string, index int) (giteaPull, error) {
	var p giteaPull
	err := c.getJSON("/repos/"+giteaPath(owner, repo)+"/pulls/"+strconv.Itoa(index), nil, &p)
	return p, err
}

func (c *giteaClient) createPull(owner, repo, head, base, title, body string) (giteaPull, error) {
	var p giteaPull
	data, _, err := c.do(http.MethodPost, "/repos/"+giteaPath(owner, repo)+"/pulls", nil, map[string]any{
		"head": head, "base": base, "title": title, "body": body,
	})
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return p, err
	}
	return p, nil
}

func (c *giteaClient) getPullDiff(owner, repo string, index int) ([]byte, error) {
	data, _, err := c.do(http.MethodGet, "/repos/"+giteaPath(owner, repo)+"/pulls/"+strconv.Itoa(index)+".diff", nil, nil)
	return data, err
}

func (c *giteaClient) mergePull(owner, repo string, index int, headSHA, title string) error {
	body := map[string]any{"Do": "merge"}
	if headSHA != "" {
		body["head_commit_id"] = headSHA
	}
	if title != "" {
		body["merge_title_field"] = title
	}
	_, _, err := c.do(http.MethodPost, "/repos/"+giteaPath(owner, repo)+"/pulls/"+strconv.Itoa(index)+"/merge", nil, body)
	return err
}

// ---------- commit statuses ----------

type giteaCommitStatus struct {
	ID          int64  `json:"id"`
	Status      string `json:"status"`
	Context     string `json:"context"`
	Description string `json:"description"`
	TargetURL   string `json:"target_url"`
	CreatedAt   string `json:"created_at"`
}

type giteaCombinedStatus struct {
	State    string              `json:"state"`
	Statuses []giteaCommitStatus `json:"statuses"`
}

func (c *giteaClient) combinedStatus(owner, repo, ref string) (giteaCombinedStatus, error) {
	var out giteaCombinedStatus
	q := url.Values{"limit": {"100"}}
	err := c.getJSON("/repos/"+giteaPath(owner, repo)+"/commits/"+url.PathEscape(ref)+"/status", q, &out)
	return out, err
}

// ---------- ssh keys ----------

type giteaSSHKey struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Key         string `json:"key"`
	Fingerprint string `json:"fingerprint"`
	CreatedAt   string `json:"created_at"`
}

func (c *giteaClient) listSSHKeys() ([]giteaSSHKey, error) {
	var out []giteaSSHKey
	err := c.getJSON("/user/keys", nil, &out)
	return out, err
}

func (c *giteaClient) addSSHKey(title, key string) (giteaSSHKey, error) {
	var out giteaSSHKey
	data, _, err := c.do(http.MethodPost, "/user/keys", nil, map[string]any{"title": title, "key": key})
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, err
	}
	return out, nil
}

func (c *giteaClient) deleteSSHKey(id int64) error {
	_, _, err := c.do(http.MethodDelete, "/user/keys/"+strconv.FormatInt(id, 10), nil, nil)
	return err
}

// giteaClientForUser returns an API client using the stored access token of the
// given user. fallbackURL is used when the user's stored gitea_url is empty
// (for example a repository synced from a previous session).
func (s *Service) giteaClientForUser(username, fallbackURL string) (*giteaClient, error) {
	if strings.TrimSpace(username) == "" {
		return nil, errf(http.StatusUnauthorized, "REQUESTER_REQUIRED", "无法确定操作者,请重新登录后重试")
	}
	var baseURL, token string
	err := s.DB.QueryRow(`SELECT gitea_url,gitea_token FROM users WHERE lower(username)=lower(?)`, username).Scan(&baseURL, &token)
	if err != nil || strings.TrimSpace(token) == "" {
		return nil, errf(http.StatusConflict, "GITEA_NOT_LINKED", "当前账号未关联 Gitea 访问令牌，请重新使用 Gitea 账号登录")
	}
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		baseURL = strings.TrimSpace(fallbackURL)
	}
	if baseURL == "" {
		return nil, errf(http.StatusConflict, "GITEA_NOT_LINKED", "当前账号未记录 Gitea 地址，请重新登录")
	}
	return newGiteaClient(s.giteaTransportURL(baseURL), token), nil
}

func (s *Service) giteaForRepo(username string, repo model.Repository) (*giteaClient, error) {
	return s.giteaClientForUser(username, repo.GiteaURL)
}

// SyncRepos pulls the repositories visible to the logged-in Gitea user (with
// branches and protected-branch check contexts) into the local projection.
func (s *Service) SyncRepos() error {
	c, err := s.giteaClientForUser(s.actorUsername(), "")
	if err != nil {
		return err
	}
	repos, err := c.listUserRepos()
	if err != nil {
		return giteaToAPIError(err)
	}
	kept := map[string]bool{}
	for _, gr := range repos {
		owner, name, err := splitRepoFullName(gr.FullName)
		if err != nil || owner == "" || name == "" {
			owner, name = "", ""
			if gr.Name != "" && gr.FullName != "" {
				owner, name, _ = splitRepoFullName(gr.FullName)
			}
		}
		if owner == "" || name == "" {
			continue
		}
		branches, berr := c.listBranches(owner, name)
		names := []string{}
		checks := []string{}
		if berr != nil && len(branches) == 0 {
			// 空仓库（尚无提交）没有分支，不影响其他仓库同步
			branches = nil
		}
		for _, b := range branches {
			names = append(names, b.Name)
			if b.Name == gr.DefaultBranch && b.Protected && len(b.StatusCheckContexts) > 0 {
				checks = b.StatusCheckContexts
			}
		}
		id := fmt.Sprintf("gitea-%d", gr.ID)
		kept[id] = true
		if _, err := s.DB.Exec(`INSERT INTO repositories(id,name,full_name,lang,description,default_branch,required_checks,protected_paths,allow_partial_review,protected_ack_min_role,branches,ssh_url,clone_url,gitea_url,created_at,tags,readme_summary,top_files,issue_count,pr_count,updated_at)
			VALUES(?,?,?,?,?,?,?,'[]',0,'admin',?,?,?,?,?,'[]','','[]',?,?,?)
			ON CONFLICT(id) DO UPDATE SET name=excluded.name, full_name=excluded.full_name, lang=excluded.lang,
			  description=excluded.description, default_branch=excluded.default_branch, required_checks=excluded.required_checks,
			  branches=excluded.branches, ssh_url=excluded.ssh_url, clone_url=excluded.clone_url, gitea_url=excluded.gitea_url,
			  issue_count=excluded.issue_count, pr_count=excluded.pr_count, updated_at=excluded.updated_at`,
			id, gr.Name, gr.FullName, gr.Language, gr.Description, gr.DefaultBranch, jstr(checks), jstr(names),
			gr.SSHURL, gr.CloneURL, strings.TrimRight(c.baseURL, "/"), gr.CreatedAt, gr.OpenIssues, gr.OpenPRs, giteaTime(gr.UpdatedAt)); err != nil {
			return err
		}
	}
	// Prune repositories that are no longer visible in this Gitea instance/user
	// (for example after deleting a repository in Gitea or switching accounts).
	rows, qerr := s.DB.Query(`SELECT id FROM repositories WHERE gitea_url=?`, strings.TrimRight(c.baseURL, "/"))
	if qerr == nil {
		var stale []string
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil && !kept[id] {
				stale = append(stale, id)
			}
		}
		rows.Close()
		for _, id := range stale {
			// Repositories referenced by requirements/task bindings are never
			// pruned just because the syncing user cannot see them in Gitea:
			// deleting the row orphans task_bindings and silently unlocks a
			// bound task, which used to let the same task create duplicate issues.
			var refs int
			if qerr := s.DB.QueryRow(`SELECT (SELECT count(*) FROM requirement_repos WHERE repository_id=?) + (SELECT count(*) FROM task_bindings WHERE repository_id=?)`, id, id).Scan(&refs); qerr != nil || refs > 0 {
				continue
			}
			_, _ = s.DB.Exec(`DELETE FROM repo_snapshots WHERE repo_id=?`, id)
			_, _ = s.DB.Exec(`DELETE FROM repositories WHERE id=?`, id)
		}
	}
	return nil
}
