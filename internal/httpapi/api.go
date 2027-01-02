package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"mini-workflow/internal/service"
)

type Server struct {
	svc     *service.Service
	mux     *http.ServeMux
	distDir string
}

type svcContextKey struct{}

func (s *Server) svcFor(r *http.Request) *service.Service {
	if r != nil {
		if scoped, ok := r.Context().Value(svcContextKey{}).(*service.Service); ok && scoped != nil {
			return scoped
		}
	}
	return s.svc
}

func New(svc *service.Service, distDir string) *Server {
	s := &Server{svc: svc, mux: http.NewServeMux(), distDir: distDir}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				writeError(w, &service.APIError{Status: http.StatusInternalServerError, Code: "INTERNAL_ERROR", Message: "服务器内部错误"})
			}
		}()
		if strings.HasPrefix(r.URL.Path, "/api/") {
			if s.isPublicAPI(r) {
				s.mux.ServeHTTP(w, r)
				return
			}
			cookie, err := r.Cookie("wb_session")
			if err != nil || strings.TrimSpace(cookie.Value) == "" {
				writeError(w, &service.APIError{Status: http.StatusUnauthorized, Code: "UNAUTHENTICATED", Message: "请先登录"})
				return
			}
			sess, err := s.svcFor(r).GetSession(cookie.Value)
			if err != nil || sess == nil {
				writeError(w, &service.APIError{Status: http.StatusUnauthorized, Code: "UNAUTHENTICATED", Message: "登录已失效,请重新登录"})
				return
			}
			if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions && r.Header.Get("X-CSRF-Token") != sess.CSRFToken {
				writeError(w, &service.APIError{Status: http.StatusForbidden, Code: "CSRF_INVALID", Message: "CSRF token 缺失或无效,请刷新页面后重试"})
				return
			}
			scoped := s.svc.ForRequest(sess.User, sess.CSRFToken)
			s.mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), svcContextKey{}, scoped)))
			return
		}
		s.mux.ServeHTTP(w, r)
	})
}

func (s *Server) isPublicAPI(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, "/api/auth/")
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /api/me", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.svcFor(r).Me()) })
	s.mux.HandleFunc("GET /api/summary", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.svcFor(r).Summary()) })
	s.mux.HandleFunc("GET /api/auth/login", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/login", http.StatusFound) })
	s.mux.HandleFunc("GET /api/auth/config", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{
			"provider":  "gitea",
			"gitea_url": s.svcFor(r).Config.GiteaURL,
		})
	})
	s.mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	s.mux.HandleFunc("POST /api/auth/register", s.handleRegister)
	s.mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	s.mux.HandleFunc("GET /api/providers", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"items": s.svcFor(r).Providers()})
	})

	// requirements
	s.mux.HandleFunc("GET /api/requirements", s.handleListRequirements)
	s.mux.HandleFunc("POST /api/requirements", s.handleCreateRequirement)
	s.mux.HandleFunc("GET /api/requirements/{id}", s.handleGetRequirement)
	s.mux.HandleFunc("PATCH /api/requirements/{id}", s.handleUpdateRequirement)
	s.mux.HandleFunc("DELETE /api/requirements/{id}", s.handleDeleteRequirement)
	s.mux.HandleFunc("POST /api/requirements/{id}/tasks", s.handleCreateTask)
	s.mux.HandleFunc("POST /api/requirements/{id}/bindings", s.handleConfirmBindings)
	s.mux.HandleFunc("GET /api/attachments/{id}/content", s.handleGetAttachmentContent)

	// tasks
	s.mux.HandleFunc("GET /api/tasks", s.handleListTasks)
	s.mux.HandleFunc("GET /api/tasks/{id}", s.handleGetTask)
	s.mux.HandleFunc("PATCH /api/tasks/{id}", s.handlePatchTask)
	s.mux.HandleFunc("DELETE /api/tasks/{id}", s.handleDeleteTask)
	s.mux.HandleFunc("POST /api/tasks/{id}/sync-issues", s.handleSyncIssues)
	s.mux.HandleFunc("POST /api/tasks/{id}/runs", s.handleQuickDispatch)
	s.mux.HandleFunc("POST /api/tasks/{id}/pull-requests", s.handleTaskCreatePR)

	// comments
	s.mux.HandleFunc("GET /api/comments", s.handleListComments)
	s.mux.HandleFunc("POST /api/comments", s.handleCreateComment)

	// pulls / findings / checks
	s.mux.HandleFunc("GET /api/pulls", s.handleListPulls)
	s.mux.HandleFunc("GET /api/pulls/{id}", s.handleGetPull)
	s.mux.HandleFunc("GET /api/pulls/{id}/diff", s.handleGetPullDiff)
	s.mux.HandleFunc("POST /api/pulls/{id}/refresh", s.handleRefreshPull)
	s.mux.HandleFunc("POST /api/pulls/{id}/fix-findings", s.handleFixFindings)
	s.mux.HandleFunc("POST /api/pulls/{id}/continue-pr", s.handleContinuePR)
	s.mux.HandleFunc("POST /api/pulls/{id}/checks/rerun", s.handleRerunChecks)
	s.mux.HandleFunc("POST /api/pulls/{id}/merge", s.handleMergePull)
	s.mux.HandleFunc("POST /api/findings/{id}/resolve", s.handleFindingStatus("resolved"))
	s.mux.HandleFunc("POST /api/findings/{id}/dismiss", s.handleFindingStatus("dismissed"))
	s.mux.HandleFunc("POST /api/findings/{id}/reopen", s.handleFindingStatus("open"))

	// runs / host
	s.mux.HandleFunc("GET /api/runs", s.handleRuns)
	s.mux.HandleFunc("GET /api/runs/{id}", s.handleRunDetail)
	s.mux.HandleFunc("POST /api/runs/{id}/cancel", s.handleCancelRun)
	s.mux.HandleFunc("GET /api/host/status", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.svcFor(r).HostStatus()) })
	s.mux.HandleFunc("GET /api/metrics", s.handleMetrics)

	// repos
	s.mux.HandleFunc("GET /api/repos", s.handleListRepos)
	s.mux.HandleFunc("GET /api/repos/{id}/branches", s.handleRepoBranches)
	s.mux.HandleFunc("GET /api/repos/{id}/clone-url", s.handleCloneURL)
	s.mux.HandleFunc("POST /api/repos/{id}/pull-requests", s.handleRepoCreatePR)

	// assistants / skills
	s.mux.HandleFunc("GET /api/assistants", s.handleListAssistants)
	s.mux.HandleFunc("PATCH /api/assistants/{id}", s.handlePatchAssistant)
	s.mux.HandleFunc("POST /api/assistants/{id}/models", s.handleAssistantModels)
	s.mux.HandleFunc("GET /api/skills", s.handleListSkills)
	s.mux.HandleFunc("POST /api/skills", s.handleCreateSkill)
	s.mux.HandleFunc("POST /api/skills/{id}/versions", s.handleSkillVersion)

	// notifications
	s.mux.HandleFunc("GET /api/notifications", s.handleListNotifications)
	s.mux.HandleFunc("POST /api/notifications/read-all", s.handleReadAllNotifications)
	s.mux.HandleFunc("POST /api/notifications/{id}/read", s.handleReadNotification)

	// ssh
	s.mux.HandleFunc("GET /api/me/ssh-keys", s.handleListSSHKeys)
	s.mux.HandleFunc("POST /api/me/ssh-keys", s.handleAddSSHKey)
	s.mux.HandleFunc("DELETE /api/me/ssh-keys/{id}", s.handleDeleteSSHKey)

	// SSE + SPA
	s.mux.HandleFunc("GET /api/events", s.handleEvents)
	s.mux.HandleFunc("GET /", s.handleStatic)
}

// ---------- auth ----------
func setSessionCookie(w http.ResponseWriter, r *http.Request, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     "wb_session",
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var in service.LoginInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, err)
		return
	}
	sess, demoFallback, err := s.svcFor(r).Login(in)
	if err != nil {
		writeError(w, err)
		return
	}
	setSessionCookie(w, r, sess.Token, 7*24*3600)
	writeJSON(w, http.StatusOK, map[string]any{
		"me":            sess.User,
		"gitea_url":     sess.GiteaURL,
		"demo_fallback": demoFallback,
		"csrf_token":    sess.CSRFToken,
		"expires_at":    sess.ExpiresAt,
	})
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	var in service.RegisterInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, err)
		return
	}
	res, err := s.svcFor(r).Register(in)
	if err != nil {
		writeError(w, err)
		return
	}
	setSessionCookie(w, r, res.Session.Token, 7*24*3600)
	writeJSON(w, http.StatusCreated, map[string]any{
		"me":            res.Session.User,
		"gitea_url":     res.Session.GiteaURL,
		"gitea_linked":  res.GiteaLinked,
		"local_only":    res.LocalOnly,
		"demo_fallback": res.DemoFallback,
		"csrf_token":    res.Session.CSRFToken,
		"expires_at":    res.Session.ExpiresAt,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie("wb_session"); err == nil && cookie.Value != "" {
		_ = s.svcFor(r).DeleteSession(cookie.Value)
	}
	setSessionCookie(w, r, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

// ---------- helpers ----------
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	var ae *service.APIError
	if errors.As(err, &ae) {
		body := map[string]any{"code": ae.Code, "message": ae.Message}
		if ae.Details != nil {
			body["details"] = ae.Details
		}
		writeJSON(w, ae.Status, body)
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]any{"code": "INTERNAL_ERROR", "message": "服务器内部错误"})
}

func decodeJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
	if err := dec.Decode(v); err != nil {
		return &service.APIError{Status: http.StatusBadRequest, Code: "INVALID_JSON", Message: "请求体不是合法的 JSON"}
	}
	return nil
}

// ---------- requirements ----------
func (s *Server) handleListRequirements(w http.ResponseWriter, r *http.Request) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	pageSize, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	res, err := s.svcFor(r).ListRequirements(r.URL.Query().Get("q"), page, pageSize)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleGetRequirement(w http.ResponseWriter, r *http.Request) {
	d, err := s.svcFor(r).GetRequirement(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, d)
}

func parseMultipartRepoBindings(r *http.Request) ([]service.RepoBindingInput, error) {
	raw := strings.TrimSpace(r.FormValue("repo_bindings"))
	if raw == "" {
		return nil, nil
	}
	var bindings []service.RepoBindingInput
	if err := json.Unmarshal([]byte(raw), &bindings); err != nil {
		return nil, &service.APIError{Status: 400, Code: "INVALID_FORM", Message: "repo_bindings 格式不正确"}
	}
	return bindings, nil
}

func parseMultipartFiles(r *http.Request) []service.UploadFile {
	var files []service.UploadFile
	if r.MultipartForm == nil {
		return files
	}
	addUpload := func(fh *multipart.FileHeader) {
		mimeType := fh.Header.Get("Content-Type")
		if mimeType == "" {
			mimeType = mime.TypeByExtension(filepath.Ext(fh.Filename))
		}
		var content []byte
		if f, err := fh.Open(); err == nil {
			content, _ = io.ReadAll(io.LimitReader(f, 20<<20+1))
			_ = f.Close()
		}
		files = append(files, service.UploadFile{Filename: filepath.Base(fh.Filename), Size: fh.Size, MimeType: mimeType, Content: content})
	}
	for _, fh := range r.MultipartForm.File["files"] {
		addUpload(fh)
	}
	for _, fh := range r.MultipartForm.File["attachments"] {
		addUpload(fh)
	}
	return files
}

func (s *Server) handleUpdateRequirement(w http.ResponseWriter, r *http.Request) {
	var p service.RequirementPatch
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		if err := r.ParseMultipartForm(64 << 20); err != nil {
			writeError(w, &service.APIError{Status: 400, Code: "INVALID_FORM", Message: "无法解析上传内容"})
			return
		}
		title := r.FormValue("title")
		body := r.FormValue("body_md")
		if body == "" {
			body = r.FormValue("body")
		}
		p.Title = &title
		p.BodyMD = &body
		bindings, err := parseMultipartRepoBindings(r)
		if err != nil {
			writeError(w, err)
			return
		}
		if bindings != nil {
			p.RepoBindings = &bindings
		}
		if raw := strings.TrimSpace(r.FormValue("remove_attachment_ids")); raw != "" {
			if err := json.Unmarshal([]byte(raw), &p.RemoveAttachmentIDs); err != nil {
				writeError(w, &service.APIError{Status: 400, Code: "INVALID_FORM", Message: "remove_attachment_ids 格式不正确"})
				return
			}
		}
		p.Files = parseMultipartFiles(r)
	} else if err := decodeJSON(r, &p); err != nil {
		writeError(w, err)
		return
	}
	d, err := s.svcFor(r).UpdateRequirement(r.PathValue("id"), p)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, d)
}

func (s *Server) handleDeleteRequirement(w http.ResponseWriter, r *http.Request) {
	if err := s.svcFor(r).DeleteRequirement(r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleCreateRequirement(w http.ResponseWriter, r *http.Request) {
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(strings.ToLower(ct), "multipart/form-data") {
		if err := r.ParseMultipartForm(64 << 20); err != nil {
			writeError(w, &service.APIError{Status: 400, Code: "INVALID_FORM", Message: "无法解析上传内容"})
			return
		}
		title := r.FormValue("title")
		body := r.FormValue("body_md")
		if body == "" {
			body = r.FormValue("body")
		}
		repoBindings, err := parseMultipartRepoBindings(r)
		if err != nil {
			writeError(w, err)
			return
		}
		files := parseMultipartFiles(r)
		d, err := s.svcFor(r).CreateRequirement(title, body, repoBindings, files)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, d)
		return
	}
	var in struct {
		Title        string                     `json:"title"`
		BodyMD       string                     `json:"body_md"`
		Body         string                     `json:"body"`
		RepoBindings []service.RepoBindingInput `json:"repo_bindings"`
		Files        []service.UploadFile       `json:"files"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, err)
		return
	}
	body := in.BodyMD
	if body == "" {
		body = in.Body
	}
	d, err := s.svcFor(r).CreateRequirement(in.Title, body, in.RepoBindings, in.Files)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

func (s *Server) handleGetAttachmentContent(w http.ResponseWriter, r *http.Request) {
	a, data, err := s.svcFor(r).GetAttachmentContent(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	ct := a.MimeType
	disposition := "attachment"
	switch ct {
	case "image/png", "image/jpeg", "image/webp", "image/gif", "text/plain", "text/markdown", "application/pdf":
		disposition = "inline"
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=300")
	if cd := mime.FormatMediaType(disposition, map[string]string{"filename": a.Filename}); cd != "" {
		w.Header().Set("Content-Disposition", cd)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	var in service.TaskCreateInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, err)
		return
	}
	res, err := s.svcFor(r).CreateTask(r.PathValue("id"), in)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleConfirmBindings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Items []service.BindingConfirmItem `json:"items"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, err)
		return
	}
	res, err := s.svcFor(r).ConfirmBindings(r.PathValue("id"), in.Items)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

// ---------- tasks ----------
func (s *Server) handleListTasks(w http.ResponseWriter, r *http.Request) {
	items, err := s.svcFor(r).ListTasksCompact()
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (s *Server) handleGetTask(w http.ResponseWriter, r *http.Request) {
	t, err := s.svcFor(r).GetTask(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, t)
}

func (s *Server) handlePatchTask(w http.ResponseWriter, r *http.Request) {
	var p service.TaskPatch
	if err := decodeJSON(r, &p); err != nil {
		writeError(w, err)
		return
	}
	res, err := s.svcFor(r).UpdateTask(r.PathValue("id"), p)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	if err := s.svcFor(r).DeleteTask(r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleSyncIssues(w http.ResponseWriter, r *http.Request) {
	res, err := s.svcFor(r).SyncTaskIssues(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleQuickDispatch(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RepositoryID   string `json:"repository_id"`
		RepoID         string `json:"repo_id"`
		Comment        string `json:"comment"`
		TestTimeoutSec int    `json:"test_timeout_sec"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, err)
		return
	}
	repoID := in.RepositoryID
	if repoID == "" {
		repoID = in.RepoID
	}
	res, err := s.svcFor(r).QuickDispatch(r.PathValue("id"), repoID, in.Comment, in.TestTimeoutSec)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

func (s *Server) handleTaskCreatePR(w http.ResponseWriter, r *http.Request) {
	var in service.ManualPRInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, err)
		return
	}
	taskID := r.PathValue("id")
	var repoID string
	if err := s.svcFor(r).DB.QueryRow(`SELECT repository_id FROM task_bindings WHERE task_id=? ORDER BY rowid DESC LIMIT 1`, taskID).Scan(&repoID); err != nil {
		writeError(w, &service.APIError{Status: 409, Code: "ISSUE_REQUIRED", Message: "请先为任务确认仓库绑定"})
		return
	}
	in.TaskID = taskID
	pr, err := s.svcFor(r).CreateManualPR(repoID, in)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, pr)
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	svc := s.svcFor(r)
	if svc.Me().Role != "admin" {
		writeError(w, &service.APIError{Status: http.StatusForbidden, Code: "ADMIN_REQUIRED", Message: "仅管理员可查看运行指标"})
		return
	}
	writeJSON(w, 200, svc.Metrics())
}

// ---------- comments ----------
func (s *Server) handleListComments(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	q := service.CommentQuery{
		RequirementID: r.URL.Query().Get("requirement_id"),
		ScopeType:     r.URL.Query().Get("scope_type"),
		ScopeID:       r.URL.Query().Get("scope_id"),
		Limit:         limit,
		BeforeID:      r.URL.Query().Get("before"),
		AfterID:       r.URL.Query().Get("after"),
	}
	if q.RequirementID == "" && q.ScopeType == "" {
		writeError(w, &service.APIError{Status: 400, Code: "MISSING_SCOPE", Message: "需要 requirement_id 或 scope_type/scope_id"})
		return
	}
	page, err := s.svcFor(r).ListCommentsPage(q)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, page)
}

func (s *Server) handleCreateComment(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ScopeType   string `json:"scope_type"`
		ScopeID     string `json:"scope_id"`
		BodyMD      string `json:"body_md"`
		ReplyToID   string `json:"reply_to_id"`
		Idempotency string `json:"idempotency_key"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, err)
		return
	}
	res, err := s.svcFor(r).CreateComment(in.ScopeType, in.ScopeID, in.BodyMD, in.ReplyToID)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

// ---------- pulls / findings / checks ----------
func (s *Server) handleListPulls(w http.ResponseWriter, r *http.Request) {
	if err := s.svcFor(r).SyncAllPulls(); err != nil {
		writeError(w, err)
		return
	}
	q := r.URL.Query()
	if q.Has("page") || q.Has("page_size") {
		page, _ := strconv.Atoi(q.Get("page"))
		pageSize, _ := strconv.Atoi(q.Get("page_size"))
		res, err := s.svcFor(r).ListPullRequestsPage(q.Get("state"), q.Get("repo_id"), q.Get("task_id"), page, pageSize)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, 200, res)
		return
	}
	items, err := s.svcFor(r).ListPullRequests(q.Get("state"), q.Get("repo_id"), q.Get("task_id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (s *Server) handleGetPull(w http.ResponseWriter, r *http.Request) {
	pr, err := s.svcFor(r).GetPullRequest(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, pr)
}

func (s *Server) handleGetPullDiff(w http.ResponseWriter, r *http.Request) {
	d, err := s.svcFor(r).GetPullDiff(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, d)
}

func (s *Server) handleRefreshPull(w http.ResponseWriter, r *http.Request) {
	pr, err := s.svcFor(r).RefreshPull(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, pr)
}

func (s *Server) handleFixFindings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		FindingIDs []string `json:"finding_ids"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, err)
		return
	}
	res, err := s.svcFor(r).FixFindings(r.PathValue("id"), in.FindingIDs)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

func (s *Server) handleContinuePR(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Instruction string `json:"instruction"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, err)
		return
	}
	res, err := s.svcFor(r).ContinuePR(r.PathValue("id"), in.Instruction)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

func (s *Server) handleFindingStatus(status string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Reason string `json:"reason"`
		}
		if r.Body != nil {
			_ = decodeJSON(r, &in)
		}
		f, c, err := s.svcFor(r).SetFindingStatus(r.PathValue("id"), status, in.Reason)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"finding": f, "comment": c})
	}
}

func (s *Server) handleRerunChecks(w http.ResponseWriter, r *http.Request) {
	var in struct {
		CheckIDs []string `json:"check_ids"`
	}
	if r.Body != nil {
		_ = decodeJSON(r, &in)
	}
	res, err := s.svcFor(r).RerunChecks(r.PathValue("id"), in.CheckIDs)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleMergePull(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ProtectedAck   bool   `json:"protected_ack"`
		OverrideReview bool   `json:"override_review"`
		OverrideReason string `json:"override_reason"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, err)
		return
	}
	pr, err := s.svcFor(r).MergePR(r.PathValue("id"), in.ProtectedAck, in.OverrideReview, in.OverrideReason)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, pr)
}

// ---------- runs / host ----------
func queryInt(q url.Values, key string) int {
	n, _ := strconv.Atoi(q.Get(key))
	return n
}

func (s *Server) handleRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := service.RunBoardQuery{
		RunningPage:      queryInt(q, "running_page"),
		RunningPageSize:  queryInt(q, "running_page_size"),
		QueuedPage:       queryInt(q, "queued_page"),
		QueuedPageSize:   queryInt(q, "queued_page_size"),
		TerminalPage:     queryInt(q, "terminal_page"),
		TerminalPageSize: queryInt(q, "terminal_page_size"),
	}
	if req.TerminalPageSize <= 0 && q.Has("terminal_limit") {
		req.TerminalPageSize = queryInt(q, "terminal_limit")
	}
	writeJSON(w, 200, s.svcFor(r).RunsBoardPaged(req))
}

func (s *Server) handleRunDetail(w http.ResponseWriter, r *http.Request) {
	run, err := s.svcFor(r).RunDetail(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, run)
}

func (s *Server) handleCancelRun(w http.ResponseWriter, r *http.Request) {
	run, err := s.svcFor(r).CancelRun(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, run)
}

// ---------- repos ----------
func (s *Server) handleListRepos(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	inc := q.Get("include")
	includeBranches := strings.Contains(inc, "branches") || inc == ""
	includePRs := strings.Contains(inc, "prs") || inc == ""
	if err := s.svcFor(r).SyncRepos(); err != nil {
		writeError(w, err)
		return
	}
	if q.Has("page") || q.Has("page_size") {
		res, err := s.svcFor(r).ListReposPage(q.Get("q"), q.Get("filter"), includeBranches, includePRs, queryInt(q, "page"), queryInt(q, "page_size"))
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, 200, res)
		return
	}
	items, err := s.svcFor(r).ListRepos(q.Get("q"), includeBranches, includePRs)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (s *Server) handleRepoBranches(w http.ResponseWriter, r *http.Request) {
	items, err := s.svcFor(r).GetRepoBranches(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"branches": items})
}

func (s *Server) handleCloneURL(w http.ResponseWriter, r *http.Request) {
	m, err := s.svcFor(r).CloneURL(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, m)
}

func (s *Server) handleRepoCreatePR(w http.ResponseWriter, r *http.Request) {
	var in service.ManualPRInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, err)
		return
	}
	pr, err := s.svcFor(r).CreateManualPR(r.PathValue("id"), in)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, pr)
}

// ---------- assistants / skills ----------
func (s *Server) handleListAssistants(w http.ResponseWriter, r *http.Request) {
	items, err := s.svcFor(r).ListAssistants()
	if err != nil {
		writeError(w, err)
		return
	}
	providers := s.svcFor(r).Providers()
	writeJSON(w, 200, map[string]any{"items": items, "providers": providers, "can_edit": true, "stats": s.svcFor(r).AssistantStats(len(providers))})
}

func (s *Server) handlePatchAssistant(w http.ResponseWriter, r *http.Request) {
	var p service.AssistantPatch
	if err := decodeJSON(r, &p); err != nil {
		writeError(w, err)
		return
	}
	a, err := s.svcFor(r).PatchAssistant(r.PathValue("id"), p)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"assistant": a})
}

func (s *Server) handleAssistantModels(w http.ResponseWriter, r *http.Request) {
	var in service.AssistantModelsInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, err)
		return
	}
	models, err := s.svcFor(r).AssistantModels(r.PathValue("id"), in)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"models": models})
}

func (s *Server) handleListSkills(w http.ResponseWriter, r *http.Request) {
	items, err := s.svcFor(r).ListSkills()
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

func (s *Server) handleCreateSkill(w http.ResponseWriter, r *http.Request) {
	var in service.SkillInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, err)
		return
	}
	k, err := s.svcFor(r).CreateSkill(in)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"skill": k})
}

func (s *Server) handleSkillVersion(w http.ResponseWriter, r *http.Request) {
	var in service.SkillInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, err)
		return
	}
	k, err := s.svcFor(r).NewSkillVersion(r.PathValue("id"), in)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"skill": k})
}

// ---------- notifications ----------
func (s *Server) handleListNotifications(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	unread := q.Get("unread_only") == "1" || q.Get("unread_only") == "true"
	if q.Has("page") || q.Has("page_size") {
		res, err := s.svcFor(r).ListNotificationsPage(unread, queryInt(q, "page"), queryInt(q, "page_size"))
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, 200, res)
		return
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	items, unreadCount, err := s.svcFor(r).ListNotifications(unread, limit)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "unread_count": unreadCount})
}

func (s *Server) handleReadNotification(w http.ResponseWriter, r *http.Request) {
	n, err := s.svcFor(r).MarkNotificationRead(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, n)
}

func (s *Server) handleReadAllNotifications(w http.ResponseWriter, r *http.Request) {
	n := s.svcFor(r).MarkAllNotificationsRead()
	writeJSON(w, 200, map[string]any{"updated": n})
}

// ---------- ssh ----------
func (s *Server) handleListSSHKeys(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Has("page") || q.Has("page_size") {
		res, err := s.svcFor(r).ListSSHKeysPage(queryInt(q, "page"), queryInt(q, "page_size"))
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, 200, res)
		return
	}
	items, clone, err := s.svcFor(r).ListSSHKeys()
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "clone_example": clone["clone_example"]})
}

func (s *Server) handleAddSSHKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title     string `json:"title"`
		PublicKey string `json:"public_key"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, err)
		return
	}
	k, err := s.svcFor(r).AddSSHKey(in.Title, in.PublicKey)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"item": k})
}

func (s *Server) handleDeleteSSHKey(w http.ResponseWriter, r *http.Request) {
	if err := s.svcFor(r).DeleteSSHKey(r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------- SSE ----------
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, &service.APIError{Status: 500, Code: "SSE_UNSUPPORTED", Message: "不支持 SSE"})
		return
	}
	ch := s.svcFor(r).Hub.Subscribe()
	defer s.svcFor(r).Hub.Unsubscribe(ch)
	_, _ = io.WriteString(w, ": connected\n\n")
	_, _ = io.WriteString(w, "retry: 2000\n\n")
	flusher.Flush()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			_, _ = io.WriteString(w, "data: ")
			_, _ = w.Write(msg)
			_, _ = io.WriteString(w, "\n\n")
			flusher.Flush()
		case <-ticker.C:
			_, _ = io.WriteString(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

// ---------- static SPA ----------
func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeError(w, &service.APIError{Status: 404, Code: "NOT_FOUND", Message: "接口不存在"})
		return
	}
	if s.distDir == "" {
		writeJSON(w, 200, map[string]any{"service": "mini-workflow", "message": "frontend not built; run `cd web && bun run build`"})
		return
	}
	index := filepath.Join(s.distDir, "index.html")
	if _, err := os.Stat(index); err != nil {
		writeJSON(w, 200, map[string]any{"service": "mini-workflow", "message": "frontend dist not found; run `cd web && bun run build`"})
		return
	}
	clean := filepath.Clean("/" + r.URL.Path)
	filePath := filepath.Join(s.distDir, clean)
	if st, err := os.Stat(filePath); err == nil && !st.IsDir() {
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			// index.html / SPA fallback must never be cached across deploys so
			// browsers pick up new hashed asset names immediately.
			w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		}
		http.ServeFile(w, r, filePath)
		return
	}
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	http.ServeFile(w, r, index)
}
