package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"mini-workflow/internal/model"
	"mini-workflow/internal/sandbox"
	"mini-workflow/internal/store"
)

type APIError struct {
	Status  int
	Code    string
	Message string
	Details any
}

func (e *APIError) Error() string { return e.Code + ": " + e.Message }

func errf(status int, code, msg string, details ...any) *APIError {
	e := &APIError{Status: status, Code: code, Message: msg}
	if len(details) > 0 {
		e.Details = details[0]
	}
	return e
}

type Config struct {
	HostID                    string
	HostName                  string
	WorkerID                  string
	HostCPUCores              int
	HostMemGB                 int
	CPUReserve                int
	MemReserveGB              int
	CPUQuota                  float64
	MemPerSandboxGB           int
	Overcommit                int
	PerUserLimit              int
	ProviderMaxConcurrency    int
	WorkerMaxLocal            int
	ProviderName              string
	ProviderID                string
	ProviderMode              string
	SandboxImage              string
	SandboxDigest             string
	WorkspaceDiskGB           float64
	CSRFToken                 string
	DSHTimeout                time.Duration
	DSHDecomposeMode          string
	DSHDevBin                 string
	DSHNetwork                string
	DSHHostGateway            string
	DSHDevTmpfsMB             int
	DSHEgressMode             string
	DSHEgressNetwork          string
	DSHEgressAllow            []string
	DSHEgressAllowPrivate     bool
	DevAgentMode              string
	SandboxMode               string
	SandboxNetwork            string
	SandboxWorkspaceRoot      string
	SandboxSocket             string
	SandboxUID                int
	SandboxGID                int
	SandboxExecTimeout        time.Duration
	SandboxTestCmd            string
	SandboxTestTimeout        time.Duration
	SandboxTestTimeoutMin     time.Duration
	SandboxTestTimeoutMax     time.Duration
	SandboxMaxRepair          int
	SandboxGitInsecureTLS     bool
	RunHeartbeatInterval      time.Duration
	RunStaleAfter             time.Duration
	RepoCacheTTL              time.Duration
	RepoCacheMaxBytes         int64
	RepoCacheMaterialize      string
	RepoFetchConcurrency      int
	RunLogRetentionDays       int
	RunLogFailedRetentionDays int
	RunLogMaxPerRunKB         int
	RunLogGlobalMaxMB         int
	RunLogGCInterval          time.Duration
	// GiteaURL is the pre-configured code hosting endpoint shown on the login
	// page and used when the client leaves the Gitea URL blank.
	GiteaURL string
	// GiteaInternalURL is the optional server-side endpoint used for Gitea API
	// and git operations when GiteaURL is only reachable from the browser
	// (for example a container name on the Compose network).
	GiteaInternalURL string
}

// giteaTransportURL maps the browser-facing Gitea address to the server-side
// endpoint. Only the configured public URL is rewritten; other user-supplied
// Gitea instances are used as-is.
func (s *Service) giteaTransportURL(publicURL string) string {
	internal := strings.TrimRight(strings.TrimSpace(s.Config.GiteaInternalURL), "/")
	if internal == "" {
		return publicURL
	}
	pub := strings.TrimRight(strings.TrimSpace(publicURL), "/")
	configured := strings.TrimRight(strings.TrimSpace(s.Config.GiteaURL), "/")
	if pub == "" || (configured != "" && strings.EqualFold(pub, configured)) {
		return internal
	}
	return publicURL
}

func DefaultConfig() Config {
	return Config{
		HostID:                    "default",
		HostName:                  "sandbox-host-01",
		WorkerID:                  "worker-1",
		HostCPUCores:              4,
		HostMemGB:                 8,
		CPUReserve:                2,
		MemReserveGB:              6,
		CPUQuota:                  1,
		MemPerSandboxGB:           2,
		Overcommit:                2,
		PerUserLimit:              3,
		ProviderMaxConcurrency:    8,
		WorkerMaxLocal:            32,
		ProviderName:              "DeepSeek",
		ProviderID:                "deepseek",
		SandboxImage:              "wb-sandbox:v1.5.0",
		SandboxDigest:             "sha256:dev-1a2b3c4d",
		WorkspaceDiskGB:           100,
		CSRFToken:                 "dev-csrf-token",
		DSHTimeout:                5 * time.Minute,
		DSHDecomposeMode:          "dsh",
		DSHDevBin:                 "/usr/local/bin/dsh",
		DSHNetwork:                "bridge",
		DSHHostGateway:            "host.docker.internal",
		DSHDevTmpfsMB:             512,
		DSHEgressMode:             "proxy",
		DSHEgressNetwork:          "wb-dsh-egress",
		DevAgentMode:              "dsh",
		SandboxMode:               "auto",
		SandboxNetwork:            "none",
		SandboxWorkspaceRoot:      "data/workspaces",
		SandboxExecTimeout:        3 * time.Minute,
		SandboxTestTimeout:        5 * time.Minute,
		SandboxTestTimeoutMin:     30 * time.Second,
		SandboxTestTimeoutMax:     30 * time.Minute,
		SandboxMaxRepair:          2,
		RunHeartbeatInterval:      15 * time.Second,
		RunStaleAfter:             2 * time.Minute,
		RepoCacheTTL:              24 * time.Hour,
		RepoCacheMaxBytes:         2 << 30,
		RepoCacheMaterialize:      "copy",
		RepoFetchConcurrency:      2,
		RunLogRetentionDays:       30,
		RunLogFailedRetentionDays: 90,
		RunLogMaxPerRunKB:         1024,
		RunLogGlobalMaxMB:         2048,
		RunLogGCInterval:          6 * time.Hour,
	}
}

// serviceCore holds process-wide resources shared by the root service (used by
// background workers) and per-request service views.
type serviceCore struct {
	DB      *sql.DB
	Hub     *Hub
	Config  Config
	Sandbox sandbox.Runtime

	idMu       sync.Mutex
	bindMu     sync.Mutex
	issueMu    sync.Mutex
	schedMu    sync.Mutex
	hbMu       sync.Mutex
	lastHB     time.Time
	lastSlotAt time.Time
	started    time.Time
	wakeCh     chan struct{}

	cacheMu        sync.Mutex
	cacheEntries   map[string]*repoCacheEntry
	cacheSweepMu   sync.Mutex
	lastCacheSweep time.Time

	repoFetchSem chan struct{}

	metricsMu    sync.Mutex
	metricsAt    time.Time
	metricsCache *Metrics
}

// Service is a request-scoped view over serviceCore. actor/actCSRF live here,
// never on shared state, so concurrent requests cannot attribute each other's
// work or Gitea tokens.
type Service struct {
	*serviceCore
	actor   model.User
	actCSRF string
}

func New(st *store.Store, cfg Config) *Service {
	rt := sandbox.NewRuntime(sandbox.Options{
		Mode:          cfg.SandboxMode,
		WorkspaceRoot: cfg.SandboxWorkspaceRoot,
		Image:         cfg.SandboxImage,
		SocketPath:    cfg.SandboxSocket,
		NetworkMode:   cfg.SandboxNetwork,
		UID:           cfg.SandboxUID,
		GID:           cfg.SandboxGID,
		CPUQuota:      cfg.CPUQuota,
		MemoryMB:      int64(cfg.MemPerSandboxGB) * 1024,
		ExecTimeout:   cfg.SandboxExecTimeout,
	})
	if rt.Mode() == "docker" {
		// OrbStack/Docker Desktop VMs may have fewer resources than the host;
		// schedule against the Docker daemon's reported CPU/memory.
		sctx, scancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
		if stDocker, serr := rt.Stats(sctx); serr == nil {
			if stDocker.CPUCores > 0 {
				cfg.HostCPUCores = stDocker.CPUCores
			}
			if stDocker.MemGB > 0 {
				cfg.HostMemGB = int(math.Round(stDocker.MemGB))
			}
		}
		scancel()
	} else if stHost, herr := sandbox.ProbeHost(cfg.SandboxWorkspaceRoot); herr == nil {
		if stHost.CPUCores > 0 {
			cfg.HostCPUCores = stHost.CPUCores
		}
		if stHost.MemGB > 0 {
			cfg.HostMemGB = int(math.Round(stHost.MemGB))
		}
	}
	fetchConcurrency := cfg.RepoFetchConcurrency
	if fetchConcurrency <= 0 {
		fetchConcurrency = 2
	}
	core := &serviceCore{
		DB:           st.DB,
		Hub:          NewHub(),
		Config:       cfg,
		Sandbox:      rt,
		started:      time.Now().UTC(),
		lastHB:       time.Now().UTC(),
		lastSlotAt:   time.Now().UTC(),
		wakeCh:       make(chan struct{}, 1),
		cacheEntries: map[string]*repoCacheEntry{},
		repoFetchSem: make(chan struct{}, fetchConcurrency),
	}
	s := &Service{serviceCore: core}
	s.migrateLegacyAssistantProfiles()
	return s
}

// ForRequest returns a lightweight per-request view with its own identity.
func (s *Service) ForRequest(u model.User, csrf string) *Service {
	if s == nil || s.serviceCore == nil {
		return s
	}
	return &Service{serviceCore: s.serviceCore, actor: u, actCSRF: csrf}
}

// migrateLegacyAssistantProfiles moves pre-profile global assistant edits into
// the profile of the user who made them and restores built-in defaults, so
// personal model/key settings are never shared across users.
func (s *Service) migrateLegacyAssistantProfiles() {
	type defaults struct {
		provider, model, prompt string
		vision                  bool
	}
	seed := map[string]defaults{
		"asst-req":    {"DeepSeek", "deepseek-chat", "你是需求分析助手:阅读需求、附件与仓库元数据,输出结构化草稿任务与仓库建议,不直接创建 Issue。", true},
		"asst-dev":    {"DeepSeek", "deepseek-chat", "你是开发助手:在无凭证沙箱中修改代码、运行测试并提交变更;受保护路径必须人类确认;禁止合并 PR。", false},
		"asst-review": {"DeepSeek", "deepseek-reasoner", "你是代码评审助手:仅基于 diff 输出结构化 findings(blocker/major/minor/nit),不能 merge、不能 resolve。", false},
		"asst-ops":    {"DeepSeek", "deepseek-chat", "你是 CI 运维助手:读取失败检查与日志、定位根因并给出建议;你没有 rerun 工具,重跑必须由人类触发。", false},
	}
	rows, err := s.DB.Query(`SELECT id,provider,model,base_url,api_key,supports_vision,prompt,version,updated_at FROM assistants WHERE version>1 OR base_url<>'' OR api_key<>''`)
	if err != nil {
		return
	}
	type legacy struct {
		id, provider, model, baseURL, apiKey, prompt, updatedAt string
		vision                                                  int
		version                                                 int
	}
	var todo []legacy
	for rows.Next() {
		var l legacy
		if rows.Scan(&l.id, &l.provider, &l.model, &l.baseURL, &l.apiKey, &l.vision, &l.prompt, &l.version, &l.updatedAt) == nil {
			todo = append(todo, l)
		}
	}
	rows.Close()
	for _, l := range todo {
		d, ok := seed[l.id]
		if !ok {
			continue
		}
		actor := ""
		_ = s.DB.QueryRow(`SELECT actor FROM audit_log WHERE action='assistant.update' AND target_id=? ORDER BY rowid DESC LIMIT 1`, l.id).Scan(&actor)
		if actor == "" {
			_ = s.DB.QueryRow(`SELECT username FROM users WHERE role='admin' ORDER BY rowid LIMIT 1`).Scan(&actor)
		}
		if actor != "" {
			_, _ = s.DB.Exec(`INSERT INTO assistant_profiles(username,assistant_id,provider,model,base_url,api_key,supports_vision,prompt,version,updated_at)
				VALUES(?,?,?,?,?,?,?,?,?,?)
				ON CONFLICT(username, assistant_id) DO NOTHING`,
				actor, l.id, l.provider, l.model, l.baseURL, l.apiKey, l.vision, l.prompt, l.version, l.updatedAt)
		}
		_, _ = s.DB.Exec(`UPDATE assistants SET provider=?,model=?,base_url='',api_key='',supports_vision=?,prompt=?,version=1,updated_at=? WHERE id=?`,
			d.provider, d.model, b2i(d.vision), d.prompt, l.updatedAt, l.id)
	}
}

// Start launches the scheduler loop and heartbeat updater.
func (s *Service) Start() {
	s.reapOwnStaleRuns()
	go s.cleanupRepoCache()
	go s.reconcileSandboxState()
	go s.schedulerLoop()
	s.StartLogRetentionLoop()
}

func (s *Service) maybeCleanupRepoCache() {
	s.cacheSweepMu.Lock()
	if time.Since(s.lastCacheSweep) < 10*time.Minute {
		s.cacheSweepMu.Unlock()
		return
	}
	s.lastCacheSweep = time.Now()
	s.cacheSweepMu.Unlock()
	go s.cleanupRepoCache()
}

func (s *Service) Wake() {
	select {
	case s.wakeCh <- struct{}{}:
	default:
	}
}

func (s *Service) heartbeat() {
	s.hbMu.Lock()
	s.lastHB = time.Now().UTC()
	s.hbMu.Unlock()
	s.renewSandboxSlotsIfDue()
}

func (s *Service) lastHeartbeat() time.Time {
	s.hbMu.Lock()
	defer s.hbMu.Unlock()
	return s.lastHB
}

func nowRFC() string { return time.Now().UTC().Format(time.RFC3339) }

func parseRFC(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t, _ = time.Parse(time.RFC3339Nano, s)
	}
	return t
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func i2b(i int) bool { return i != 0 }

func jstr(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func jint(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case float64:
		return int(x)
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	}
	return 0
}

func (s *Service) nextID(prefix string) string {
	id, _ := s.nextIDTx(nil, prefix)
	return id
}

// nextIDTx allocates an ID inside an existing transaction so task IDs and
// their rows commit or roll back together.
func (s *Service) nextIDTx(tx *sql.Tx, prefix string) (string, error) {
	s.idMu.Lock()
	defer s.idMu.Unlock()
	var raw string
	var err error
	if tx != nil {
		err = tx.QueryRow(`SELECT value FROM meta WHERE key='seq'`).Scan(&raw)
	} else {
		err = s.DB.QueryRow(`SELECT value FROM meta WHERE key='seq'`).Scan(&raw)
	}
	if err != nil && err != sql.ErrNoRows {
		return "", err
	}
	n, _ := strconv.Atoi(raw)
	n++
	if tx != nil {
		_, err = tx.Exec(`UPDATE meta SET value=? WHERE key='seq'`, strconv.Itoa(n))
	} else {
		_, err = s.DB.Exec(`UPDATE meta SET value=? WHERE key='seq'`, strconv.Itoa(n))
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s-%d", prefix, n), nil
}

func (s *Service) nextCounter(key string) int {
	s.idMu.Lock()
	defer s.idMu.Unlock()
	var raw string
	_ = s.DB.QueryRow(`SELECT value FROM meta WHERE key=?`, key).Scan(&raw)
	n, _ := strconv.Atoi(raw)
	if n <= 0 {
		n = 1
	}
	_, _ = s.DB.Exec(`UPDATE meta SET value=? WHERE key=?`, strconv.Itoa(n+1), key)
	return n
}

func (s *Service) currentUser() model.User { return s.actor }

func (s *Service) actorUsername() string { return s.actor.Username }
func (s *Service) actorName() string {
	u := s.actor
	if u.DisplayName != "" {
		return u.DisplayName
	}
	return u.Username
}

func (s *Service) Me() model.User { return s.currentUser() }

func (s *Service) Summary() model.Summary {
	u := s.currentUser()
	var openPRs, activeRuns, queuedRuns, unread int
	_ = s.DB.QueryRow(`SELECT count(*) FROM pull_requests WHERE state='open'`).Scan(&openPRs)
	_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE status='running'`).Scan(&activeRuns)
	_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE status='queued'`).Scan(&queuedRuns)
	_ = s.DB.QueryRow(`SELECT count(*) FROM notifications WHERE read=0`).Scan(&unread)
	csrf := s.Config.CSRFToken
	if s.actCSRF != "" {
		csrf = s.actCSRF
	}
	mode := "unconfigured"
	if s.llmConfigured() {
		mode = "live"
	}
	return model.Summary{
		Me: u,
		Counts: model.Counts{
			OpenPRCount: openPRs, ActiveRunCount: activeRuns, QueuedRunCount: queuedRuns, UnreadNotifications: unread,
		},
		ProviderMode: mode,
		ServerTime:   nowRFC(),
		CSRFToken:    csrf,
	}
}

// ---------- audit / notifications / system comments ----------
func (s *Service) audit(action, targetType, targetID string, meta any) {
	s.auditAs(s.actorUsername(), action, targetType, targetID, meta)
}

func (s *Service) auditAs(actor, action, targetType, targetID string, meta any) {
	id := s.nextID("audit")
	_, _ = s.DB.Exec(`INSERT INTO audit_log(id,actor,action,target_type,target_id,meta,created_at) VALUES(?,?,?,?,?,?,?)`,
		id, actor, action, targetType, targetID, jstr(meta), nowRFC())
}

func (s *Service) mergeRunMeta(runID string, updates map[string]any) {
	if runID == "" || len(updates) == 0 {
		return
	}
	var raw string
	if err := s.DB.QueryRow(`SELECT meta FROM agent_runs WHERE id=?`, runID).Scan(&raw); err != nil {
		return
	}
	meta := map[string]any{}
	_ = json.Unmarshal([]byte(raw), &meta)
	for k, v := range updates {
		meta[k] = v
	}
	_, _ = s.DB.Exec(`UPDATE agent_runs SET meta=? WHERE id=?`, jstr(meta), runID)
}

func (s *Service) addNotification(kind, text, route string) model.Notification {
	n := model.Notification{
		ID: s.nextID("n"), Kind: kind, Text: text, Route: route, Read: false, CreatedAt: nowRFC(),
	}
	_, _ = s.DB.Exec(`INSERT INTO notifications(id,kind,text,route,read,created_at) VALUES(?,?,?,?,0,?)`,
		n.ID, n.Kind, n.Text, n.Route, n.CreatedAt)
	s.Hub.Publish("notification.created", map[string]any{"notification_id": n.ID})
	return n
}

func (s *Service) addSystemComment(scopeType, scopeID, body string) model.Comment {
	c := model.Comment{
		ID: s.nextID("c"), ScopeType: scopeType, ScopeID: scopeID,
		Author:    model.CommentAuthor{Type: "system", Name: "系统"},
		Payload:   map[string]any{"version": 1, "type": "text", "body": body},
		CreatedAt: nowRFC(),
	}
	s.insertComment(c)
	s.Hub.Publish("comment.created", map[string]any{
		"comment_id": c.ID, "scope_type": scopeType, "scope_id": scopeID,
		"requirement_id": s.requirementIDForScope(scopeType, scopeID),
	})
	return c
}

func (s *Service) insertComment(c model.Comment) {
	_, _ = s.DB.Exec(`INSERT INTO comments(id,scope_type,scope_id,author_type,author_key,author_name,author_bot,state,run_id,reply_to_id,payload,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		c.ID, c.ScopeType, c.ScopeID, c.Author.Type, c.Author.Key, c.Author.Name, c.Author.Bot, c.State, c.RunID, c.ReplyToID, jstr(c.Payload), c.CreatedAt, c.UpdatedAt)
}

func (s *Service) requirementIDForScope(scopeType, scopeID string) string {
	switch scopeType {
	case "requirement":
		return scopeID
	case "task":
		var rid string
		_ = s.DB.QueryRow(`SELECT requirement_id FROM tasks WHERE id=?`, scopeID).Scan(&rid)
		return rid
	}
	return ""
}

// ---------- repositories ----------
func scanRepo(sc interface{ Scan(...any) error }) (model.Repository, error) {
	var r model.Repository
	var checks, protected, branches, tags, topFiles string
	var allow, created string
	err := sc.Scan(&r.ID, &r.Name, &r.FullName, &r.Lang, &r.Description, &r.DefaultBranch, &checks, &protected, &allow, &r.ProtectedAckMinRole, &branches, &r.SSHURL, &created, &tags, &r.ReadmeSummary, &topFiles, &r.CloneURL, &r.GiteaURL, &r.IssueCount, &r.PRCount, &r.UpdatedAt)
	if err != nil {
		return r, err
	}
	_ = json.Unmarshal([]byte(tags), &r.Tags)
	_ = json.Unmarshal([]byte(topFiles), &r.TopFiles)
	_ = json.Unmarshal([]byte(checks), &r.RequiredChecks)
	if r.RequiredChecks == nil {
		r.RequiredChecks = []string{}
	}
	_ = json.Unmarshal([]byte(protected), &r.ProtectedPaths)
	if r.ProtectedPaths == nil {
		r.ProtectedPaths = []string{}
	}
	_ = json.Unmarshal([]byte(branches), &r.Branches)
	if r.Branches == nil {
		r.Branches = []string{}
	}
	r.AllowPartialReview = i2b(atoi(allow))
	r.CreatedAt = created
	r.CloneCommand = "git clone " + r.SSHURL
	return r, nil
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

const repoColumns = `id,name,full_name,lang,description,default_branch,required_checks,protected_paths,allow_partial_review,protected_ack_min_role,branches,ssh_url,created_at,tags,readme_summary,top_files,clone_url,gitea_url,issue_count,pr_count,updated_at`

func (s *Service) getRepo(id string) (model.Repository, error) {
	r, err := scanRepo(s.DB.QueryRow(`SELECT `+repoColumns+` FROM repositories WHERE id=?`, id))
	if err == sql.ErrNoRows {
		return r, errf(http.StatusNotFound, "REPO_NOT_FOUND", "仓库不存在")
	}
	return r, err
}

func (s *Service) ListRepos(query string, includeBranches, includePRs bool) ([]model.Repository, error) {
	rows, err := s.DB.Query(`SELECT ` + repoColumns + ` FROM repositories ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(query))
	var all []model.Repository
	for rows.Next() {
		r, err := scanRepo(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, r)
	}
	rows.Close()
	var out []model.Repository
	for _, r := range all {
		if q != "" && !strings.Contains(strings.ToLower(r.Name+" "+r.FullName+" "+r.Description+" "+r.Lang), q) {
			continue
		}
		if !includeBranches {
			r.Branches = nil
		}
		if includePRs {
			outPRs, _ := s.ListPullRequests("", r.ID, "")
			for _, p := range outPRs {
				r.PRs = append(r.PRs, model.PRListRef{ID: p.ID, Number: p.Number, Title: p.Title, State: p.State})
			}
			if r.PRs == nil {
				r.PRs = []model.PRListRef{}
			}
		}
		out = append(out, r)
	}
	if out == nil {
		out = []model.Repository{}
	}
	return out, nil
}

func (s *Service) ListReposPage(query, filter string, includeBranches, includePRs bool, page, pageSize int) (RepoListResult, error) {
	all, err := s.ListRepos("", includeBranches, includePRs)
	if err != nil {
		return RepoListResult{}, err
	}
	stats := RepoListStats{TotalRepos: len(all)}
	for _, r := range all {
		if len(r.Branches) > 0 {
			stats.BranchCount += len(r.Branches)
		} else {
			stats.BranchCount++
		}
		stats.OpenPRCount += r.PRCount
	}
	q := strings.ToLower(strings.TrimSpace(query))
	filter = strings.ToLower(strings.TrimSpace(filter))
	filtered := make([]model.Repository, 0, len(all))
	for _, r := range all {
		if q != "" && !strings.Contains(strings.ToLower(r.Name+" "+r.FullName+" "+r.Description+" "+r.Lang), q) {
			continue
		}
		if filter == "pr" && r.PRCount <= 0 {
			continue
		}
		if filter == "issue" && r.IssueCount <= 0 {
			continue
		}
		filtered = append(filtered, r)
	}
	total := len(filtered)
	page, pageSize, pages := normalizePagination(page, pageSize, listDefaultPageSize, listMaxPageSize, total)
	out := RepoListResult{
		Items: []model.Repository{}, Total: total, Page: page, PageSize: pageSize,
		TotalPages: pages, Stats: stats,
	}
	if total == 0 {
		return out, nil
	}
	start := (page - 1) * pageSize
	end := start + pageSize
	if end > total {
		end = total
	}
	out.Items = append(out.Items, filtered[start:end]...)
	return out, nil
}

func (s *Service) GetRepoBranches(id string) ([]string, error) {
	r, err := s.getRepo(id)
	if err != nil {
		return nil, err
	}
	return r.Branches, nil
}

func (s *Service) CloneURL(id string) (map[string]string, error) {
	r, err := s.getRepo(id)
	if err != nil {
		return nil, err
	}
	return map[string]string{"ssh_url": r.SSHURL, "clone_url": r.CloneURL, "clone_command": r.CloneCommand}, nil
}

// ---------- providers / assistants / skills ----------
func (s *Service) Providers() []model.ProviderInfo {
	return []model.ProviderInfo{
		{ID: "deepseek", Name: "DeepSeek", Models: []string{"deepseek-chat", "deepseek-reasoner"}, MaxConcurrency: s.Config.ProviderMaxConcurrency},
		{ID: "openai", Name: "OpenAI", Models: []string{"gpt-4.1", "gpt-4.1-mini", "o4-mini"}, MaxConcurrency: s.Config.ProviderMaxConcurrency},
		{ID: "anthropic", Name: "Anthropic", Models: []string{"claude-sonnet-4-5", "claude-opus-4-1"}, MaxConcurrency: 4},
		{ID: "custom", Name: "自定义", Models: []string{}, MaxConcurrency: s.Config.ProviderMaxConcurrency},
	}
}

func providerExists(idOrName string) (string, bool) {
	for _, p := range []struct{ id, name string }{
		{"deepseek", "DeepSeek"}, {"openai", "OpenAI"}, {"anthropic", "Anthropic"}, {"custom", "自定义"},
	} {
		if strings.EqualFold(p.id, idOrName) || strings.EqualFold(p.name, idOrName) {
			return p.name, true
		}
	}
	return "", false
}

func (s *Service) ListAssistants() ([]model.Assistant, error) {
	rows, err := s.DB.Query(`SELECT id,key,kind,name,bot,provider,model,supports_vision,enabled,prompt,tools,max_steps,version,updated_at,base_url,api_key FROM assistants ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	var all []model.Assistant
	for rows.Next() {
		a, err := scanAssistant(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, a)
	}
	rows.Close()
	username := s.actorUsername()
	cutoff24 := time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339)
	for i := range all {
		all[i] = s.effectiveAssistant(all[i], username)
		all[i].RecentRuns = s.assistantRecentRuns(all[i].Key, 4)
		all[i].CallCount24h, all[i].SuccessRate24h = s.assistantCallStats(all[i].Key, cutoff24)
	}
	if all == nil {
		all = []model.Assistant{}
	}
	return all, nil
}

func (s *Service) assistantRecentRuns(assistantKey string, limit int) []model.AssistantRecentRun {
	if limit <= 0 {
		limit = 4
	}
	rows, err := s.DB.Query(`SELECT id,kind,mode,status,requirement_id,task_id,pull_request_id,created_at,started_at,ended_at,error FROM agent_runs WHERE assistant_key=? ORDER BY rowid DESC LIMIT ?`, assistantKey, limit)
	if err != nil {
		return []model.AssistantRecentRun{}
	}
	defer rows.Close()
	out := []model.AssistantRecentRun{}
	for rows.Next() {
		var r model.AssistantRecentRun
		var reqID, taskID, prID, started string
		if rows.Scan(&r.ID, &r.Kind, &r.Mode, &r.Status, &reqID, &taskID, &prID, &r.CreatedAt, &started, &r.EndedAt, &r.Error) != nil {
			continue
		}
		r.SubjectTitle = runKindLabel(r.Kind)
		switch {
		case taskID != "":
			var title string
			if s.DB.QueryRow(`SELECT title FROM tasks WHERE id=?`, taskID).Scan(&title) == nil && title != "" {
				r.SubjectTitle = title
			}
		case prID != "":
			var num int
			if s.DB.QueryRow(`SELECT number FROM pull_requests WHERE id=?`, prID).Scan(&num) == nil {
				r.SubjectTitle = fmt.Sprintf("PR #%d", num)
			}
		case reqID != "":
			var title string
			if s.DB.QueryRow(`SELECT title FROM requirements WHERE id=?`, reqID).Scan(&title) == nil && title != "" {
				r.SubjectTitle = title
			}
		}
		startT, e1 := time.Parse(time.RFC3339, started)
		endT, e2 := time.Parse(time.RFC3339, r.EndedAt)
		if e1 == nil && e2 == nil && !endT.Before(startT) {
			r.DurationMs = endT.Sub(startT).Milliseconds()
		}
		out = append(out, r)
	}
	return out
}

func (s *Service) assistantCallStats(assistantKey, cutoff24 string) (int, int) {
	var calls, terminal, success int
	_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE assistant_key=? AND created_at >= ?`, assistantKey, cutoff24).Scan(&calls)
	_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE assistant_key=? AND created_at >= ? AND status IN ('succeeded','failed','cancelled')`, assistantKey, cutoff24).Scan(&terminal)
	_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE assistant_key=? AND created_at >= ? AND status='succeeded'`, assistantKey, cutoff24).Scan(&success)
	rate := 0
	if terminal > 0 {
		rate = int(math.Round(float64(success) / float64(terminal) * 100))
	}
	return calls, rate
}

func (s *Service) AssistantStats(providerCount int) model.AssistantStats {
	cutoff24 := time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339)
	st := model.AssistantStats{Providers: providerCount}
	_ = s.DB.QueryRow(`SELECT count(*) FROM assistants`).Scan(&st.Assistants)
	_ = s.DB.QueryRow(`SELECT count(*) FROM skills`).Scan(&st.Skills)
	st.Skills += len(builtinSkillDefs)
	_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE created_at >= ?`, cutoff24).Scan(&st.Calls24h)
	var terminal, success int
	_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE created_at >= ? AND status IN ('succeeded','failed','cancelled')`, cutoff24).Scan(&terminal)
	_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE created_at >= ? AND status='succeeded'`, cutoff24).Scan(&success)
	if terminal > 0 {
		st.SuccessRate = int(math.Round(float64(success) / float64(terminal) * 100))
	}
	return st
}

func scanAssistant(sc interface{ Scan(...any) error }) (model.Assistant, error) {
	var a model.Assistant
	var vision, enabled int
	var tools string
	err := sc.Scan(&a.ID, &a.Key, &a.Kind, &a.Name, &a.Bot, &a.Provider, &a.Model, &vision, &enabled, &a.Prompt, &tools, &a.MaxSteps, &a.Version, &a.UpdatedAt, &a.BaseURL, &a.APIKey)
	if err != nil {
		return a, err
	}
	a.HasAPIKey = strings.TrimSpace(a.APIKey) != ""
	a.SupportsVision = i2b(vision)
	a.Enabled = i2b(enabled)
	_ = json.Unmarshal([]byte(tools), &a.Tools)
	if a.Tools == nil {
		a.Tools = []string{}
	}
	a.Skills = []model.Skill{}
	return a, nil
}

func (s *Service) getAssistantBase(idOrKey string) (model.Assistant, error) {
	a, err := scanAssistant(s.DB.QueryRow(`SELECT id,key,kind,name,bot,provider,model,supports_vision,enabled,prompt,tools,max_steps,version,updated_at,base_url,api_key FROM assistants WHERE id=? OR key=?`, idOrKey, idOrKey))
	if err == sql.ErrNoRows {
		return a, errf(http.StatusNotFound, "ASSISTANT_NOT_FOUND", "助手不存在")
	}
	if err != nil {
		return a, err
	}
	return a, nil
}

// effectiveAssistant overlays the user's personal profile onto the shared
// assistant definition. Skills are also scoped per user.
func (s *Service) effectiveAssistant(base model.Assistant, username string) model.Assistant {
	a := base
	var vision int
	err := s.DB.QueryRow(`SELECT provider,model,base_url,api_key,supports_vision,prompt,version,updated_at FROM assistant_profiles WHERE username=? AND assistant_id=?`, username, base.ID).
		Scan(&a.Provider, &a.Model, &a.BaseURL, &a.APIKey, &vision, &a.Prompt, &a.Version, &a.UpdatedAt)
	if err == nil {
		a.SupportsVision = i2b(vision)
	}
	a.HasAPIKey = strings.TrimSpace(a.APIKey) != ""
	a.Skills = append(builtinSkillsForAssistant(a.ID), s.skillsForAssistant(a.ID, username)...)
	return a
}

func (s *Service) getAssistantForUser(idOrKey, username string) (model.Assistant, error) {
	base, err := s.getAssistantBase(idOrKey)
	if err != nil {
		return base, err
	}
	return s.effectiveAssistant(base, username), nil
}

func (s *Service) getAssistant(idOrKey string) (model.Assistant, error) {
	return s.getAssistantForUser(idOrKey, s.actorUsername())
}

func (s *Service) skillsForAssistant(asstID, owner string) []model.Skill {
	rows, err := s.DB.Query(`SELECT id,assistant_id,name,description,applies_to,content_md,version,created_at,updated_at FROM skills WHERE assistant_id=? AND owner=? ORDER BY rowid`, asstID, owner)
	if err != nil {
		return []model.Skill{}
	}
	defer rows.Close()
	var out []model.Skill
	for rows.Next() {
		var k model.Skill
		if err := rows.Scan(&k.ID, &k.AssistantID, &k.Name, &k.Description, &k.AppliesTo, &k.ContentMD, &k.Version, &k.CreatedAt, &k.UpdatedAt); err == nil {
			out = append(out, k)
		}
	}
	if out == nil {
		out = []model.Skill{}
	}
	return out
}

type AssistantPatch struct {
	Provider       string  `json:"provider"`
	ProviderID     string  `json:"provider_id"`
	Model          string  `json:"model"`
	BaseURL        *string `json:"base_url"`
	APIKey         *string `json:"api_key"`
	ClearAPIKey    bool    `json:"clear_api_key"`
	SupportsVision *bool   `json:"supports_vision"`
	SystemPrompt   string  `json:"system_prompt"`
	Prompt         string  `json:"prompt"`
	Version        *int    `json:"version"`
}

type AssistantModelsInput struct {
	ProviderID string `json:"provider_id"`
	BaseURL    string `json:"base_url"`
	APIKey     string `json:"api_key"`
}

// AssistantModels lists models from the provider endpoint using the assistant's
// saved settings overlaid with the values currently typed in the config form.
func (s *Service) AssistantModels(id string, in AssistantModelsInput) ([]string, error) {
	cur, err := s.getAssistant(id)
	if err != nil {
		return nil, err
	}
	if in.ProviderID != "" {
		name, ok := providerExists(in.ProviderID)
		if !ok {
			return nil, errf(http.StatusBadRequest, "INVALID_PROVIDER", "未知的 Provider")
		}
		cur.Provider = name
	}
	if v := strings.TrimRight(strings.TrimSpace(in.BaseURL), "/"); v != "" {
		if !strings.HasPrefix(v, "http://") && !strings.HasPrefix(v, "https://") {
			return nil, errf(http.StatusBadRequest, "INVALID_BASE_URL", "Base URL 必须以 http:// 或 https:// 开头")
		}
		cur.BaseURL = v
	}
	if v := strings.TrimSpace(in.APIKey); v != "" {
		cur.APIKey = v
	}
	l, err := s.llmEndpoint(cur)
	if err != nil {
		return nil, err
	}
	return l.listModels()
}

func (s *Service) PatchAssistant(id string, p AssistantPatch) (model.Assistant, error) {
	username := s.actorUsername()
	cur, err := s.getAssistant(id)
	if err != nil {
		return cur, err
	}
	var profileVersion int
	hasProfile := s.DB.QueryRow(`SELECT version FROM assistant_profiles WHERE username=? AND assistant_id=?`, username, cur.ID).Scan(&profileVersion) == nil
	expectedVersion := cur.Version
	if hasProfile {
		expectedVersion = profileVersion
	}
	if p.Version != nil && *p.Version != expectedVersion {
		return cur, errf(http.StatusConflict, "VERSION_CONFLICT", "助手配置已被修改,请刷新后重试")
	}
	if p.Provider != "" || p.ProviderID != "" {
		pid := p.ProviderID
		if pid == "" {
			pid = p.Provider
		}
		name, ok := providerExists(pid)
		if !ok {
			return cur, errf(http.StatusBadRequest, "INVALID_PROVIDER", "未知的 Provider")
		}
		cur.Provider = name
	}
	if strings.TrimSpace(p.Model) != "" {
		cur.Model = strings.TrimSpace(p.Model)
	}
	if p.BaseURL != nil {
		cur.BaseURL = strings.TrimRight(strings.TrimSpace(*p.BaseURL), "/")
		if cur.BaseURL != "" && !strings.HasPrefix(cur.BaseURL, "http://") && !strings.HasPrefix(cur.BaseURL, "https://") {
			return cur, errf(http.StatusBadRequest, "INVALID_BASE_URL", "Base URL 必须以 http:// 或 https:// 开头")
		}
	}
	if p.ClearAPIKey {
		cur.APIKey = ""
	}
	if p.APIKey != nil && strings.TrimSpace(*p.APIKey) != "" {
		cur.APIKey = strings.TrimSpace(*p.APIKey)
	}
	if strings.EqualFold(cur.Provider, "自定义") || strings.EqualFold(cur.Provider, "custom") {
		if cur.BaseURL == "" {
			return cur, errf(http.StatusBadRequest, "INVALID_BASE_URL", "自定义 Provider 必须填写 Base URL")
		}
	}
	if p.SupportsVision != nil {
		cur.SupportsVision = *p.SupportsVision
	}
	prompt := p.SystemPrompt
	if prompt == "" {
		prompt = p.Prompt
	}
	if strings.TrimSpace(prompt) != "" {
		if len(prompt) > 20000 {
			return cur, errf(http.StatusBadRequest, "PROMPT_TOO_LONG", "System Prompt 长度不能超过 20000 字符")
		}
		cur.Prompt = strings.TrimSpace(prompt)
	}
	cur.Version = expectedVersion + 1
	cur.UpdatedAt = nowRFC()
	_, err = s.DB.Exec(`INSERT INTO assistant_profiles(username,assistant_id,provider,model,base_url,api_key,supports_vision,prompt,version,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(username, assistant_id) DO UPDATE SET provider=excluded.provider, model=excluded.model,
		base_url=excluded.base_url, api_key=excluded.api_key, supports_vision=excluded.supports_vision,
		prompt=excluded.prompt, version=excluded.version, updated_at=excluded.updated_at`,
		username, cur.ID, cur.Provider, cur.Model, cur.BaseURL, cur.APIKey, b2i(cur.SupportsVision), cur.Prompt, cur.Version, cur.UpdatedAt)
	if err != nil {
		return cur, err
	}
	s.audit("assistant.update", "assistant", cur.ID, map[string]any{"version": cur.Version, "username": username})
	cur.Skills = s.skillsForAssistant(cur.ID, username)
	return cur, nil
}

func (s *Service) ListSkills() ([]model.Skill, error) {
	out := append([]model.Skill{}, builtinSkillDefs...)
	rows, err := s.DB.Query(`SELECT id,assistant_id,name,description,applies_to,content_md,version,created_at,updated_at FROM skills WHERE owner=? ORDER BY rowid`, s.actorUsername())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k model.Skill
		if err := rows.Scan(&k.ID, &k.AssistantID, &k.Name, &k.Description, &k.AppliesTo, &k.ContentMD, &k.Version, &k.CreatedAt, &k.UpdatedAt); err == nil {
			out = append(out, k)
		}
	}
	if out == nil {
		out = []model.Skill{}
	}
	return out, nil
}

type SkillInput struct {
	AssistantID  string `json:"assistant_id"`
	AssistantKey string `json:"assistant_key"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	AppliesTo    string `json:"applies_to"`
	ContentMD    string `json:"content_md"`
	Version      *int   `json:"version"`
}

var validApplies = map[string]bool{"decompose": true, "implement": true, "review": true, "diagnose": true}

func (s *Service) CreateSkill(in SkillInput) (model.Skill, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 80 {
		return model.Skill{}, errf(http.StatusBadRequest, "INVALID_SKILL", "Skill 名称必填且不超过 80 字符")
	}
	if !validApplies[in.AppliesTo] {
		in.AppliesTo = "decompose"
	}
	if len(in.ContentMD) > 32*1024 {
		return model.Skill{}, errf(http.StatusBadRequest, "SKILL_TOO_LARGE", "Skill 内容不能超过 32KB")
	}
	asstID := in.AssistantID
	if asstID == "" && in.AssistantKey != "" {
		if a, err := s.getAssistant(in.AssistantKey); err == nil {
			asstID = a.ID
		}
	}
	if asstID == "" {
		return model.Skill{}, errf(http.StatusBadRequest, "ASSISTANT_REQUIRED", "请指定所属助手")
	}
	if _, err := s.getAssistant(asstID); err != nil {
		return model.Skill{}, err
	}
	k := model.Skill{
		ID: s.nextID("sk"), AssistantID: asstID, Name: name, Description: strings.TrimSpace(in.Description),
		AppliesTo: in.AppliesTo, ContentMD: in.ContentMD, Version: 1, CreatedAt: nowRFC(), UpdatedAt: nowRFC(),
	}
	_, err := s.DB.Exec(`INSERT INTO skills(id,assistant_id,owner,name,description,applies_to,content_md,version,created_at,updated_at) VALUES(?,?,?,?,?,?,?,1,?,?)`,
		k.ID, k.AssistantID, s.actorUsername(), k.Name, k.Description, k.AppliesTo, k.ContentMD, k.CreatedAt, k.UpdatedAt)
	if err != nil {
		return k, err
	}
	s.audit("skill.create", "skill", k.ID, map[string]any{"version": 1})
	return k, nil
}

func (s *Service) NewSkillVersion(id string, in SkillInput) (model.Skill, error) {
	if isBuiltinSkillID(id) {
		return model.Skill{}, errf(http.StatusForbidden, "SKILL_BUILTIN_READONLY", "内置 Skill 只读，无法修改；可复制内容后新建自定义 Skill")
	}
	var k model.Skill
	owner := s.actorUsername()
	err := s.DB.QueryRow(`SELECT id,assistant_id,name,description,applies_to,content_md,version,created_at,updated_at FROM skills WHERE id=? AND owner=?`, id, owner).
		Scan(&k.ID, &k.AssistantID, &k.Name, &k.Description, &k.AppliesTo, &k.ContentMD, &k.Version, &k.CreatedAt, &k.UpdatedAt)
	if err == sql.ErrNoRows {
		return k, errf(http.StatusNotFound, "SKILL_NOT_FOUND", "Skill 不存在")
	}
	if err != nil {
		return k, err
	}
	if in.Version != nil && *in.Version != k.Version {
		return k, errf(http.StatusConflict, "VERSION_CONFLICT", "Skill 已被其他人修改,请刷新后重试")
	}
	if len(in.ContentMD) > 32*1024 {
		return k, errf(http.StatusBadRequest, "SKILL_TOO_LARGE", "Skill 内容不能超过 32KB")
	}
	if strings.TrimSpace(in.Name) != "" && len(strings.TrimSpace(in.Name)) <= 80 {
		k.Name = strings.TrimSpace(in.Name)
	}
	if in.Description != "" {
		k.Description = strings.TrimSpace(in.Description)
	}
	if validApplies[in.AppliesTo] {
		k.AppliesTo = in.AppliesTo
	}
	if in.ContentMD != "" {
		k.ContentMD = in.ContentMD
	}
	k.Version++
	k.UpdatedAt = nowRFC()
	_, err = s.DB.Exec(`UPDATE skills SET name=?,description=?,applies_to=?,content_md=?,version=?,updated_at=? WHERE id=? AND owner=?`,
		k.Name, k.Description, k.AppliesTo, k.ContentMD, k.Version, k.UpdatedAt, k.ID, owner)
	if err != nil {
		return k, err
	}
	s.audit("skill.version", "skill", k.ID, map[string]any{"version": k.Version})
	return k, nil
}

// ---------- notifications ----------
func (s *Service) ListNotifications(unreadOnly bool, limit int) ([]model.Notification, int, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	q := `SELECT id,kind,text,route,read,created_at FROM notifications`
	if unreadOnly {
		q += ` WHERE read=0`
	}
	q += ` ORDER BY rowid DESC LIMIT ?`
	rows, err := s.DB.Query(q, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []model.Notification
	for rows.Next() {
		var n model.Notification
		var read int
		if err := rows.Scan(&n.ID, &n.Kind, &n.Text, &n.Route, &read, &n.CreatedAt); err == nil {
			n.Read = i2b(read)
			out = append(out, n)
		}
	}
	if out == nil {
		out = []model.Notification{}
	}
	var unread int
	_ = s.DB.QueryRow(`SELECT count(*) FROM notifications WHERE read=0`).Scan(&unread)
	return out, unread, nil
}

func (s *Service) ListNotificationsPage(unreadOnly bool, page, pageSize int) (NotificationListResult, error) {
	where := ""
	if unreadOnly {
		where = ` WHERE read=0`
	}
	var total int
	if err := s.DB.QueryRow(`SELECT count(*) FROM notifications` + where).Scan(&total); err != nil {
		return NotificationListResult{}, err
	}
	page, pageSize, pages := normalizePagination(page, pageSize, listDefaultPageSize, listMaxPageSize, total)
	res := NotificationListResult{
		Items: []model.Notification{}, Total: total, Page: page, PageSize: pageSize, TotalPages: pages,
	}
	if err := s.DB.QueryRow(`SELECT count(*) FROM notifications WHERE read=0`).Scan(&res.UnreadCount); err != nil {
		return NotificationListResult{}, err
	}
	if total == 0 {
		return res, nil
	}
	rows, err := s.DB.Query(`SELECT id,kind,text,route,read,created_at FROM notifications`+where+` ORDER BY rowid DESC LIMIT ? OFFSET ?`, pageSize, (page-1)*pageSize)
	if err != nil {
		return NotificationListResult{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var n model.Notification
		var read int
		if err := rows.Scan(&n.ID, &n.Kind, &n.Text, &n.Route, &read, &n.CreatedAt); err == nil {
			n.Read = i2b(read)
			res.Items = append(res.Items, n)
		}
	}
	return res, rows.Err()
}

func (s *Service) MarkNotificationRead(id string) (model.Notification, error) {
	var n model.Notification
	var read int
	err := s.DB.QueryRow(`SELECT id,kind,text,route,read,created_at FROM notifications WHERE id=?`, id).
		Scan(&n.ID, &n.Kind, &n.Text, &n.Route, &read, &n.CreatedAt)
	if err == sql.ErrNoRows {
		return n, errf(http.StatusNotFound, "NOTIFICATION_NOT_FOUND", "通知不存在")
	}
	if err != nil {
		return n, err
	}
	_, _ = s.DB.Exec(`UPDATE notifications SET read=1 WHERE id=?`, id)
	n.Read = true
	s.Hub.Publish("notification.updated", map[string]any{"notification_id": n.ID})
	return n, nil
}

func (s *Service) MarkAllNotificationsRead() int {
	res, err := s.DB.Exec(`UPDATE notifications SET read=1 WHERE read=0`)
	if err != nil {
		return 0
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		s.Hub.Publish("notification.updated", map[string]any{"all": true})
	}
	return int(n)
}

// ---------- SSH keys ----------
var sshKeyRe = regexp.MustCompile(`^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521))\s+[A-Za-z0-9+/=]+`)

func (s *Service) ListSSHKeys() ([]model.SSHKey, map[string]string, error) {
	c, err := s.giteaClientForUser(s.actorUsername(), "")
	if err != nil {
		return nil, nil, err
	}
	keys, err := c.listSSHKeys()
	if err != nil {
		return nil, nil, giteaToAPIError(err)
	}
	out := make([]model.SSHKey, 0, len(keys))
	for _, k := range keys {
		out = append(out, model.SSHKey{
			ID: fmt.Sprintf("key-%d", k.ID), Title: k.Title, PublicKey: k.Key,
			Fingerprint: k.Fingerprint, GiteaKeyID: int(k.ID), CreatedAt: k.CreatedAt,
		})
	}
	clone := map[string]string{"clone_example": ""}
	var sshURL string
	if err := s.DB.QueryRow(`SELECT ssh_url FROM repositories ORDER BY rowid LIMIT 1`).Scan(&sshURL); err == nil && sshURL != "" {
		clone["clone_example"] = sshURL
	}
	return out, clone, nil
}

func (s *Service) ListSSHKeysPage(page, pageSize int) (SSHKeyListResult, error) {
	keys, clone, err := s.ListSSHKeys()
	if err != nil {
		return SSHKeyListResult{}, err
	}
	total := len(keys)
	page, pageSize, pages := normalizePagination(page, pageSize, listDefaultPageSize, listMaxPageSize, total)
	res := SSHKeyListResult{
		Items: []model.SSHKey{}, CloneExample: clone["clone_example"],
		Total: total, Page: page, PageSize: pageSize, TotalPages: pages,
	}
	if total == 0 {
		return res, nil
	}
	start := (page - 1) * pageSize
	end := start + pageSize
	if end > total {
		end = total
	}
	res.Items = append(res.Items, keys[start:end]...)
	return res, nil
}

func (s *Service) AddSSHKey(title, publicKey string) (model.SSHKey, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		title = "my-key"
	}
	if len(title) > 64 {
		return model.SSHKey{}, errf(http.StatusBadRequest, "INVALID_TITLE", "标题不能超过 64 字符")
	}
	publicKey = strings.TrimSpace(publicKey)
	if len(publicKey) == 0 || len(publicKey) > 8192 {
		return model.SSHKey{}, errf(http.StatusBadRequest, "INVALID_PUBLIC_KEY", "请输入合法的 OpenSSH 公钥")
	}
	if strings.Contains(strings.ToUpper(publicKey), "PRIVATE KEY") {
		return model.SSHKey{}, errf(http.StatusBadRequest, "PRIVATE_KEY_REJECTED", "只接受公钥文本,请勿粘贴私钥")
	}
	if !sshKeyRe.MatchString(publicKey) {
		return model.SSHKey{}, errf(http.StatusBadRequest, "INVALID_PUBLIC_KEY", "请输入合法的 OpenSSH 公钥(ssh-ed25519 / ssh-rsa / ecdsa-sha2-nistp256...)")
	}
	c, err := s.giteaClientForUser(s.actorUsername(), "")
	if err != nil {
		return model.SSHKey{}, err
	}
	key, err := c.addSSHKey(title, publicKey)
	if err != nil {
		return model.SSHKey{}, giteaToAPIError(err)
	}
	k := model.SSHKey{
		ID: fmt.Sprintf("key-%d", key.ID), Title: key.Title, PublicKey: key.Key,
		Fingerprint: key.Fingerprint, GiteaKeyID: int(key.ID), CreatedAt: key.CreatedAt,
	}
	s.audit("ssh_key.add", "ssh_key", k.ID, map[string]any{"title": title, "gitea_key_id": key.ID})
	return k, nil
}

func (s *Service) DeleteSSHKey(id string) error {
	keyID, err := strconv.ParseInt(strings.TrimPrefix(id, "key-"), 10, 64)
	if err != nil || keyID <= 0 {
		return errf(http.StatusBadRequest, "INVALID_KEY_ID", "SSH 公钥 ID 无效")
	}
	c, err := s.giteaClientForUser(s.actorUsername(), "")
	if err != nil {
		return err
	}
	if err := c.deleteSSHKey(keyID); err != nil {
		return giteaToAPIError(err)
	}
	s.audit("ssh_key.delete", "ssh_key", id, nil)
	return nil
}

// ---------- host status ----------
func (s *Service) hostCapacityFor(cpuCores, memGB int) model.HostCapacity {
	c := s.Config
	if cpuCores <= 0 {
		cpuCores = c.HostCPUCores
	}
	if memGB <= 0 {
		memGB = c.HostMemGB
	}
	byCPU := float64(cpuCores-c.CPUReserve) / c.CPUQuota
	byMem := float64(memGB-c.MemReserveGB) / float64(c.MemPerSandboxGB)
	physical := int(math.Floor(math.Min(byCPU, byMem)))
	if physical < 1 {
		physical = 1
	}
	return model.HostCapacity{
		CPUCores: cpuCores, MemGB: memGB, CPUReserve: c.CPUReserve, MemReserveGB: c.MemReserveGB,
		CPUQuota: c.CPUQuota, MemPerSandboxGB: c.MemPerSandboxGB, Overcommit: c.Overcommit,
		PhysicalSlots: physical, MaxConcurrent: physical * c.Overcommit,
		PerUserLimit: c.PerUserLimit, ProviderMaxConcurrent: c.ProviderMaxConcurrency,
	}
}

func (s *Service) hostCapacity() model.HostCapacity {
	return s.hostCapacityFor(s.Config.HostCPUCores, s.Config.HostMemGB)
}

func (s *Service) HostStatus() model.HostStatus {
	now := time.Now().UTC()
	nowS := now.Format(time.RFC3339)
	statCtx, statCancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	stats, statErr := s.Sandbox.Stats(statCtx)
	info := s.Sandbox.Info(statCtx)
	statCancel()
	cap := s.hostCapacity()
	if statErr == nil && stats.CPUCores > 0 && stats.MemGB > 0 {
		cap = s.hostCapacityFor(stats.CPUCores, int(math.Round(stats.MemGB)))
	}
	var sandboxRunning, runningTotal, queued, slotsLeased int
	var oldestQueued string
	_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE status='running' AND needs_sandbox=1`).Scan(&sandboxRunning)
	_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE status='running'`).Scan(&runningTotal)
	_ = s.DB.QueryRow(`SELECT count(*) FROM sandbox_slot s JOIN agent_runs r ON r.id=s.run_id WHERE r.status='running'`).Scan(&slotsLeased)
	if slotsLeased > sandboxRunning {
		slotsLeased = sandboxRunning
	}
	rows, err := s.DB.Query(`SELECT created_at FROM agent_runs WHERE status='queued'`)
	var waitSec int
	if err == nil {
		for rows.Next() {
			var c string
			if rows.Scan(&c) == nil {
				queued++
				if oldestQueued == "" || c < oldestQueued {
					oldestQueued = c
				}
			}
		}
		rows.Close()
	}
	if oldestQueued != "" {
		if t := parseRFC(oldestQueued); !t.IsZero() {
			waitSec = int(now.Sub(t).Seconds())
			if waitSec < 0 {
				waitSec = 0
			}
		}
	}
	hb := s.lastHeartbeat()
	hbAge := int(now.Sub(hb).Seconds())
	if hbAge < 0 {
		hbAge = 0
	}
	diskUsed := 12.6 + float64(sandboxRunning)*1.8
	diskTotal := s.Config.WorkspaceDiskGB
	if statErr == nil {
		diskUsed = stats.DiskUsedGB
		diskTotal = stats.DiskTotalGB
	}
	sbInfo := model.SandboxInfo{Image: s.Config.SandboxImage, Digest: s.Config.SandboxDigest}
	if info.Mode != "" {
		sbInfo.Mode = info.Mode
		sbInfo.RuntimeVersion = info.Version
		sbInfo.FallbackReason = info.FallbackReason
		if info.Image != "" {
			sbInfo.Image = info.Image
		}
		if info.Digest != "" {
			sbInfo.Digest = info.Digest
		}
	}
	runtimeMode := s.Sandbox.Mode()
	online := hbAge < 45
	return model.HostStatus{
		ServerTime: nowS, HostID: s.Config.HostID, Name: s.Config.HostName, Online: online,
		HeartbeatAt: hb.Format(time.RFC3339), HeartbeatAgeSeconds: hbAge,
		Capacity: cap,
		Usage: model.HostUsage{
			SlotsUsed: slotsLeased, SandboxRunning: sandboxRunning, ProviderInflight: runningTotal,
			Queued: queued, OldestQueueWaitSeconds: waitSec,
			WorkspaceDiskUsedGB: math.Round(diskUsed*100) / 100, WorkspaceDiskTotalGB: math.Round(diskTotal*100) / 100,
			WorkspaceDiskMeasuredAt: nowS,
		},
		Providers: []model.ProviderUsage{{
			ID: s.Config.ProviderID, Name: s.Config.ProviderName, Inflight: runningTotal, MaxConcurrency: s.Config.ProviderMaxConcurrency,
		}},
		Workers: []model.WorkerInfo{{
			ID: s.Config.WorkerID, Version: "1.0.0-" + runtimeMode, Online: online,
			LastHeartbeatAt: hb.Format(time.RFC3339), HeartbeatAgeSeconds: hbAge,
		}},
		Sandbox:    sbInfo,
		MeasuredAt: nowS,
	}
}

// helper used in handlers for unknown entity errors
func (s *Service) EnsureRequirement(id string) (model.RequirementListItem, error) {
	var r model.RequirementListItem
	var authorID, authorName string
	err := s.DB.QueryRow(`SELECT id,title,author_id,author_name,status,created_at FROM requirements WHERE id=?`, id).
		Scan(&r.ID, &r.Title, &authorID, &authorName, &r.Status, &r.CreatedAt)
	_ = authorID
	_ = authorName
	if err == sql.ErrNoRows {
		return r, errf(http.StatusNotFound, "REQUIREMENT_NOT_FOUND", "需求不存在")
	}
	return r, err
}
