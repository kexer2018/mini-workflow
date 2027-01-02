package service

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"mini-workflow/internal/model"
)

const (
	testTimeoutSourceRunOverride = "run_override"
	testTimeoutSourceTask        = "task"
	testTimeoutSourceGlobal      = "global_default"
	testTimeoutSourceAI          = "ai"
	testTimeoutSourceSuggested   = "suggested"
	testTimeoutSourceManual      = "manual"
)

type testTimeoutPlan struct {
	Seconds int
	Source  string
}

func metaInt(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), true
	case int:
		return x, true
	case int64:
		return int(x), true
	case json.Number:
		n, err := x.Int64()
		if err == nil {
			return int(n), true
		}
	case string:
		var n int
		if _, err := fmt.Sscanf(strings.TrimSpace(x), "%d", &n); err == nil {
			return n, true
		}
	}
	return 0, false
}

func (s *Service) testTimeoutBounds() (minSec, maxSec, fallbackSec int) {
	minSec = int(s.Config.SandboxTestTimeoutMin / time.Second)
	maxSec = int(s.Config.SandboxTestTimeoutMax / time.Second)
	fallbackSec = int(s.Config.SandboxTestTimeout / time.Second)
	if minSec <= 0 {
		minSec = 30
	}
	if maxSec <= 0 {
		maxSec = 1800
	}
	if maxSec < minSec {
		maxSec = minSec
	}
	if fallbackSec <= 0 {
		fallbackSec = 300
	}
	if fallbackSec < minSec {
		fallbackSec = minSec
	}
	if fallbackSec > maxSec {
		fallbackSec = maxSec
	}
	return minSec, maxSec, fallbackSec
}

func (s *Service) clampTestTimeout(sec int) int {
	minSec, maxSec, fallbackSec := s.testTimeoutBounds()
	if sec <= 0 {
		sec = fallbackSec
	}
	if sec < minSec {
		sec = minSec
	}
	if sec > maxSec {
		sec = maxSec
	}
	return sec
}

func (s *Service) validateTestTimeout(sec int) error {
	if sec == 0 {
		return nil
	}
	minSec, maxSec, _ := s.testTimeoutBounds()
	if sec < minSec || sec > maxSec {
		return errf(http.StatusBadRequest, "TEST_TIMEOUT_INVALID",
			fmt.Sprintf("测试超时必须在 %d-%d 秒之间,或留空继承默认值", minSec, maxSec))
	}
	return nil
}

func (s *Service) resolveTestTimeoutForEnqueue(opts enqueueOpts) (testTimeoutPlan, error) {
	if opts.Kind != model.RunKindImplement {
		return testTimeoutPlan{}, nil
	}
	if opts.TestTimeoutSec != 0 {
		if err := s.validateTestTimeout(opts.TestTimeoutSec); err != nil {
			return testTimeoutPlan{}, err
		}
		return testTimeoutPlan{Seconds: opts.TestTimeoutSec, Source: testTimeoutSourceRunOverride}, nil
	}
	if opts.TaskID != "" {
		var sec int
		if err := s.DB.QueryRow(`SELECT test_timeout_sec FROM tasks WHERE id=?`, opts.TaskID).Scan(&sec); err == nil && sec > 0 {
			return testTimeoutPlan{Seconds: s.clampTestTimeout(sec), Source: testTimeoutSourceTask}, nil
		}
	}
	_, _, fallbackSec := s.testTimeoutBounds()
	return testTimeoutPlan{Seconds: fallbackSec, Source: testTimeoutSourceGlobal}, nil
}

func (s *Service) testTimeoutForRun(run model.Run) testTimeoutPlan {
	if run.TestTimeoutSec > 0 {
		src := strings.TrimSpace(run.TestTimeoutSource)
		if src == "" {
			src = testTimeoutSourceRunOverride
		}
		return testTimeoutPlan{Seconds: s.clampTestTimeout(run.TestTimeoutSec), Source: src}
	}
	if v, ok := metaInt(run.Meta["test_timeout_sec"]); ok && v > 0 {
		src, _ := run.Meta["test_timeout_source"].(string)
		if src == "" {
			src = testTimeoutSourceRunOverride
		}
		return testTimeoutPlan{Seconds: s.clampTestTimeout(v), Source: src}
	}
	if run.TaskID != "" {
		var sec int
		if err := s.DB.QueryRow(`SELECT test_timeout_sec FROM tasks WHERE id=?`, run.TaskID).Scan(&sec); err == nil && sec > 0 {
			return testTimeoutPlan{Seconds: s.clampTestTimeout(sec), Source: testTimeoutSourceTask}
		}
	}
	_, _, fallbackSec := s.testTimeoutBounds()
	return testTimeoutPlan{Seconds: fallbackSec, Source: testTimeoutSourceGlobal}
}

func (s *Service) repoHistoricalTestP90(repoID string) (float64, int) {
	if strings.TrimSpace(repoID) == "" {
		return 0, 0
	}
	rows, err := s.DB.Query(`SELECT s.duration_ms FROM run_steps s JOIN agent_runs r ON r.id=s.run_id
		WHERE r.repository_id=? AND r.kind=? AND r.status=? AND s.seq=5 AND s.state='done' AND s.duration_ms>0
		ORDER BY s.duration_ms ASC LIMIT 500`, repoID, model.RunKindImplement, model.RunSucceeded)
	if err != nil {
		return 0, 0
	}
	defer rows.Close()
	var durations []float64
	for rows.Next() {
		var ms int64
		if rows.Scan(&ms) == nil && ms > 0 {
			durations = append(durations, float64(ms)/1000)
		}
	}
	if len(durations) == 0 {
		return 0, 0
	}
	idx := int(math.Ceil(float64(len(durations))*0.9)) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(durations) {
		idx = len(durations) - 1
	}
	return durations[idx], len(durations)
}

// suggestTestTimeout combines the AI proposal (when present) and successful
// historical test p90. The result is always clamped so a model can never
// configure an unbounded wait.
func (s *Service) suggestTestTimeout(repo model.Repository, aiSec int, aiReason string) (sec int, source, reason string) {
	minSec, maxSec, fallbackSec := s.testTimeoutBounds()
	lower := 60
	if minSec > lower {
		lower = minSec
	}
	if lower > maxSec {
		lower = maxSec
	}
	p90, samples := s.repoHistoricalTestP90(repo.ID)
	base := fallbackSec
	if p90 > 0 {
		candidate := int(math.Ceil(p90 * 2))
		if candidate > base {
			base = candidate
		}
	}
	if base < 120 {
		base = 120
	}
	candidate := base
	source = testTimeoutSourceSuggested
	if aiSec > 0 {
		candidate = aiSec
		source = testTimeoutSourceAI
	}
	if candidate < lower {
		candidate = lower
	}
	if candidate > maxSec {
		candidate = maxSec
	}
	if r := strings.TrimSpace(aiReason); r != "" {
		return candidate, source, truncateRunes(r, 300)
	}
	parts := []string{fmt.Sprintf("建议 %d 秒", candidate)}
	if samples > 0 {
		parts = append(parts, fmt.Sprintf("历史测试 p90 %.0f 秒 ×2", p90))
	}
	if fallbackSec > 0 {
		parts = append(parts, fmt.Sprintf("全局兜底 %d 秒", fallbackSec))
	}
	return candidate, source, strings.Join(parts, "；")
}
