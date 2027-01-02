export type User = { id: string; username: string; display_name: string; role: string; type: string; auth_method: string; gitea_url?: string };

export type Summary = {
  me: User;
  open_pr_count: number;
  active_run_count: number;
  queued_run_count: number;
  unread_notifications: number;
  provider_mode: string;
  server_time: string;
  csrf_token: string;
};

export type AuthorRef = { id?: string; name: string; username?: string };
export type Attachment = {
  id: string; kind: string; filename: string; size_bytes: number; mime_type: string;
  parse_status: 'pending' | 'parsing' | 'ready' | 'failed' | 'skipped' | string;
  parse_error?: string; parsed_at?: string; created_at: string; has_content: boolean;
};
export type TaskSuggestion = { repo_id: string; repo_name: string; score: number; reason: string };
export type BindingDetail = {
  id: string; task_id?: string; repository_id: string; repository_name: string; full_name: string;
  issue_number?: number; issue_state: 'creating' | 'open' | 'closed' | 'failed' | string;
  issue_sync_error?: string; open_pr_id?: string; open_pr_number?: number; active_run_id?: string; created_at: string;
};
export type TaskProgress = { dev_started: boolean; pr_submitted: boolean; done: boolean };
export type Task = {
  id: string; requirement_id: string; requirement_title?: string; title: string; summary: string;
  body_md?: string; status: string; requirement_stage: string; source: string; human_edited: boolean;
  test_timeout_sec?: number; suggested_test_timeout_sec?: number; test_timeout_source?: string; test_timeout_reason?: string;
  edited_by?: string; edited_at?: string; suggestion: TaskSuggestion | null; bindings: BindingDetail[];
  progress: TaskProgress; created_at: string; updated_at?: string;
};
export type RequirementCounts = { tasks: number; prs: number; comments: number };
export type RequirementProgress = { total: number; submitted_pr: number; done: number; counts: Record<string, number>; percent: number };
export type RequirementListItem = {
  id: string; title: string; body_md?: string; excerpt: string; status: string; display_status: string; author: AuthorRef;
  created_at: string; counts: RequirementCounts; progress: RequirementProgress;
};
export type RequirementDetail = {
  requirement: RequirementListItem;
  attachments: Attachment[];
  repos: Repository[];
  progress: RequirementProgress;
  tasks: Task[];
  can_edit: boolean;
};
export type CommentAuthor = { type: string; key?: string; username?: string; name: string; bot?: string; is_bot: boolean };
export type ReplySnapshot = { id: string; author_name: string; excerpt: string; created_at: string };
export type ReplyRef = { id: string; author_name: string; author_type: string };
export type RunSummaryLite = {
  id: string; kind: string; status: string; phase: string; step_index: number; step_total: number;
  latest_step?: string; wait_reason?: string; queue_position?: number; error?: string;
};
export type CommentStep = { key?: string; label?: string; state?: string };
export type CommentPayload = {
  version?: number;
  type?: string;
  body?: string;
  summary?: string;
  state?: string;
  run_kind?: string;
  run_mode?: string;
  phase?: string;
  step_index?: number;
  step_total?: number;
  latest_step?: string;
  steps?: CommentStep[];
  tasks?: Record<string, unknown>[];
  verdict?: string;
  counts?: Record<string, number>;
  head_sha?: string;
  review_id?: string;
  review_run?: string;
  files_count?: number;
  chunked?: boolean;
  skipped_files?: string[];
  pr_id?: string;
  pr_number?: number;
  repo_name?: string;
  branch?: string;
  tests?: string;
  is_fix?: boolean;
  issue_number?: number | null;
  protected_hits?: string[];
  sandbox_mode?: string;
  sandbox_image?: string;
  fixed_findings?: number;
  check?: string;
  run_id?: string;
  run_number?: string;
  root_cause?: string;
  evidence?: string[];
  suggestions?: string[];
  feasibility?: string;
  analysis?: string;
  questions?: string[];
  [key: string]: unknown;
};
export type Comment = {
  id: string; scope_type: string; scope_id: string; author: CommentAuthor; state?: string;
  run_id?: string; reply_to_id?: string; reply_to?: ReplySnapshot; replies?: ReplyRef[]; payload: CommentPayload;
  run_summary?: RunSummaryLite; created_at: string; updated_at?: string;
};
export type RunAssistant = { key: string; name: string; bot?: string };
export type RunSubject = {
  type: string; id: string; title: string; requirement_id?: string; requirement_title?: string;
  pr_id?: string; href?: string;
};
export type RunStep = { seq: number; type?: string; label: string; state: string; detail?: string; duration_ms?: number };
export type Run = {
  id: string; kind: string; mode: string; assistant: RunAssistant; requester: string;
  status: string; phase: string; needs_sandbox: boolean; worker_id?: string;
  step_index: number; step_total: number; latest_step?: string;
  created_at: string; queued_at?: string; started_at?: string; ended_at?: string; heartbeat_at?: string;
  duration_ms?: number; error?: string; retryable?: boolean; failed_phase?: string;
  trigger_comment_id?: string; placeholder_comment_id?: string; comment_id?: string;
  requirement_id?: string; task_id?: string; repository_id?: string; repository_name?: string; pull_request_id?: string;
  subject: RunSubject; wait_reason?: string; queue_position?: number; can_cancel: boolean;
  finding_ids?: string[]; steps?: RunStep[];
  test_timeout_sec?: number; test_timeout_source?: string; test_command?: string;
  logs_expired?: boolean; logs_truncated?: boolean; logs_omitted?: number;
};
export type RunBoardStats = {
  completed_24h: number; failed_24h: number; avg_queue_wait_seconds: number;
  hourly_completed: number[]; hourly_labels: string[];
};
export type PageMeta = { page: number; page_size: number; total: number; total_pages: number };
export type RunBoard = {
  server_time: string; queued: Run[]; running: Run[]; terminal: Run[];
  queued_page?: PageMeta; running_page?: PageMeta; terminal_page?: PageMeta;
  stats?: RunBoardStats;
};
export type HostStatus = {
  server_time: string; host_id: string; name: string; online: boolean; heartbeat_at: string;
  heartbeat_age_seconds: number;
  capacity: {
    cpu_cores: number; mem_gb: number; cpu_reserve: number; mem_reserve_gb: number; cpu_quota: number;
    mem_per_sandbox_gb: number; overcommit: number; physical_slots: number; max_concurrent: number;
    per_user_limit: number; provider_max_concurrency: number;
  };
  usage: {
    slots_used: number; sandbox_running: number; provider_inflight: number; queued: number;
    oldest_queue_wait_seconds: number; workspace_disk_used_gb: number; workspace_disk_total_gb: number;
    workspace_disk_measured_at: string;
  };
  providers: { id: string; name: string; inflight: number; max_concurrency: number }[];
  workers: { id: string; version: string; online: boolean; last_heartbeat_at: string; heartbeat_age_seconds: number }[];
  sandbox: { image: string; digest: string; mode?: string; runtime_version?: string; fallback_reason?: string };
  measured_at: string;
};
export type PRListRef = { id: string; number: number; title: string; state: string };
export type Repository = {
  id: string; name: string; full_name: string; lang: string; description: string; default_branch: string;
  tags?: string[]; readme_summary?: string; top_files?: string[]; bound_branches?: string[];
  required_checks: string[]; protected_paths: string[]; allow_partial_review: boolean;
  protected_ack_min_role: string; branches?: string[]; ssh_url: string; clone_url?: string; clone_command?: string;
  prs?: PRListRef[]; issue_count: number; pr_count: number; created_at?: string; updated_at?: string;
};
export type DiffLine = { t: 'ctx' | 'add' | 'del' | string; o: number | null; n: number | null; x: string };
export type DiffFile = { path: string; status: string; additions: number; deletions: number; binary: boolean; lines: DiffLine[] };
export type Diff = { pr_id: string; head_sha: string; base_sha: string; truncated: boolean; files: DiffFile[] };
export type Check = { id: string; pr_id?: string; name: string; head_sha: string; status: string; conclusion: string; run_version: number };
export type Finding = {
  id: string; pr_id: string; review_result_id: string; severity: string; file: string;
  line_start: number; line_end?: number; body_md: string; suggestion?: string; status: string;
  resolved_by?: string; resolved_at?: string; resolution_note?: string; fix_run_id?: string;
  fixed_commit_sha?: string; accepted_by?: string; accepted_at?: string; created_at: string;
};
export type ReviewDetail = {
  id: string; pr_id: string; run_id: string; head_sha: string; verdict: string; chunked: boolean;
  skipped_files: string[]; summary_md: string; counts: Record<string, number>; open_blockers: number;
  first_open_blocker_id?: string; stale: boolean; created_at: string; findings: Finding[];
};
export type ReviewBrief = { verdict: string; head_sha: string; stale: boolean };
export type GateRow = { key: string; state: 'ok' | 'bad' | 'pending' | string; label: string; detail: string; finding_id?: string };
export type Gate = { allowed: boolean; rows: GateRow[]; reasons: string[]; needs_ack: boolean; ack_authorized: boolean; evaluated_at: string; source: string };
export type PullRequest = {
  id: string; number: number; repository_id?: string;
  repository: { id: string; name: string; full_name: string };
  task_id?: string; task?: { id: string; title: string; requirement_id?: string; requirement_title?: string };
  title: string; body_md?: string; head_ref: string; base_ref: string; head_sha: string; base_sha: string;
  state: string; mergeable: boolean; base_stale?: boolean; merge_commit_sha?: string; source: string;
  author: { name: string; is_bot: boolean }; protected_hits: string[];
  merged_by?: string; merged_at?: string; created_at: string; updated_at?: string;
  review?: ReviewBrief | null; checks?: Check[];
  checks_block?: { required: string[]; items: Check[] };
  latest_review?: ReviewDetail | null; reviews?: ReviewDetail[]; findings?: Finding[];
  gate?: Gate; diff?: Diff; capabilities?: { checks: boolean; rerun: boolean; logs: boolean };
};
export type Skill = {
  id: string; assistant_id: string; name: string; description: string; applies_to: string;
  content_md: string; version: number; builtin?: boolean; created_at?: string; updated_at?: string;
};
export type AssistantRecentRun = {
  id: string; kind: string; mode: string; status: string; subject_title?: string;
  created_at: string; ended_at?: string; duration_ms?: number; error?: string;
};
export type AssistantStats = {
  assistants: number; providers: number; skills: number; calls_24h: number; success_rate: number;
};
export type Assistant = {
  id: string; key: string; kind: string; name: string; bot: string; provider: string; model: string;
  base_url: string; api_key?: string; has_api_key: boolean;
  supports_vision: boolean; enabled: boolean; prompt: string; tools: string[]; max_steps: number;
  version: number; updated_at?: string; skills: Skill[];
  call_count_24h?: number; success_rate_24h?: number; recent_runs?: AssistantRecentRun[];
};
export type ProviderInfo = { id: string; name: string; models: string[]; max_concurrency: number };
export type Notification = { id: string; kind: string; text: string; route?: string; read: boolean; created_at: string };
export type SSHKey = { id: string; title: string; public_key: string; fingerprint: string; gitea_key_id: number; created_at: string };
