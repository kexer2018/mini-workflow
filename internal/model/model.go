// Package model holds shared API/domain types for Mini Workflow.
package model

// ---------- constants ----------
const (
	RoleAdmin  = "admin"
	RoleMember = "member"

	TaskDraft      = "draft"
	TaskOpen       = "open"
	TaskInProgress = "in_progress"
	TaskInReview   = "in_review"
	TaskDone       = "done"
	TaskClosed     = "closed"

	RunQueued    = "queued"
	RunRunning   = "running"
	RunSucceeded = "succeeded"
	RunFailed    = "failed"
	RunCancelled = "cancelled"

	RunKindDecompose = "decompose"
	RunKindImplement = "implement"
	RunKindReview    = "review"
	RunKindDiagnose  = "diagnose"
	RunKindRepoIndex = "repo_index"

	RunModeNormal     = "normal"
	RunModeContinuePR = "continue_pr"
	RunModeFixFinding = "fix_findings"

	PRStateOpen   = "open"
	PRStateClosed = "closed"
	PRStateMerged = "merged"

	IssueCreating = "creating"
	IssueOpen     = "open"
	IssueClosed   = "closed"
	IssueFailed   = "failed"

	FindingOpen      = "open"
	FindingFixing    = "fixing"
	FindingAccepted  = "accepted"
	FindingResolved  = "resolved"
	FindingDismissed = "dismissed"

	ReviewApproved         = "approved"
	ReviewChangesRequested = "changes_requested"
	ReviewPartial          = "partial"
	ReviewInvalid          = "invalid"
)

// ---------- user / shell ----------
type User struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	Type        string `json:"type"`
	AuthMethod  string `json:"auth_method"`
	GiteaURL    string `json:"gitea_url,omitempty"`
}

type Counts struct {
	OpenPRCount         int `json:"open_pr_count"`
	ActiveRunCount      int `json:"active_run_count"`
	QueuedRunCount      int `json:"queued_run_count"`
	UnreadNotifications int `json:"unread_notifications"`
	Requirements        int `json:"requirements_count,omitempty"`
}

type Summary struct {
	Me User `json:"me"`
	Counts
	ProviderMode string `json:"provider_mode"`
	ServerTime   string `json:"server_time"`
	CSRFToken    string `json:"csrf_token"`
}

// ---------- requirements / attachments / tasks / bindings ----------
type AuthorRef struct {
	ID       string `json:"id,omitempty"`
	Name     string `json:"name"`
	Username string `json:"username,omitempty"`
}

type Attachment struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Filename    string `json:"filename"`
	SizeBytes   int64  `json:"size_bytes"`
	MimeType    string `json:"mime_type"`
	ParseStatus string `json:"parse_status"`
	ParseError  string `json:"parse_error,omitempty"`
	ParsedAt    string `json:"parsed_at,omitempty"`
	CreatedAt   string `json:"created_at"`
	HasContent  bool   `json:"has_content"`
}

type TaskSuggestion struct {
	RepoID   string  `json:"repo_id"`
	RepoName string  `json:"repo_name"`
	Score    float64 `json:"score"`
	Reason   string  `json:"reason"`
}

type BindingDetail struct {
	ID             string `json:"id"`
	TaskID         string `json:"task_id,omitempty"`
	RepositoryID   string `json:"repository_id"`
	RepositoryName string `json:"repository_name"`
	FullName       string `json:"full_name"`
	IssueNumber    int    `json:"issue_number,omitempty"`
	IssueState     string `json:"issue_state"`
	IssueSyncError string `json:"issue_sync_error,omitempty"`
	OpenPRID       string `json:"open_pr_id,omitempty"`
	OpenPRNumber   int    `json:"open_pr_number,omitempty"`
	ActiveRunID    string `json:"active_run_id,omitempty"`
	CreatedAt      string `json:"created_at"`
}

type TaskProgress struct {
	DevStarted  bool `json:"dev_started"`
	PRSubmitted bool `json:"pr_submitted"`
	Done        bool `json:"done"`
}

type Task struct {
	ID                      string          `json:"id"`
	RequirementID           string          `json:"requirement_id"`
	RequirementTitle        string          `json:"requirement_title,omitempty"`
	Title                   string          `json:"title"`
	Summary                 string          `json:"summary"`
	BodyMD                  string          `json:"body_md,omitempty"`
	Status                  string          `json:"status"`
	RequirementStage        string          `json:"requirement_stage"`
	Source                  string          `json:"source"`
	HumanEdited             bool            `json:"human_edited"`
	TestTimeoutSec          int             `json:"test_timeout_sec"`
	SuggestedTestTimeoutSec int             `json:"suggested_test_timeout_sec,omitempty"`
	TestTimeoutSource       string          `json:"test_timeout_source,omitempty"`
	TestTimeoutReason       string          `json:"test_timeout_reason,omitempty"`
	EditedBy                string          `json:"edited_by,omitempty"`
	EditedAt                string          `json:"edited_at,omitempty"`
	Suggestion              *TaskSuggestion `json:"suggestion"`
	Bindings                []BindingDetail `json:"bindings"`
	Progress                TaskProgress    `json:"progress"`
	CreatedAt               string          `json:"created_at"`
	UpdatedAt               string          `json:"updated_at,omitempty"`
}

type TaskCompact struct {
	ID               string `json:"id"`
	Title            string `json:"title"`
	RequirementID    string `json:"requirement_id"`
	RequirementTitle string `json:"requirement_title"`
	Status           string `json:"status"`
}

type RequirementCounts struct {
	Tasks    int `json:"tasks"`
	PRs      int `json:"prs"`
	Comments int `json:"comments"`
}

type RequirementProgress struct {
	Total       int            `json:"total"`
	SubmittedPR int            `json:"submitted_pr"`
	Done        int            `json:"done"`
	Counts      map[string]int `json:"counts"`
	Percent     int            `json:"percent"`
}

type RequirementListItem struct {
	ID            string              `json:"id"`
	Title         string              `json:"title"`
	BodyMD        string              `json:"body_md,omitempty"`
	Excerpt       string              `json:"excerpt"`
	Status        string              `json:"status"`
	DisplayStatus string              `json:"display_status"`
	Author        AuthorRef           `json:"author"`
	CreatedAt     string              `json:"created_at"`
	Counts        RequirementCounts   `json:"counts"`
	Progress      RequirementProgress `json:"progress"`
}

type RequirementDetail struct {
	Requirement RequirementListItem `json:"requirement"`
	Attachments []Attachment        `json:"attachments"`
	Progress    RequirementProgress `json:"progress"`
	Tasks       []Task              `json:"tasks"`
	CanEdit     bool                `json:"can_edit"`
}

// ---------- comments ----------
type ReplySnapshot struct {
	ID         string `json:"id"`
	AuthorName string `json:"author_name"`
	Excerpt    string `json:"excerpt"`
	CreatedAt  string `json:"created_at"`
}

type ReplyRef struct {
	ID         string `json:"id"`
	AuthorName string `json:"author_name"`
	AuthorType string `json:"author_type"`
}

type CommentAuthor struct {
	Type     string `json:"type"` // human | assistant | system
	Key      string `json:"key,omitempty"`
	Username string `json:"username,omitempty"`
	Name     string `json:"name"`
	Bot      string `json:"bot,omitempty"`
	IsBot    bool   `json:"is_bot"`
}

type RunSummaryLite struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	Status        string `json:"status"`
	Phase         string `json:"phase"`
	StepIndex     int    `json:"step_index"`
	StepTotal     int    `json:"step_total"`
	LatestStep    string `json:"latest_step,omitempty"`
	WaitReason    string `json:"wait_reason,omitempty"`
	QueuePosition int    `json:"queue_position,omitempty"`
	Error         string `json:"error,omitempty"`
}

type Comment struct {
	ID         string          `json:"id"`
	ScopeType  string          `json:"scope_type"`
	ScopeID    string          `json:"scope_id"`
	Author     CommentAuthor   `json:"author"`
	State      string          `json:"state,omitempty"`
	RunID      string          `json:"run_id,omitempty"`
	ReplyToID  string          `json:"reply_to_id,omitempty"`
	ReplyTo    *ReplySnapshot  `json:"reply_to,omitempty"`
	Replies    []ReplyRef      `json:"replies,omitempty"`
	Payload    map[string]any  `json:"payload"`
	RunSummary *RunSummaryLite `json:"run_summary,omitempty"`
	CreatedAt  string          `json:"created_at"`
	UpdatedAt  string          `json:"updated_at,omitempty"`
}

// ---------- runs ----------
type RunAssistant struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	Bot  string `json:"bot,omitempty"`
}

type RunSubject struct {
	Type             string `json:"type"` // requirement | task | pull_request
	ID               string `json:"id"`
	Title            string `json:"title"`
	RequirementID    string `json:"requirement_id,omitempty"`
	RequirementTitle string `json:"requirement_title,omitempty"`
	PRID             string `json:"pr_id,omitempty"`
	Href             string `json:"href,omitempty"`
}

type RunStep struct {
	Seq        int    `json:"seq"`
	Type       string `json:"type,omitempty"` // step | tool | test
	Label      string `json:"label"`
	State      string `json:"state"` // done | active | pending | failed
	Detail     string `json:"detail,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
}

type Run struct {
	ID                   string         `json:"id"`
	Kind                 string         `json:"kind"`
	Mode                 string         `json:"mode"`
	Assistant            RunAssistant   `json:"assistant"`
	Requester            string         `json:"requester"`
	Status               string         `json:"status"`
	Phase                string         `json:"phase"`
	NeedsSandbox         bool           `json:"needs_sandbox"`
	WorkerID             string         `json:"worker_id,omitempty"`
	StepIndex            int            `json:"step_index"`
	StepTotal            int            `json:"step_total"`
	LatestStep           string         `json:"latest_step,omitempty"`
	CreatedAt            string         `json:"created_at"`
	QueuedAt             string         `json:"queued_at,omitempty"`
	StartedAt            string         `json:"started_at,omitempty"`
	EndedAt              string         `json:"ended_at,omitempty"`
	HeartbeatAt          string         `json:"heartbeat_at,omitempty"`
	DurationMs           int64          `json:"duration_ms,omitempty"`
	Error                string         `json:"error,omitempty"`
	Retryable            bool           `json:"retryable,omitempty"`
	FailedPhase          string         `json:"failed_phase,omitempty"`
	TriggerCommentID     string         `json:"trigger_comment_id,omitempty"`
	PlaceholderCommentID string         `json:"placeholder_comment_id,omitempty"`
	CommentID            string         `json:"comment_id,omitempty"`
	RequirementID        string         `json:"requirement_id,omitempty"`
	TaskID               string         `json:"task_id,omitempty"`
	RepositoryID         string         `json:"repository_id,omitempty"`
	RepositoryName       string         `json:"repository_name,omitempty"`
	PullRequestID        string         `json:"pull_request_id,omitempty"`
	Subject              RunSubject     `json:"subject"`
	WaitReason           string         `json:"wait_reason,omitempty"`
	QueuePosition        int            `json:"queue_position,omitempty"`
	CanCancel            bool           `json:"can_cancel"`
	FindingIDs           []string       `json:"finding_ids,omitempty"`
	Steps                []RunStep      `json:"steps,omitempty"`
	TestTimeoutSec       int            `json:"test_timeout_sec,omitempty"`
	TestTimeoutSource    string         `json:"test_timeout_source,omitempty"`
	TestCommand          string         `json:"test_command,omitempty"`
	LogsExpired          bool           `json:"logs_expired,omitempty"`
	LogsTruncated        bool           `json:"logs_truncated,omitempty"`
	LogsOmitted          int            `json:"logs_omitted,omitempty"`
	Meta                 map[string]any `json:"-"`
}

type PageMeta struct {
	Page       int `json:"page"`
	PageSize   int `json:"page_size"`
	Total      int `json:"total"`
	TotalPages int `json:"total_pages"`
}

type RunBoard struct {
	ServerTime   string        `json:"server_time"`
	Queued       []Run         `json:"queued"`
	Running      []Run         `json:"running"`
	Terminal     []Run         `json:"terminal"`
	QueuedPage   PageMeta      `json:"queued_page"`
	RunningPage  PageMeta      `json:"running_page"`
	TerminalPage PageMeta      `json:"terminal_page"`
	Stats        RunBoardStats `json:"stats"`
}

type RunBoardStats struct {
	Completed24h        int      `json:"completed_24h"`
	Failed24h           int      `json:"failed_24h"`
	AvgQueueWaitSeconds float64  `json:"avg_queue_wait_seconds"`
	HourlyCompleted     []int    `json:"hourly_completed"`
	HourlyLabels        []string `json:"hourly_labels"`
}

type HostCapacity struct {
	CPUCores              int     `json:"cpu_cores"`
	MemGB                 int     `json:"mem_gb"`
	CPUReserve            int     `json:"cpu_reserve"`
	MemReserveGB          int     `json:"mem_reserve_gb"`
	CPUQuota              float64 `json:"cpu_quota"`
	MemPerSandboxGB       int     `json:"mem_per_sandbox_gb"`
	Overcommit            int     `json:"overcommit"`
	PhysicalSlots         int     `json:"physical_slots"`
	MaxConcurrent         int     `json:"max_concurrent"`
	PerUserLimit          int     `json:"per_user_limit"`
	ProviderMaxConcurrent int     `json:"provider_max_concurrency"`
}

type HostUsage struct {
	SlotsUsed               int     `json:"slots_used"`
	SandboxRunning          int     `json:"sandbox_running"`
	ProviderInflight        int     `json:"provider_inflight"`
	Queued                  int     `json:"queued"`
	OldestQueueWaitSeconds  int     `json:"oldest_queue_wait_seconds"`
	WorkspaceDiskUsedGB     float64 `json:"workspace_disk_used_gb"`
	WorkspaceDiskTotalGB    float64 `json:"workspace_disk_total_gb"`
	WorkspaceDiskMeasuredAt string  `json:"workspace_disk_measured_at"`
}

type ProviderUsage struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Inflight       int    `json:"inflight"`
	MaxConcurrency int    `json:"max_concurrency"`
}

type WorkerInfo struct {
	ID                  string `json:"id"`
	Version             string `json:"version"`
	Online              bool   `json:"online"`
	LastHeartbeatAt     string `json:"last_heartbeat_at"`
	HeartbeatAgeSeconds int    `json:"heartbeat_age_seconds"`
}

type SandboxInfo struct {
	Image          string `json:"image"`
	Digest         string `json:"digest"`
	Mode           string `json:"mode,omitempty"`
	RuntimeVersion string `json:"runtime_version,omitempty"`
	FallbackReason string `json:"fallback_reason,omitempty"`
}

type HostStatus struct {
	ServerTime          string          `json:"server_time"`
	HostID              string          `json:"host_id"`
	Name                string          `json:"name"`
	Online              bool            `json:"online"`
	HeartbeatAt         string          `json:"heartbeat_at"`
	HeartbeatAgeSeconds int             `json:"heartbeat_age_seconds"`
	Capacity            HostCapacity    `json:"capacity"`
	Usage               HostUsage       `json:"usage"`
	Providers           []ProviderUsage `json:"providers"`
	Workers             []WorkerInfo    `json:"workers"`
	Sandbox             SandboxInfo     `json:"sandbox"`
	MeasuredAt          string          `json:"measured_at"`
}

// ---------- repos / PR / review / findings / checks ----------
type Repository struct {
	ID                  string      `json:"id"`
	Name                string      `json:"name"`
	FullName            string      `json:"full_name"`
	Lang                string      `json:"lang"`
	Description         string      `json:"description"`
	Tags                []string    `json:"tags,omitempty"`
	ReadmeSummary       string      `json:"readme_summary,omitempty"`
	TopFiles            []string    `json:"top_files,omitempty"`
	BoundBranches       []string    `json:"bound_branches,omitempty"`
	DefaultBranch       string      `json:"default_branch"`
	RequiredChecks      []string    `json:"required_checks"`
	ProtectedPaths      []string    `json:"protected_paths"`
	AllowPartialReview  bool        `json:"allow_partial_review"`
	ProtectedAckMinRole string      `json:"protected_ack_min_role"`
	Branches            []string    `json:"branches,omitempty"`
	SSHURL              string      `json:"ssh_url"`
	CloneURL            string      `json:"clone_url,omitempty"`
	GiteaURL            string      `json:"gitea_url,omitempty"`
	CloneCommand        string      `json:"clone_command,omitempty"`
	PRs                 []PRListRef `json:"prs,omitempty"`
	IssueCount          int         `json:"issue_count"`
	PRCount             int         `json:"pr_count"`
	CreatedAt           string      `json:"created_at,omitempty"`
	UpdatedAt           string      `json:"updated_at,omitempty"`
}

type PRListRef struct {
	ID     string `json:"id"`
	Number int    `json:"number"`
	Title  string `json:"title"`
	State  string `json:"state"`
}

type DiffLine struct {
	T string `json:"t"`
	O *int   `json:"o"`
	N *int   `json:"n"`
	X string `json:"x"`
}

type DiffFile struct {
	Path      string     `json:"path"`
	Status    string     `json:"status"`
	Additions int        `json:"additions"`
	Deletions int        `json:"deletions"`
	Binary    bool       `json:"binary"`
	Lines     []DiffLine `json:"lines"`
}

type Diff struct {
	PRID      string     `json:"pr_id"`
	HeadSHA   string     `json:"head_sha"`
	BaseSHA   string     `json:"base_sha"`
	Truncated bool       `json:"truncated"`
	Files     []DiffFile `json:"files"`
}

type Check struct {
	ID         string `json:"id"`
	PRID       string `json:"pr_id,omitempty"`
	Name       string `json:"name"`
	HeadSHA    string `json:"head_sha"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	RunVersion int    `json:"run_version"`
	URL        string `json:"url,omitempty"`
}

type ChecksBlock struct {
	Required []string `json:"required"`
	Items    []Check  `json:"items"`
}

type Finding struct {
	ID             string `json:"id"`
	PRID           string `json:"pr_id"`
	ReviewResultID string `json:"review_result_id"`
	Severity       string `json:"severity"`
	File           string `json:"file"`
	LineStart      int    `json:"line_start"`
	LineEnd        int    `json:"line_end,omitempty"`
	BodyMD         string `json:"body_md"`
	Suggestion     string `json:"suggestion,omitempty"`
	Status         string `json:"status"`
	ResolvedBy     string `json:"resolved_by,omitempty"`
	ResolvedAt     string `json:"resolved_at,omitempty"`
	ResolutionNote string `json:"resolution_note,omitempty"`
	FixRunID       string `json:"fix_run_id,omitempty"`
	FixedCommitSHA string `json:"fixed_commit_sha,omitempty"`
	AcceptedBy     string `json:"accepted_by,omitempty"`
	AcceptedAt     string `json:"accepted_at,omitempty"`
	CreatedAt      string `json:"created_at"`
}

type ReviewBrief struct {
	Verdict string `json:"verdict"`
	HeadSHA string `json:"head_sha"`
	Stale   bool   `json:"stale"`
}

type ReviewDetail struct {
	ID                 string         `json:"id"`
	PRID               string         `json:"pr_id"`
	RunID              string         `json:"run_id"`
	HeadSHA            string         `json:"head_sha"`
	Verdict            string         `json:"verdict"`
	Chunked            bool           `json:"chunked"`
	SkippedFiles       []string       `json:"skipped_files"`
	SummaryMD          string         `json:"summary_md"`
	Counts             map[string]int `json:"counts"`
	OpenBlockers       int            `json:"open_blockers"`
	FirstOpenBlockerID string         `json:"first_open_blocker_id,omitempty"`
	Stale              bool           `json:"stale"`
	CreatedAt          string         `json:"created_at"`
	Findings           []Finding      `json:"findings"`
}

type GateRow struct {
	Key       string `json:"key"`
	State     string `json:"state"` // ok | bad | pending
	Label     string `json:"label"`
	Detail    string `json:"detail"`
	FindingID string `json:"finding_id,omitempty"`
}

type Gate struct {
	Allowed       bool      `json:"allowed"`
	Rows          []GateRow `json:"rows"`
	Reasons       []string  `json:"reasons"`
	NeedsAck      bool      `json:"needs_ack"`
	AckAuthorized bool      `json:"ack_authorized"`
	EvaluatedAt   string    `json:"evaluated_at"`
	Source        string    `json:"source"`
}

type PRRepositoryRef struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	FullName string `json:"full_name"`
}

type PRAuthor struct {
	Name  string `json:"name"`
	IsBot bool   `json:"is_bot"`
}

type PRTaskRef struct {
	ID               string `json:"id"`
	Title            string `json:"title"`
	RequirementID    string `json:"requirement_id,omitempty"`
	RequirementTitle string `json:"requirement_title,omitempty"`
}

type PullRequest struct {
	ID             string          `json:"id"`
	Number         int             `json:"number"`
	RepositoryID   string          `json:"repository_id,omitempty"`
	Repository     PRRepositoryRef `json:"repository"`
	TaskID         string          `json:"task_id,omitempty"`
	Task           *PRTaskRef      `json:"task,omitempty"`
	Title          string          `json:"title"`
	BodyMD         string          `json:"body_md,omitempty"`
	HeadRef        string          `json:"head_ref"`
	BaseRef        string          `json:"base_ref"`
	HeadSHA        string          `json:"head_sha"`
	BaseSHA        string          `json:"base_sha"`
	State          string          `json:"state"`
	Mergeable      bool            `json:"mergeable"`
	BaseStale      bool            `json:"base_stale"`
	MergeCommitSHA string          `json:"merge_commit_sha,omitempty"`
	Source         string          `json:"source"`
	Author         PRAuthor        `json:"author"`
	ProtectedHits  []string        `json:"protected_hits"`
	MergedBy       string          `json:"merged_by,omitempty"`
	MergedAt       string          `json:"merged_at,omitempty"`
	CreatedAt      string          `json:"created_at"`
	UpdatedAt      string          `json:"updated_at,omitempty"`
	Review         *ReviewBrief    `json:"review,omitempty"`
	Checks         []Check         `json:"checks,omitempty"`
	ChecksBlock    *ChecksBlock    `json:"checks_block,omitempty"`
	LatestReview   *ReviewDetail   `json:"latest_review,omitempty"`
	Reviews        []ReviewDetail  `json:"reviews,omitempty"`
	Findings       []Finding       `json:"findings,omitempty"`
	Gate           *Gate           `json:"gate,omitempty"`
	Diff           *Diff           `json:"diff,omitempty"`
	Capabilities   *Capabilities   `json:"capabilities,omitempty"`
}

type Capabilities struct {
	Checks bool `json:"checks"`
	Rerun  bool `json:"rerun"`
	Logs   bool `json:"logs"`
}

// ---------- assistants / skills / notifications / ssh ----------
type Skill struct {
	ID          string `json:"id"`
	AssistantID string `json:"assistant_id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	AppliesTo   string `json:"applies_to"`
	ContentMD   string `json:"content_md"`
	Version     int    `json:"version"`
	Builtin     bool   `json:"builtin,omitempty"`
	CreatedAt   string `json:"created_at,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

type Assistant struct {
	ID             string               `json:"id"`
	Key            string               `json:"key"`
	Kind           string               `json:"kind"`
	Name           string               `json:"name"`
	Bot            string               `json:"bot"`
	Provider       string               `json:"provider"`
	Model          string               `json:"model"`
	BaseURL        string               `json:"base_url"`
	APIKey         string               `json:"api_key"`
	HasAPIKey      bool                 `json:"has_api_key"`
	SupportsVision bool                 `json:"supports_vision"`
	Enabled        bool                 `json:"enabled"`
	Prompt         string               `json:"prompt"`
	Tools          []string             `json:"tools"`
	MaxSteps       int                  `json:"max_steps"`
	Version        int                  `json:"version"`
	UpdatedAt      string               `json:"updated_at,omitempty"`
	Skills         []Skill              `json:"skills"`
	CallCount24h   int                  `json:"call_count_24h"`
	SuccessRate24h int                  `json:"success_rate_24h"`
	RecentRuns     []AssistantRecentRun `json:"recent_runs,omitempty"`
}

type AssistantRecentRun struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	Mode         string `json:"mode"`
	Status       string `json:"status"`
	SubjectTitle string `json:"subject_title,omitempty"`
	CreatedAt    string `json:"created_at"`
	EndedAt      string `json:"ended_at,omitempty"`
	DurationMs   int64  `json:"duration_ms,omitempty"`
	Error        string `json:"error,omitempty"`
}

type AssistantStats struct {
	Assistants  int `json:"assistants"`
	Providers   int `json:"providers"`
	Skills      int `json:"skills"`
	Calls24h    int `json:"calls_24h"`
	SuccessRate int `json:"success_rate"`
}

type ProviderInfo struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Models         []string `json:"models"`
	MaxConcurrency int      `json:"max_concurrency"`
}

type Notification struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Text      string `json:"text"`
	Route     string `json:"route,omitempty"`
	Read      bool   `json:"read"`
	CreatedAt string `json:"created_at"`
}

type SSHKey struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	PublicKey   string `json:"public_key"`
	Fingerprint string `json:"fingerprint"`
	GiteaKeyID  int    `json:"gitea_key_id"`
	CreatedAt   string `json:"created_at"`
}
