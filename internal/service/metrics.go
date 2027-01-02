package service

import (
	"encoding/json"
	"time"

	"mini-workflow/internal/model"
)

// Metrics is a small operational snapshot for the requirement assistant and
// repo indexer. It is derived from existing tables/run metadata; no external
// metrics system is required for the local deployment.
type Metrics struct {
	GeneratedAt      string           `json:"generated_at"`
	RunsByKind       map[string]int   `json:"runs_by_kind"`
	RunsByStatus     map[string]int   `json:"runs_by_status"`
	Decompose        DecomposeMetrics `json:"decompose"`
	RepoIndex        RepoIndexMetrics `json:"repo_index"`
	CacheEntries     int              `json:"cache_entries"`
	CacheBytes       int64            `json:"cache_bytes"`
	PromptBudget     PromptBudget     `json:"prompt_budget"`
	Queued           int              `json:"queued"`
	Running          int              `json:"running"`
	RepoSnapshots    int              `json:"repo_snapshots"`
	RepoSnapshotsOK  int              `json:"repo_snapshots_ready"`
	RepoSnapshotsErr int              `json:"repo_snapshots_failed"`
	RunLogs          RunLogMetrics    `json:"run_logs"`
}

type RunLogMetrics struct {
	Bytes         int64 `json:"bytes"`
	RunsWithLogs  int   `json:"runs_with_logs"`
	ExpiredRuns   int   `json:"expired_runs"`
	TruncatedRuns int   `json:"truncated_runs"`
}

type DecomposeMetrics struct {
	Runs             int     `json:"runs"`
	DSHRuns          int     `json:"dsh_runs"`
	LLMRuns          int     `json:"llm_runs"`
	HeuristicRuns    int     `json:"heuristic_runs"`
	FallbackRuns     int     `json:"fallback_runs"`
	Infeasible       int     `json:"infeasible"`
	NeedsClarify     int     `json:"needs_clarification"`
	AvgDurationMs    float64 `json:"avg_duration_ms"`
	AvgTaskCount     float64 `json:"avg_task_count"`
	AttachmentRuns   int     `json:"attachment_runs"`
	VisionImages     int     `json:"vision_images"`
	FailedRuns       int     `json:"failed_runs"`
	MaxTasksObserved int     `json:"max_tasks_observed"`
}

type RepoIndexMetrics struct {
	Runs          int     `json:"runs"`
	FailedRuns    int     `json:"failed_runs"`
	AvgDurationMs float64 `json:"avg_duration_ms"`
	AvgFiles      float64 `json:"avg_files"`
	AvgTreeBytes  float64 `json:"avg_tree_bytes"`
	TotalTreeGB   float64 `json:"total_tree_gb"`
}

type PromptBudget struct {
	SystemTokens int `json:"system_tokens"`
	UserTokens   int `json:"user_tokens"`
}

func (s *Service) Metrics() Metrics {
	s.metricsMu.Lock()
	defer s.metricsMu.Unlock()
	if s.metricsCache != nil && time.Since(s.metricsAt) < 10*time.Second {
		return *s.metricsCache
	}
	m := s.computeMetrics()
	s.metricsCache = &m
	s.metricsAt = time.Now()
	return m
}

func (s *Service) computeMetrics() Metrics {
	now := time.Now().UTC().Format(time.RFC3339)
	m := Metrics{
		GeneratedAt: now, RunsByKind: map[string]int{}, RunsByStatus: map[string]int{},
		PromptBudget: PromptBudget{SystemTokens: systemPromptBudgetTokens, UserTokens: decomposeUserBudgetTokens},
	}
	if rows, err := s.DB.Query(`SELECT kind,status,count(*) FROM agent_runs GROUP BY kind,status`); err == nil {
		for rows.Next() {
			var kind, status string
			var n int
			if rows.Scan(&kind, &status, &n) == nil {
				m.RunsByKind[kind] += n
				m.RunsByStatus[status] += n
			}
		}
		rows.Close()
	}
	m.Queued = m.RunsByStatus[model.RunQueued]
	m.Running = m.RunsByStatus[model.RunRunning]
	_ = s.DB.QueryRow(`SELECT count(*), COALESCE(SUM(status='ready'),0), COALESCE(SUM(status='failed'),0) FROM repo_snapshots`).Scan(&m.RepoSnapshots, &m.RepoSnapshotsOK, &m.RepoSnapshotsErr)

	var decSumDur, decSumTasks float64
	if rows, err := s.DB.Query(`SELECT status,meta FROM agent_runs WHERE kind='decompose' ORDER BY rowid DESC LIMIT 500`); err == nil {
		for rows.Next() {
			var status, raw string
			if rows.Scan(&status, &raw) != nil {
				continue
			}
			if status == model.RunFailed || status == model.RunCancelled {
				m.Decompose.FailedRuns++
				continue
			}
			if status != model.RunSucceeded {
				continue
			}
			var meta struct {
				Decompose struct {
					Engine       string `json:"engine"`
					Feasibility  string `json:"feasibility"`
					TaskCount    int    `json:"task_count"`
					Attachments  int    `json:"attachments"`
					VisionImages int    `json:"vision_images"`
					DurationMs   int64  `json:"duration_ms"`
					Fallback     bool   `json:"fallback"`
				} `json:"decompose"`
			}
			if json.Unmarshal([]byte(raw), &meta) != nil {
				continue
			}
			d := meta.Decompose
			m.Decompose.Runs++
			switch d.Engine {
			case "dsh":
				m.Decompose.DSHRuns++
			case "llm":
				m.Decompose.LLMRuns++
			case "heuristic":
				m.Decompose.HeuristicRuns++
			}
			if d.Fallback {
				m.Decompose.FallbackRuns++
			}
			if d.Feasibility == "infeasible" {
				m.Decompose.Infeasible++
			}
			if d.Feasibility == "needs_clarification" {
				m.Decompose.NeedsClarify++
			}
			decSumDur += float64(d.DurationMs)
			decSumTasks += float64(d.TaskCount)
			if d.TaskCount > m.Decompose.MaxTasksObserved {
				m.Decompose.MaxTasksObserved = d.TaskCount
			}
			if d.Attachments > 0 {
				m.Decompose.AttachmentRuns++
			}
			m.Decompose.VisionImages += d.VisionImages
		}
		rows.Close()
	}
	if m.Decompose.Runs > 0 {
		m.Decompose.AvgDurationMs = decSumDur / float64(m.Decompose.Runs)
		m.Decompose.AvgTaskCount = decSumTasks / float64(m.Decompose.Runs)
	}

	var idxSumDur, idxSumFiles, idxSumBytes float64
	if rows, err := s.DB.Query(`SELECT status,meta FROM agent_runs WHERE kind='repo_index' ORDER BY rowid DESC LIMIT 500`); err == nil {
		for rows.Next() {
			var status, raw string
			if rows.Scan(&status, &raw) != nil {
				continue
			}
			if status == model.RunFailed || status == model.RunCancelled {
				m.RepoIndex.FailedRuns++
				continue
			}
			if status != model.RunSucceeded {
				continue
			}
			var meta struct {
				RepoIndex struct {
					Files      int   `json:"files"`
					TreeBytes  int64 `json:"tree_bytes"`
					DurationMs int64 `json:"duration_ms"`
				} `json:"repo_index"`
			}
			if json.Unmarshal([]byte(raw), &meta) != nil {
				continue
			}
			m.RepoIndex.Runs++
			idxSumDur += float64(meta.RepoIndex.DurationMs)
			idxSumFiles += float64(meta.RepoIndex.Files)
			idxSumBytes += float64(meta.RepoIndex.TreeBytes)
			m.RepoIndex.TotalTreeGB += float64(meta.RepoIndex.TreeBytes) / (1 << 30)
		}
		rows.Close()
	}
	if m.RepoIndex.Runs > 0 {
		m.RepoIndex.AvgDurationMs = idxSumDur / float64(m.RepoIndex.Runs)
		m.RepoIndex.AvgFiles = idxSumFiles / float64(m.RepoIndex.Runs)
		m.RepoIndex.AvgTreeBytes = idxSumBytes / float64(m.RepoIndex.Runs)
	}

	m.CacheEntries, m.CacheBytes = s.repoCacheStats()
	logBytes, logRuns, expiredRuns, truncatedRuns := s.RunLogStats()
	m.RunLogs = RunLogMetrics{Bytes: logBytes, RunsWithLogs: logRuns, ExpiredRuns: expiredRuns, TruncatedRuns: truncatedRuns}
	return m
}
