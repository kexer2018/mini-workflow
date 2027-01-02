package service

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"mini-workflow/internal/model"
)

const (
	runLogNoticeSeq      = 990000
	runLogNoticeReserve  = int64(512)
	runLogGCPurgeBatch   = 500
	runLogGCEvictBatch   = 200
	runLogGCQueryTimeout = 2 * time.Minute
)

type RunLogGCStats struct {
	ExpiredRuns       int   `json:"expired_runs"`
	GlobalEvictedRuns int   `json:"global_evicted_runs"`
	DeletedSteps      int64 `json:"deleted_steps"`
	DeletedBytes      int64 `json:"deleted_bytes"`
	RemainingBytes    int64 `json:"remaining_bytes"`
	DurationMs        int64 `json:"duration_ms"`
}

func (s *Service) runLogRetentionDays(status string) int {
	if status == model.RunFailed || status == model.RunCancelled {
		if n := s.Config.RunLogFailedRetentionDays; n > 0 {
			return n
		}
		return 90
	}
	if n := s.Config.RunLogRetentionDays; n > 0 {
		return n
	}
	return 30
}

func (s *Service) runLogMaxPerRunBytes() int64 {
	kb := s.Config.RunLogMaxPerRunKB
	if kb <= 0 {
		kb = 1024
	}
	return int64(kb) << 10
}

func (s *Service) runLogGlobalMaxBytes() int64 {
	mb := s.Config.RunLogGlobalMaxMB
	if mb <= 0 {
		mb = 2048
	}
	return int64(mb) << 20
}

func (s *Service) runLogGCInterval() time.Duration {
	if d := s.Config.RunLogGCInterval; d > 0 {
		return d
	}
	return 6 * time.Hour
}

func (s *Service) StartLogRetentionLoop() {
	go s.logRetentionLoop()
}

func (s *Service) logRetentionLoop() {
	s.runLogSweep()
	ticker := time.NewTicker(s.runLogGCInterval())
	defer ticker.Stop()
	for range ticker.C {
		s.runLogSweep()
	}
}

func (s *Service) runLogSweep() {
	ctx, cancel := context.WithTimeout(context.Background(), runLogGCQueryTimeout)
	defer cancel()
	stats, err := s.gcRunLogs(ctx)
	if err != nil {
		slog.Warn("run log retention failed", "error", err)
		return
	}
	if stats.ExpiredRuns+stats.GlobalEvictedRuns > 0 {
		slog.Info("run log retention complete", "expired_runs", stats.ExpiredRuns,
			"global_evicted_runs", stats.GlobalEvictedRuns,
			"deleted_steps", stats.DeletedSteps, "deleted_bytes", stats.DeletedBytes,
			"remaining_bytes", stats.RemainingBytes, "duration_ms", stats.DurationMs)
		s.auditAs("system", "run_log.gc", "system", "run_logs", stats)
	}
}

// gcRunLogs applies status-based TTL retention and then enforces the global
// log byte budget. Active/queued runs are never deleted.
func (s *Service) gcRunLogs(ctx context.Context) (RunLogGCStats, error) {
	started := time.Now()
	stats := RunLogGCStats{}
	now := time.Now().UTC()
	for _, status := range []string{model.RunSucceeded, model.RunFailed, model.RunCancelled} {
		cutoff := now.AddDate(0, 0, -s.runLogRetentionDays(status)).Format(time.RFC3339)
		for {
			if err := ctx.Err(); err != nil {
				stats.DurationMs = time.Since(started).Milliseconds()
				return stats, err
			}
			ids, err := s.expiredLogRunIDs(status, cutoff, runLogGCPurgeBatch)
			if err != nil {
				return stats, err
			}
			if len(ids) == 0 {
				break
			}
			bytes, steps, err := s.purgeRunLogs(ids)
			if err != nil {
				return stats, err
			}
			stats.ExpiredRuns += len(ids)
			stats.DeletedSteps += steps
			stats.DeletedBytes += bytes
		}
	}

	total, err := s.totalRunLogBytes()
	if err != nil {
		return stats, err
	}
	maxBytes := s.runLogGlobalMaxBytes()
	for total > maxBytes {
		if err := ctx.Err(); err != nil {
			stats.DurationMs = time.Since(started).Milliseconds()
			return stats, err
		}
		candidates, sizes, err := s.globalLogEvictionCandidates(runLogGCEvictBatch)
		if err != nil {
			return stats, err
		}
		if len(candidates) == 0 {
			break
		}
		progressed := false
		for i, id := range candidates {
			bytes, steps, err := s.purgeRunLogs([]string{id})
			if err != nil {
				return stats, err
			}
			if bytes > 0 || steps > 0 {
				progressed = true
				stats.GlobalEvictedRuns++
				stats.DeletedSteps += steps
				stats.DeletedBytes += bytes
				total -= bytes
				if total < 0 {
					total = 0
				}
			} else if sizes[i] > 0 {
				total -= sizes[i]
				if total < 0 {
					total = 0
				}
			}
			if total <= maxBytes {
				break
			}
		}
		if !progressed {
			// Only active/queued runs or untracked rows remain; never evict them.
			slog.Warn("run log global cap cannot be fully enforced without active logs",
				"remaining_bytes", total, "max_bytes", maxBytes)
			break
		}
	}
	stats.RemainingBytes = total
	stats.DurationMs = time.Since(started).Milliseconds()
	return stats, nil
}

func (s *Service) expiredLogRunIDs(status, cutoff string, limit int) ([]string, error) {
	rows, err := s.DB.Query(`SELECT id FROM agent_runs
		WHERE status=? AND logs_expired=0
		  AND COALESCE(NULLIF(ended_at,''), created_at) < ?
		ORDER BY rowid LIMIT ?`, status, cutoff, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

func (s *Service) globalLogEvictionCandidates(limit int) ([]string, []int64, error) {
	rows, err := s.DB.Query(`SELECT r.id,
			COALESCE(SUM(LENGTH(CAST(s.detail AS BLOB)) + LENGTH(CAST(s.label AS BLOB))), 0) AS sz
		FROM agent_runs r
		JOIN run_steps s ON s.run_id=r.id
		WHERE r.status IN ('succeeded','failed','cancelled') AND r.logs_expired=0
		GROUP BY r.id
		ORDER BY CASE r.status WHEN 'succeeded' THEN 0 ELSE 1 END,
			COALESCE(NULLIF(r.ended_at,''), r.created_at) ASC
		LIMIT ?`, limit)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var ids []string
	var sizes []int64
	for rows.Next() {
		var id string
		var size int64
		if rows.Scan(&id, &size) == nil {
			ids = append(ids, id)
			sizes = append(sizes, size)
		}
	}
	return ids, sizes, rows.Err()
}

func (s *Service) totalRunLogBytes() (int64, error) {
	var total int64
	err := s.DB.QueryRow(`SELECT COALESCE(SUM(LENGTH(CAST(detail AS BLOB)) + LENGTH(CAST(label AS BLOB))), 0) FROM run_steps`).Scan(&total)
	return total, err
}

func (s *Service) runLogBytesForRun(runID string) (int64, error) {
	var total int64
	err := s.DB.QueryRow(`SELECT COALESCE(SUM(LENGTH(CAST(detail AS BLOB)) + LENGTH(CAST(label AS BLOB))), 0) FROM run_steps WHERE run_id=?`, runID).Scan(&total)
	return total, err
}

// purgeRunLogs deletes all steps for the given runs and marks them expired.
func (s *Service) purgeRunLogs(ids []string) (int64, int64, error) {
	if len(ids) == 0 {
		return 0, 0, nil
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	ph := sqlPlaceholders(len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	var bytes, steps int64
	_ = tx.QueryRow(`SELECT COALESCE(SUM(LENGTH(CAST(detail AS BLOB)) + LENGTH(CAST(label AS BLOB))), 0), count(*)
		FROM run_steps WHERE run_id IN (`+ph+`)`, args...).Scan(&bytes, &steps)
	if _, err := tx.Exec(`DELETE FROM run_steps WHERE run_id IN (`+ph+`)`, args...); err != nil {
		return 0, 0, err
	}
	if _, err := tx.Exec(`UPDATE agent_runs SET logs_expired=1 WHERE id IN (`+ph+`)`, args...); err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return bytes, steps, nil
}

// trimRunLogBudget keeps one run's persisted log payload under the configured
// per-run budget. Phase steps and failed test steps are preserved; the oldest
// successful tool steps are dropped first.
func (s *Service) trimRunLogBudget(runID string) (int, error) {
	limit := s.runLogMaxPerRunBytes()
	if limit <= 0 {
		return 0, nil
	}
	total, err := s.runLogBytesForRun(runID)
	if err != nil || total+runLogNoticeReserve <= limit {
		return 0, nil
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id, state, LENGTH(CAST(detail AS BLOB)) + LENGTH(CAST(label AS BLOB))
		FROM run_steps WHERE run_id=? AND step_type='tool'
		ORDER BY CASE WHEN state='done' THEN 0 ELSE 1 END, seq ASC`, runID)
	if err != nil {
		return 0, err
	}
	type candidate struct {
		id    string
		state string
		size  int64
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if rows.Scan(&c.id, &c.state, &c.size) == nil {
			candidates = append(candidates, c)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	omitted := 0
	for _, c := range candidates {
		if total+runLogNoticeReserve <= limit {
			break
		}
		if _, err := tx.Exec(`DELETE FROM run_steps WHERE id=?`, c.id); err != nil {
			return 0, err
		}
		total -= c.size
		if total < 0 {
			total = 0
		}
		omitted++
	}
	if omitted == 0 {
		return 0, nil
	}
	var cumulative int
	_ = tx.QueryRow(`SELECT logs_omitted FROM agent_runs WHERE id=?`, runID).Scan(&cumulative)
	cumulative += omitted
	if _, err := tx.Exec(`UPDATE agent_runs SET logs_truncated=1, logs_omitted=? WHERE id=?`, cumulative, runID); err != nil {
		return 0, err
	}
	noticeID := fmt.Sprintf("step-%s-%d", runID, runLogNoticeSeq)
	detail := fmt.Sprintf("为控制存储大小，已省略 %d 条较早的工具调用记录；阶段步骤与失败步骤仍保留。", cumulative)
	if _, err := tx.Exec(`INSERT INTO run_steps(id,run_id,seq,step_type,label,state,detail,duration_ms,created_at)
		VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET label=excluded.label,state=excluded.state,detail=excluded.detail`,
		noticeID, runID, runLogNoticeSeq, "notice", "工具轨迹已截断", "done", detail, 0, nowRFC()); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return omitted, nil
}

// runLogExpiredByAge is a read-path fallback for legacy rows whose GC flag has
// not been written yet (for example when a database is inspected without
// starting the background loop).
func (s *Service) runLogExpiredByAge(r model.Run, now time.Time) bool {
	if r.Status != model.RunSucceeded && r.Status != model.RunFailed && r.Status != model.RunCancelled {
		return false
	}
	ts := r.EndedAt
	if ts == "" {
		ts = r.CreatedAt
	}
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return false
	}
	return t.Before(now.AddDate(0, 0, -s.runLogRetentionDays(r.Status)))
}

func (s *Service) RunLogStats() (bytes int64, runsWithLogs, expiredRuns, truncatedRuns int) {
	_ = s.DB.QueryRow(`SELECT COALESCE(SUM(LENGTH(CAST(detail AS BLOB)) + LENGTH(CAST(label AS BLOB))), 0) FROM run_steps`).Scan(&bytes)
	_ = s.DB.QueryRow(`SELECT count(DISTINCT run_id) FROM run_steps`).Scan(&runsWithLogs)
	_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE logs_expired=1`).Scan(&expiredRuns)
	_ = s.DB.QueryRow(`SELECT count(*) FROM agent_runs WHERE logs_truncated=1`).Scan(&truncatedRuns)
	return
}
