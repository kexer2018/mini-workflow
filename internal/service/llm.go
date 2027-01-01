package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"mini-workflow/internal/model"
)

// llmClient calls an OpenAI-compatible chat completions endpoint or Anthropic's
// Messages API, configured through environment variables.
type llmClient struct {
	kind    string // openai | anthropic
	baseURL string
	apiKey  string
	model   string
	hc      *http.Client
}

func providerKeyEnv(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "deepseek":
		return "WB_DEEPSEEK_API_KEY"
	case "openai":
		return "WB_OPENAI_API_KEY"
	case "anthropic":
		return "WB_ANTHROPIC_API_KEY"
	}
	return ""
}

func providerBaseURL(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "deepseek":
		return "https://api.deepseek.com/v1"
	case "openai":
		return "https://api.openai.com/v1"
	case "anthropic":
		return "https://api.anthropic.com/v1"
	}
	return ""
}

func llmConfigured() bool {
	for _, k := range []string{"WB_LLM_API_KEY", "WB_DEEPSEEK_API_KEY", "WB_OPENAI_API_KEY", "WB_ANTHROPIC_API_KEY"} {
		if strings.TrimSpace(os.Getenv(k)) != "" {
			return true
		}
	}
	return false
}

func (s *Service) llmConfigured() bool {
	if llmConfigured() {
		return true
	}
	username := s.actorUsername()
	if username != "" {
		var n int
		_ = s.DB.QueryRow(`SELECT count(*) FROM assistant_profiles WHERE username=? AND api_key<>''`, username).Scan(&n)
		if n > 0 {
			return true
		}
	}
	var n int
	_ = s.DB.QueryRow(`SELECT count(*) FROM assistants WHERE api_key<>''`).Scan(&n)
	return n > 0
}

func (s *Service) llmEndpoint(asst model.Assistant) (*llmClient, error) {
	provider := strings.ToLower(strings.TrimSpace(asst.Provider))
	custom := provider == "custom" || provider == "自定义"
	baseURL := providerBaseURL(provider)
	if baseURL == "" && !custom {
		return nil, errf(http.StatusConflict, "LLM_NOT_CONFIGURED", "助手配置的 Provider 不受支持: "+asst.Provider)
	}
	if v := strings.TrimRight(strings.TrimSpace(asst.BaseURL), "/"); v != "" {
		baseURL = v
	} else if override := strings.TrimSpace(os.Getenv("WB_LLM_BASE_URL")); override != "" {
		baseURL = strings.TrimRight(override, "/")
	}
	if baseURL == "" {
		return nil, errf(http.StatusConflict, "LLM_NOT_CONFIGURED", "自定义 Provider 需要填写 Base URL")
	}
	apiKey := strings.TrimSpace(asst.APIKey)
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv(providerKeyEnv(provider)))
	}
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("WB_LLM_API_KEY"))
	}
	if apiKey == "" {
		envKey := providerKeyEnv(provider)
		if envKey == "" {
			return nil, errf(http.StatusConflict, "LLM_NOT_CONFIGURED", "未配置该助手的 API Key")
		}
		return nil, errf(http.StatusConflict, "LLM_NOT_CONFIGURED",
			"未配置 LLM 凭据: 请在助手配置中填写 API Key,或设置 "+envKey+" 或 WB_LLM_API_KEY 后重启服务")
	}
	kind := "openai"
	if provider == "anthropic" {
		kind = "anthropic"
	}
	return &llmClient{kind: kind, baseURL: baseURL, apiKey: apiKey, hc: &http.Client{Timeout: 30 * time.Second}}, nil
}

// newLLMClient builds a client from the assistant's provider/model settings and
// the process environment. Returns an APIError when no credentials are set.
func (s *Service) newLLMClient(asst model.Assistant) (*llmClient, error) {
	l, err := s.llmEndpoint(asst)
	if err != nil {
		return nil, err
	}
	provider := strings.ToLower(strings.TrimSpace(asst.Provider))
	modelName := strings.TrimSpace(asst.Model)
	if modelName == "" {
		switch provider {
		case "deepseek":
			modelName = "deepseek-chat"
		case "openai":
			modelName = "gpt-4.1-mini"
		case "anthropic":
			modelName = "claude-sonnet-4-5"
		}
	}
	if modelName == "" {
		return nil, errf(http.StatusConflict, "LLM_NOT_CONFIGURED", "请先为助手填写模型名称")
	}
	l.model = modelName
	l.hc = &http.Client{Timeout: 120 * time.Second}
	return l, nil
}

func (l *llmClient) listModels() ([]string, error) {
	req, err := http.NewRequest(http.MethodGet, l.baseURL+"/models", nil)
	if err != nil {
		return nil, err
	}
	if l.kind == "anthropic" {
		req.Header.Set("x-api-key", l.apiKey)
		req.Header.Set("anthropic-version", "2023-06-01")
	} else {
		req.Header.Set("Authorization", "Bearer "+l.apiKey)
	}
	resp, err := l.hc.Do(req)
	if err != nil {
		return nil, errf(http.StatusBadGateway, "LLM_UNREACHABLE", "无法连接 LLM 服务: "+err.Error())
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 400 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, errf(http.StatusBadGateway, "LLM_API_ERROR", fmt.Sprintf("获取模型列表失败 HTTP %d: %s", resp.StatusCode, msg))
	}
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Models []string `json:"models"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, errf(http.StatusBadGateway, "LLM_BAD_RESPONSE", "模型列表响应不是合法 JSON")
	}
	seen := map[string]bool{}
	ids := []string{}
	for _, m := range out.Data {
		if id := strings.TrimSpace(m.ID); id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, id := range out.Models {
		if id = strings.TrimSpace(id); id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func (l *llmClient) complete(system, user string) (string, error) {
	return l.completeCtx(context.Background(), system, user)
}

func (l *llmClient) completeWithImages(ctx context.Context, system, user string, images []llmImage) (string, error) {
	totalImageBytes := 0
	for _, img := range images {
		totalImageBytes += len(img.Data)
	}
	if totalImageBytes > decomposeMaxVisionBytes {
		return "", errf(http.StatusBadRequest, "VISION_TOO_LARGE", "图片附件总大小超过上限")
	}
	var endpoint string
	var body map[string]any
	headers := map[string]string{"Content-Type": "application/json"}
	userContent := any(user)
	if len(images) > 0 {
		parts := []map[string]any{}
		if strings.TrimSpace(user) != "" {
			if l.kind == "anthropic" {
				parts = append(parts, map[string]any{"type": "text", "text": user})
			} else {
				parts = append(parts, map[string]any{"type": "text", "text": user})
			}
		}
		for _, img := range images {
			encoded := base64.StdEncoding.EncodeToString(img.Data)
			if l.kind == "anthropic" {
				parts = append(parts, map[string]any{
					"type": "image",
					"source": map[string]any{
						"type": "base64", "media_type": img.MimeType, "data": encoded,
					},
				})
			} else {
				parts = append(parts, map[string]any{
					"type":      "image_url",
					"image_url": map[string]any{"url": "data:" + img.MimeType + ";base64," + encoded},
				})
			}
		}
		userContent = parts
	}
	if l.kind == "anthropic" {
		endpoint = l.baseURL + "/messages"
		headers["x-api-key"] = l.apiKey
		headers["anthropic-version"] = "2023-06-01"
		body = map[string]any{
			"model":      l.model,
			"max_tokens": 4096,
			"system":     system,
			"messages":   []map[string]any{{"role": "user", "content": userContent}},
		}
	} else {
		endpoint = l.baseURL + "/chat/completions"
		headers["Authorization"] = "Bearer " + l.apiKey
		body = map[string]any{
			"model": l.model,
			"messages": []map[string]any{
				{"role": "system", "content": system},
				{"role": "user", "content": userContent},
			},
		}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := l.hc.Do(req)
	if err != nil {
		return "", errf(http.StatusBadGateway, "LLM_UNREACHABLE", "无法连接 LLM 服务: "+err.Error())
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 400 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return "", errf(http.StatusBadGateway, "LLM_API_ERROR", fmt.Sprintf("LLM 返回 HTTP %d: %s", resp.StatusCode, msg))
	}
	if l.kind == "anthropic" {
		var out struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if err := json.Unmarshal(data, &out); err != nil {
			return "", errf(http.StatusBadGateway, "LLM_BAD_RESPONSE", "LLM 响应不是合法 JSON")
		}
		parts := []string{}
		for _, c := range out.Content {
			if c.Type == "text" {
				parts = append(parts, c.Text)
			}
		}
		return strings.Join(parts, "\n"), nil
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &out); err != nil || len(out.Choices) == 0 {
		return "", errf(http.StatusBadGateway, "LLM_BAD_RESPONSE", "LLM 响应缺少 choices")
	}
	return out.Choices[0].Message.Content, nil
}

func (l *llmClient) completeCtx(ctx context.Context, system, user string) (string, error) {
	return l.completeWithImages(ctx, system, user, nil)
}

// extractJSON pulls the first JSON object/array out of an LLM reply, tolerating
// markdown code fences and surrounding prose.
func extractJSON(text string) string {
	t := strings.TrimSpace(text)
	t = strings.TrimPrefix(t, "```json")
	t = strings.TrimPrefix(t, "```")
	if idx := strings.Index(t, "```"); idx >= 0 {
		t = t[:idx]
	}
	start := strings.IndexAny(t, "{[")
	if start < 0 {
		return strings.TrimSpace(t)
	}
	open := t[start]
	closeCh := byte('}')
	if open == '[' {
		closeCh = ']'
	}
	depth := 0
	inStr := false
	esc := false
	for i := start; i < len(t); i++ {
		ch := t[i]
		if inStr {
			if esc {
				esc = false
			} else if ch == '\\' {
				esc = true
			} else if ch == '"' {
				inStr = false
			}
			continue
		}
		switch ch {
		case '"':
			inStr = true
		case open:
			depth++
		case closeCh:
			depth--
			if depth == 0 {
				return t[start : i+1]
			}
		}
	}
	return t[start:]
}

const (
	systemPromptBudgetTokens  = 8000
	decomposeUserBudgetTokens = 9000
)

func approxPromptTokens(s string) int {
	// Conservative: CJK ~2 runes/token, ASCII ~4 chars/token. Using runes/2
	// avoids blowing context budgets for mixed Chinese prompts.
	return utf8.RuneCountInString(s)/2 + 1
}

func truncateToPromptBudget(s string, budget int) string {
	if budget <= 0 {
		return ""
	}
	if approxPromptTokens(s) <= budget {
		return s
	}
	runes := []rune(s)
	// Keep at most roughly budget*2 runes; trim a little for the marker.
	maxRunes := budget * 2
	if maxRunes > len(runes) {
		maxRunes = len(runes)
	}
	marker := "\n...(已按 token 预算截断)"
	if maxRunes <= 0 {
		return marker
	}
	return string(runes[:maxRunes]) + marker
}

func (s *Service) assistantSystemPrompt(asst model.Assistant, appliesTo string) string {
	parts := []string{}
	if strings.TrimSpace(asst.Prompt) != "" {
		parts = append(parts, strings.TrimSpace(asst.Prompt))
	}
	for _, sk := range asst.Skills {
		if sk.AppliesTo == appliesTo && strings.TrimSpace(sk.ContentMD) != "" {
			parts = append(parts, "## Skill: "+sk.Name+"\n"+strings.TrimSpace(sk.ContentMD))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	out := ""
	for i, part := range parts {
		remaining := systemPromptBudgetTokens - approxPromptTokens(out)
		if remaining <= 0 {
			break
		}
		if i > 0 {
			part = "\n\n" + part
		}
		if approxPromptTokens(part) > remaining {
			out += truncateToPromptBudget(part, remaining)
			break
		}
		out += part
	}
	return out
}
