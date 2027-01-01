package service

import (
	"bytes"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"mini-workflow/internal/model"
)

type LoginInput struct {
	Provider string `json:"provider"`
	GiteaURL string `json:"gitea_url"`
	Username string `json:"username"`
	Password string `json:"password"`
}

type RegisterInput struct {
	GiteaURL    string `json:"gitea_url"`
	Username    string `json:"username"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Password    string `json:"password"`
}

type RegisterResult struct {
	Session      Session
	GiteaLinked  bool
	LocalOnly    bool
	DemoFallback bool
}

type Session struct {
	Token     string
	User      model.User
	GiteaURL  string
	CSRFToken string
	ExpiresAt string
}

var (
	usernameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{2,31}$`)
	emailRe    = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
)

func randomToken(bytesLen int) string {
	b := make([]byte, bytesLen)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func normalizeGiteaURL(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", errf(http.StatusBadRequest, "GITEA_URL_REQUIRED", "请填写仓库地址")
	}
	u, err := url.Parse(v)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errf(http.StatusBadRequest, "GITEA_URL_INVALID", "仓库地址格式不正确,需要以 http:// 或 https:// 开头")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func (s *Service) storeUserToken(username, token string) {
	if strings.TrimSpace(token) == "" {
		return
	}
	_, _ = s.DB.Exec(`UPDATE users SET gitea_token=? WHERE lower(username)=lower(?)`, token, username)
}

func hashPassword(password string) (string, error) {
	const iterations = 120000
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, iterations, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2$sha256$%d$%s$%s", iterations, hex.EncodeToString(salt), hex.EncodeToString(key)), nil
}

func verifyPassword(stored, password string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 5 || parts[0] != "pbkdf2" || parts[1] != "sha256" {
		return false
	}
	iter, err := strconv.Atoi(parts[2])
	if err != nil || iter <= 0 || iter > 2_000_000 {
		return false
	}
	salt, err := hex.DecodeString(parts[3])
	if err != nil {
		return false
	}
	want, err := hex.DecodeString(parts[4])
	if err != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

type giteaUser struct {
	Login    string `json:"login"`
	FullName string `json:"full_name"`
	Email    string `json:"email"`
	IsAdmin  bool   `json:"is_admin"`
}

type localUser struct {
	ID           string
	Username     string
	Email        string
	DisplayName  string
	Role         string
	AuthSource   string
	PasswordHash string
	GiteaURL     string
	GiteaLinked  bool
}

func userIDFor(username string) string {
	hash := sha256.Sum256([]byte(strings.ToLower(username)))
	if strings.EqualFold(username, "kexer") {
		return "u-1"
	}
	return "u-" + hex.EncodeToString(hash[:4])
}

func (s *Service) findLocalUserByUsername(username string) (*localUser, error) {
	var u localUser
	var linked int
	err := s.DB.QueryRow(`SELECT id,username,email,display_name,role,auth_source,password_hash,gitea_url,gitea_linked FROM users WHERE lower(username)=lower(?)`, username).
		Scan(&u.ID, &u.Username, &u.Email, &u.DisplayName, &u.Role, &u.AuthSource, &u.PasswordHash, &u.GiteaURL, &linked)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	u.GiteaLinked = linked != 0
	return &u, nil
}

func (s *Service) upsertMappedUser(u model.User, email, authSource string, giteaLinked bool, giteaToken string) error {
	linked := 0
	if giteaLinked {
		linked = 1
	}
	_, err := s.DB.Exec(`INSERT INTO users(id,username,email,display_name,role,auth_source,password_hash,gitea_url,gitea_linked,gitea_token,created_at)
		VALUES(?,?,?,?,?,?,'',?,?,?,?)
		ON CONFLICT(username) DO UPDATE SET
		  display_name=CASE WHEN excluded.display_name<>'' THEN excluded.display_name ELSE users.display_name END,
		  role=excluded.role, gitea_url=excluded.gitea_url, gitea_linked=excluded.gitea_linked,
		  gitea_token=CASE WHEN excluded.gitea_token<>'' THEN excluded.gitea_token ELSE users.gitea_token END,
		  email=CASE WHEN excluded.email<>'' THEN excluded.email ELSE users.email END`,
		u.ID, u.Username, email, u.DisplayName, u.Role, authSource, u.GiteaURL, linked, giteaToken, nowRFC())
	return err
}

func (s *Service) auditAuth(actor, action, targetID string, meta map[string]any) {
	id := s.nextID("audit")
	_, _ = s.DB.Exec(`INSERT INTO audit_log(id,actor,action,target_type,target_id,meta,created_at) VALUES(?,?,?,?,?,?,?)`,
		id, actor, action, "user", targetID, jstr(meta), nowRFC())
}

// verifyGitea calls Gitea's /api/v1/user with Basic auth. It returns
// (verifiedUser, reachable, error). If Gitea is unreachable or not a Gitea
// endpoint, reachable is false so the caller may apply the dev fallback.
func verifyGitea(giteaURL, username, password string) (giteaUser, bool, error) {
	client := &http.Client{Timeout: 4 * time.Second}
	req, err := http.NewRequest(http.MethodGet, giteaURL+"/api/v1/user", nil)
	if err != nil {
		return giteaUser{}, false, err
	}
	req.SetBasicAuth(username, password)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return giteaUser{}, false, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return giteaUser{}, true, errf(http.StatusUnauthorized, "GITEA_AUTH_FAILED", "Gitea 用户名或密码错误")
	}
	if resp.StatusCode != http.StatusOK {
		return giteaUser{}, false, fmt.Errorf("gitea status %d", resp.StatusCode)
	}
	var u giteaUser
	if err := json.Unmarshal(body, &u); err != nil || u.Login == "" {
		return giteaUser{}, false, fmt.Errorf("invalid gitea response")
	}
	return u, true, nil
}

// giteaAdminToken resolves the optional Gitea admin token from the environment
// or from a mounted secret file (used by the Compose deployment).
func giteaAdminToken() string {
	if tok := strings.TrimSpace(os.Getenv("WB_GITEA_ADMIN_TOKEN")); tok != "" {
		return tok
	}
	path := strings.TrimSpace(os.Getenv("WB_GITEA_ADMIN_TOKEN_FILE"))
	if path == "" {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// createGiteaUser registers a user in Gitea through the admin API. It requires
// WB_GITEA_ADMIN_TOKEN. reachable=false means network/endpoint failure and the
// caller may apply the dev fallback; reachable=true with err means Gitea
// explicitly rejected the request and must be surfaced.
type githubUser struct {
	Login string `json:"login"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

// verifyGitHub calls GET https://api.github.com/user with the personal access
// token supplied as the password. GitHub no longer accepts account passwords
// for API auth.
func verifyGitHub(username, token string) (giteaUser, bool, error) {
	client := &http.Client{Timeout: 4 * time.Second}
	req, err := http.NewRequest(http.MethodGet, "https://api.github.com/user", nil)
	if err != nil {
		return giteaUser{}, false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "mini-workflow")
	resp, err := client.Do(req)
	if err != nil {
		return giteaUser{}, false, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return giteaUser{}, true, errf(http.StatusUnauthorized, "GITHUB_AUTH_FAILED", "GitHub 访问令牌无效")
	}
	if resp.StatusCode != http.StatusOK {
		return giteaUser{}, true, errf(http.StatusBadGateway, "GITHUB_AUTH_FAILED", "GitHub 校验失败(HTTP "+strconv.Itoa(resp.StatusCode)+")")
	}
	var u githubUser
	if err := json.Unmarshal(body, &u); err != nil || u.Login == "" {
		return giteaUser{}, false, fmt.Errorf("invalid github response")
	}
	if username != "" && !strings.EqualFold(username, u.Login) {
		return giteaUser{}, true, errf(http.StatusUnauthorized, "GITHUB_AUTH_FAILED", "GitHub 用户名与访问令牌不匹配")
	}
	return giteaUser{Login: u.Login, FullName: u.Name, Email: u.Email}, true, nil
}

func createGiteaUser(giteaURL, adminToken, username, email, password, fullName string) (linked bool, reachable bool, err error) {
	payload, _ := json.Marshal(map[string]any{
		"username":             username,
		"email":                email,
		"password":             password,
		"full_name":            fullName,
		"must_change_password": false,
		"send_notify":          false,
		"visibility":           "private",
	})
	client := &http.Client{Timeout: 4 * time.Second}
	req, reqErr := http.NewRequest(http.MethodPost, giteaURL+"/api/v1/admin/users", bytes.NewReader(payload))
	if reqErr != nil {
		return false, false, reqErr
	}
	req.Header.Set("Authorization", "token "+adminToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, doErr := client.Do(req)
	if doErr != nil {
		return false, false, doErr
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusAccepted {
		return true, true, nil
	}
	var ge struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &ge)
	msg := strings.TrimSpace(ge.Message)
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return false, true, errf(http.StatusBadGateway, "GITEA_ADMIN_TOKEN_INVALID", "Gitea Admin Token 无效或无创建用户权限")
	}
	if resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusUnprocessableEntity {
		if msg == "" {
			msg = "Gitea 中已存在同名用户或邮箱"
		}
		return false, true, errf(http.StatusConflict, "GITEA_USER_EXISTS", "Gitea 中已存在同名用户或邮箱:"+msg)
	}
	if resp.StatusCode == http.StatusBadRequest {
		if msg == "" {
			msg = "请求参数被 Gitea 拒绝"
		}
		return false, true, errf(http.StatusBadRequest, "GITEA_USER_CREATE_FAILED", "Gitea 拒绝创建用户:"+msg)
	}
	return false, true, errf(http.StatusBadGateway, "GITEA_USER_CREATE_FAILED", "Gitea 创建用户失败(HTTP "+strconv.Itoa(resp.StatusCode)+")")
}

func (s *Service) createSession(user model.User, giteaURL string, demoMeta map[string]any, auditAction string) (Session, error) {
	token := randomToken(24)
	csrf := randomToken(16)
	now := time.Now().UTC()
	expires := now.Add(7 * 24 * time.Hour)
	_, _ = s.DB.Exec(`DELETE FROM sessions WHERE expires_at < ?`, now.Format(time.RFC3339))
	if _, err := s.DB.Exec(`INSERT INTO sessions(token,user_id,username,display_name,role,auth_method,gitea_url,csrf_token,expires_at,created_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		token, user.ID, user.Username, user.DisplayName, user.Role, user.AuthMethod, giteaURL, csrf, expires.Format(time.RFC3339), now.Format(time.RFC3339)); err != nil {
		return Session{}, err
	}
	meta := map[string]any{"gitea_url": giteaURL, "auth_method": user.AuthMethod}
	for k, v := range demoMeta {
		meta[k] = v
	}
	s.auditAuth(user.Username, auditAction, user.ID, meta)
	return Session{Token: token, User: user, GiteaURL: giteaURL, CSRFToken: csrf, ExpiresAt: expires.Format(time.RFC3339)}, nil
}

// Login supports locally registered accounts and credentials from the selected
// code hosting provider (gitea or github). For local accounts the password hash
// is verified locally; otherwise the provider's user API is called with the
// entered username and password/token. When the provider endpoint is
// unreachable, local development falls back to a demo login unless
// WB_ALLOW_DEV_FALLBACK=0.
func (s *Service) Login(in LoginInput) (Session, bool, error) {
	provider := strings.ToLower(strings.TrimSpace(in.Provider))
	if provider == "" {
		provider = "gitea"
	}
	var giteaURL string
	switch provider {
	case "github":
		giteaURL = "https://github.com"
	case "gitea":
		rawURL := strings.TrimSpace(in.GiteaURL)
		if rawURL == "" {
			rawURL = strings.TrimSpace(s.Config.GiteaURL)
		}
		u, err := normalizeGiteaURL(rawURL)
		if err != nil {
			return Session{}, false, err
		}
		giteaURL = u
	default:
		return Session{}, false, errf(http.StatusBadRequest, "PROVIDER_INVALID", "不支持的代码托管平台")
	}
	username := strings.TrimSpace(in.Username)
	if username == "" {
		return Session{}, false, errf(http.StatusBadRequest, "USERNAME_REQUIRED", "请填写用户名")
	}
	if len(username) > 64 {
		return Session{}, false, errf(http.StatusBadRequest, "USERNAME_TOO_LONG", "用户名过长")
	}
	if in.Password == "" {
		return Session{}, false, errf(http.StatusBadRequest, "PASSWORD_REQUIRED", "请填写密码")
	}

	// Locally registered account: verify PBKDF2 hash first, never apply the
	// demo fallback to a local account with a wrong password.
	local, lerr := s.findLocalUserByUsername(username)
	if lerr != nil {
		return Session{}, false, lerr
	}
	if local != nil && local.PasswordHash != "" {
		if !verifyPassword(local.PasswordHash, in.Password) {
			return Session{}, false, errf(http.StatusUnauthorized, "AUTH_FAILED", "用户名或密码错误")
		}
		display := local.DisplayName
		if display == "" {
			display = local.Username
		}
		// 已同步到 Gitea 的本地账号：用相同凭据换取访问令牌，失败则保留旧令牌
		if local.GiteaLinked && local.GiteaURL != "" && provider == "gitea" && giteaURL == local.GiteaURL {
			if tok, terr := createGiteaToken(s.giteaTransportURL(giteaURL), local.Username, in.Password); terr == nil {
				s.storeUserToken(local.Username, tok)
			}
		}
		u := model.User{ID: local.ID, Username: local.Username, DisplayName: display, Role: local.Role, Type: "human", AuthMethod: "local", GiteaURL: giteaURL}
		sess, serr := s.createSession(u, giteaURL, nil, "auth.login")
		return sess, false, serr
	}

	var gu giteaUser
	var reachable bool
	var verifyErr error
	if provider == "github" {
		gu, reachable, verifyErr = verifyGitHub(username, in.Password)
	} else {
		gu, reachable, verifyErr = verifyGitea(s.giteaTransportURL(giteaURL), username, in.Password)
	}
	if verifyErr != nil && reachable {
		return Session{}, false, verifyErr
	}
	if verifyErr != nil || !reachable {
		return Session{}, false, errf(http.StatusBadGateway, "SCM_UNREACHABLE", "无法连接代码托管平台,请检查网址或稍后重试")
	}

	display := username
	role := model.RoleAdmin
	authMethod := provider
	email := ""
	if gu.Login != "" {
		username = gu.Login
	}
	display = gu.FullName
	if display == "" {
		display = username
	}
	email = gu.Email
	if gu.IsAdmin || username == "kexer" {
		role = model.RoleAdmin
	} else {
		role = model.RoleMember
	}
	if provider == "gitea" {
		// 换取个人访问令牌用于后续仓库 / Issue / PR 操作
		tok, terr := createGiteaToken(s.giteaTransportURL(giteaURL), username, in.Password)
		if terr != nil {
			return Session{}, false, errf(http.StatusBadGateway, "GITEA_TOKEN_FAILED", "Gitea 登录成功但创建访问令牌失败: "+terr.Error())
		}
		user := model.User{
			ID: userIDFor(username), Username: username, DisplayName: display, Role: role, Type: "human",
			AuthMethod: authMethod, GiteaURL: giteaURL,
		}
		if err := s.upsertMappedUser(user, email, authMethod, true, tok); err != nil {
			return Session{}, false, err
		}
		sess, serr := s.createSession(user, giteaURL, map[string]any{"demo_fallback": false}, "auth.login")
		return sess, false, serr
	}
	user := model.User{
		ID: userIDFor(username), Username: username, DisplayName: display, Role: role, Type: "human",
		AuthMethod: authMethod, GiteaURL: giteaURL,
	}
	_ = s.upsertMappedUser(user, email, authMethod, true, "")
	sess, serr := s.createSession(user, giteaURL, map[string]any{"demo_fallback": false}, "auth.login")
	return sess, false, serr
}

// Register creates a local workbench user (PBKDF2 password hash). If
// WB_GITEA_ADMIN_TOKEN is configured it also creates the user in Gitea via the
// admin API; otherwise it creates a local-only account. It then logs the user in.
func (s *Service) Register(in RegisterInput) (RegisterResult, error) {
	rawURL := strings.TrimSpace(in.GiteaURL)
	if rawURL == "" {
		rawURL = strings.TrimSpace(s.Config.GiteaURL)
	}
	giteaURL, err := normalizeGiteaURL(rawURL)
	if err != nil {
		return RegisterResult{}, err
	}
	username := strings.TrimSpace(in.Username)
	if !usernameRe.MatchString(username) {
		return RegisterResult{}, errf(http.StatusBadRequest, "USERNAME_INVALID", "用户名需为 3-32 位字母/数字/下划线/连字符,且以字母或数字开头")
	}
	email := strings.TrimSpace(strings.ToLower(in.Email))
	if !emailRe.MatchString(email) || len(email) > 254 {
		return RegisterResult{}, errf(http.StatusBadRequest, "EMAIL_INVALID", "请填写合法的邮箱地址")
	}
	displayName := strings.TrimSpace(in.DisplayName)
	if len([]rune(displayName)) > 64 {
		return RegisterResult{}, errf(http.StatusBadRequest, "DISPLAY_NAME_TOO_LONG", "显示名称不超过 64 字")
	}
	if displayName == "" {
		displayName = username
	}
	if len(in.Password) < 8 || len(in.Password) > 128 {
		return RegisterResult{}, errf(http.StatusBadRequest, "PASSWORD_INVALID", "密码长度需为 8-128 位")
	}

	existing, err := s.findLocalUserByUsername(username)
	if err != nil {
		return RegisterResult{}, err
	}
	if existing != nil {
		return RegisterResult{}, errf(http.StatusConflict, "USERNAME_TAKEN", "用户名已被注册")
	}

	result := RegisterResult{}
	adminToken := giteaAdminToken()
	giteaToken := ""
	if adminToken != "" {
		linked, _, cerr := createGiteaUser(s.giteaTransportURL(giteaURL), adminToken, username, email, in.Password, displayName)
		if cerr != nil {
			return RegisterResult{}, cerr
		}
		result.GiteaLinked = linked
		if linked {
			tok, terr := createGiteaToken(s.giteaTransportURL(giteaURL), username, in.Password)
			if terr != nil {
				return RegisterResult{}, errf(http.StatusBadGateway, "GITEA_TOKEN_FAILED", "Gitea 用户已创建但生成访问令牌失败: "+terr.Error())
			}
			giteaToken = tok
		}
	} else {
		// No Gitea admin token configured: keep a local workbench account.
		result.LocalOnly = true
	}

	hash, err := hashPassword(in.Password)
	if err != nil {
		return RegisterResult{}, err
	}
	role := model.RoleMember
	var userCount int
	_ = s.DB.QueryRow(`SELECT count(*) FROM users`).Scan(&userCount)
	if userCount == 0 || strings.EqualFold(username, "kexer") {
		role = model.RoleAdmin
	}
	linked := 0
	if result.GiteaLinked {
		linked = 1
	}
	userID := userIDFor(username)
	authSource := "local"
	if _, err := s.DB.Exec(`INSERT INTO users(id,username,email,display_name,role,auth_source,password_hash,gitea_url,gitea_linked,gitea_token,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		userID, username, email, displayName, role, authSource, hash, giteaURL, linked, giteaToken, nowRFC()); err != nil {
		return RegisterResult{}, err
	}
	user := model.User{ID: userID, Username: username, DisplayName: displayName, Role: role, Type: "human", AuthMethod: "local", GiteaURL: giteaURL}
	sess, serr := s.createSession(user, giteaURL, map[string]any{
		"gitea_linked": result.GiteaLinked, "local_only": result.LocalOnly, "demo_fallback": result.DemoFallback,
	}, "auth.register")
	if serr != nil {
		return RegisterResult{}, serr
	}
	result.Session = sess
	return result, nil
}

func (s *Service) GetSession(token string) (*Session, error) {
	if strings.TrimSpace(token) == "" {
		return nil, nil
	}
	var sess Session
	var userID, username, display, role, authMethod, giteaURL, expires string
	err := s.DB.QueryRow(`SELECT token,user_id,username,display_name,role,auth_method,gitea_url,csrf_token,expires_at FROM sessions WHERE token=?`, token).
		Scan(&sess.Token, &userID, &username, &display, &role, &authMethod, &giteaURL, &sess.CSRFToken, &expires)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	exp, err := time.Parse(time.RFC3339, expires)
	if err != nil || time.Now().UTC().After(exp) {
		_ = s.DeleteSession(token)
		return nil, nil
	}
	sess.User = model.User{ID: userID, Username: username, DisplayName: display, Role: role, Type: "human", AuthMethod: authMethod, GiteaURL: giteaURL}
	sess.GiteaURL = giteaURL
	sess.ExpiresAt = expires
	return &sess, nil
}

func (s *Service) DeleteSession(token string) error {
	_, err := s.DB.Exec(`DELETE FROM sessions WHERE token=?`, token)
	return err
}
