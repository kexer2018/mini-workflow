package service

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mini-workflow/internal/model"
	"mini-workflow/internal/store"
)

// fakeIssueGitea serves the Gitea issue endpoints used by issue creation and
// counts POST /issues calls so tests can assert duplicates are not created.
type fakeIssueGitea struct {
	mu        sync.Mutex
	issues    []giteaIssue
	created   int
	lastTitle string
	lastBody  string
	nextID    int64
	nextNum   int
	srv       *httptest.Server
}

func newFakeIssueGitea(t *testing.T, issues ...giteaIssue) *fakeIssueGitea {
	t.Helper()
	f := &fakeIssueGitea{issues: issues, nextID: 100}
	for _, iss := range issues {
		if iss.Number >= f.nextNum {
			f.nextNum = iss.Number
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/org/repo/issues", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			f.mu.Lock()
			out := append([]giteaIssue(nil), f.issues...)
			f.mu.Unlock()
			if r.URL.Query().Get("page") != "" && r.URL.Query().Get("page") != "1" {
				out = []giteaIssue{}
			}
			_ = json.NewEncoder(w).Encode(out)
		case http.MethodPost:
			var in struct {
				Title string `json:"title"`
				Body  string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			f.mu.Lock()
			f.created++
			f.lastTitle, f.lastBody = in.Title, in.Body
			f.nextID++
			f.nextNum++
			issue := giteaIssue{ID: f.nextID, Number: f.nextNum, State: "open", Title: in.Title, Body: in.Body}
			f.issues = append(f.issues, issue)
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(issue)
		default:
			http.NotFound(w, r)
		}
	})
	mux.HandleFunc("/api/v1/user/repos", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIssueGitea) createdCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.created
}

func seedBindingFixture(t *testing.T, svc *Service, giteaURL string) {
	t.Helper()
	now := nowRFC()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := svc.DB.Exec(q, args...); err != nil {
			t.Fatalf("exec failed: %v", err)
		}
	}
	exec(`INSERT INTO users(id,username,email,display_name,role,auth_source,password_hash,gitea_url,gitea_linked,gitea_token,created_at)
		VALUES('u-1','zhangxiao','z@example.com','zhangxiao','member','local','',?,'1','test-token',?)`, giteaURL, now)
	exec(`INSERT INTO requirements(id,title,body_md,author_id,author_name,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		"req-test", "R", "", "u-1", "zhangxiao", "open", now, now)
	exec(`INSERT INTO repositories(id,name,full_name,gitea_url,created_at) VALUES(?,?,?,?,?)`,
		"repo-1", "repo", "org/repo", giteaURL, now)
	exec(`INSERT INTO tasks(id,requirement_id,title,summary,body_md,status,source,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		"task-1", "req-test", "T", "S", "", "draft", "ai", now, now)
}

func waitBindingState(t *testing.T, svc *Service, bindingID, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var state string
		if err := svc.DB.QueryRow(`SELECT issue_state FROM task_bindings WHERE id=?`, bindingID).Scan(&state); err == nil && state == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	var state string
	_ = svc.DB.QueryRow(`SELECT issue_state FROM task_bindings WHERE id=?`, bindingID).Scan(&state)
	t.Fatalf("binding %s state=%q, want %q", bindingID, state, want)
}

func TestCompleteIssueCreationReusesExistingIssue(t *testing.T) {
	legacy := "说明\n\n---\n需求: R (req-test)\n任务: task-1\n由 Mini Workflow 创建"
	f := newFakeIssueGitea(t, giteaIssue{ID: 9, Number: 4, State: "open", Title: "T", Body: legacy})
	svc, st := newHardeningService(t)
	seedBindingFixture(t, svc, f.srv.URL)
	if _, err := st.DB.Exec(`INSERT INTO task_bindings(id,task_id,repository_id,issue_state,created_at) VALUES('b-1','task-1','repo-1','creating',?)`, nowRFC()); err != nil {
		t.Fatal(err)
	}
	svc.completeIssueCreation("req-test", []createdBinding{{ID: "b-1", TaskID: "task-1", RepoID: "repo-1"}}, "zhangxiao")
	if f.createdCount() != 0 {
		t.Fatalf("existing issue must be reused, create calls=%d", f.createdCount())
	}
	var issueNo int
	var state string
	if err := st.DB.QueryRow(`SELECT issue_number,issue_state FROM task_bindings WHERE id='b-1'`).Scan(&issueNo, &state); err != nil {
		t.Fatal(err)
	}
	if issueNo != 4 || state != model.IssueOpen {
		t.Fatalf("binding not attached to existing issue: number=%d state=%s", issueNo, state)
	}

	// A fresh task with no matching issue still creates exactly one issue and
	// embeds the idempotency marker for future rebinds.
	if _, err := st.DB.Exec(`INSERT INTO tasks(id,requirement_id,title,summary,body_md,status,source,created_at,updated_at) VALUES('task-2','req-test','T2','S','','draft','ai',?,?)`, nowRFC(), nowRFC()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`INSERT INTO task_bindings(id,task_id,repository_id,issue_state,created_at) VALUES('b-2','task-2','repo-1','creating',?)`, nowRFC()); err != nil {
		t.Fatal(err)
	}
	svc.completeIssueCreation("req-test", []createdBinding{{ID: "b-2", TaskID: "task-2", RepoID: "repo-1"}}, "zhangxiao")
	if f.createdCount() != 1 {
		t.Fatalf("expected one issue creation, got %d", f.createdCount())
	}
	if !strings.Contains(f.lastBody, taskIssueMarker("req-test", "task-2")) {
		t.Fatalf("created issue body missing marker: %q", f.lastBody)
	}
	if err := st.DB.QueryRow(`SELECT issue_number FROM task_bindings WHERE id='b-2'`).Scan(&issueNo); err != nil || issueNo != 5 {
		t.Fatalf("new binding issue number=%d err=%v", issueNo, err)
	}
}

func TestConfirmBindingsSerializesDuplicateRequests(t *testing.T) {
	f := newFakeIssueGitea(t)
	svc, st := newHardeningService(t)
	seedBindingFixture(t, svc, f.srv.URL)
	actor := svc.ForRequest(model.User{ID: "u-1", Username: "zhangxiao", Role: model.RoleMember}, "csrf")

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = actor.ConfirmBindings("req-test", []BindingConfirmItem{{TaskID: "task-1", RepositoryIDs: []string{"repo-1"}}})
		}(i)
	}
	wg.Wait()
	okCount := 0
	for _, err := range errs {
		if err == nil {
			okCount++
		}
	}
	if okCount != 1 {
		t.Fatalf("concurrent confirm must create exactly one binding, okCount=%d errs=%v", okCount, errs)
	}
	var bindings int
	if err := st.DB.QueryRow(`SELECT count(*) FROM task_bindings WHERE task_id='task-1'`).Scan(&bindings); err != nil || bindings != 1 {
		t.Fatalf("binding count=%d err=%v, want 1", bindings, err)
	}
	var bindingID string
	_ = st.DB.QueryRow(`SELECT id FROM task_bindings WHERE task_id='task-1'`).Scan(&bindingID)
	waitBindingState(t, svc, bindingID, model.IssueOpen)
	if f.createdCount() != 1 {
		t.Fatalf("duplicate confirm created %d Gitea issues, want 1", f.createdCount())
	}

	// Re-confirming the same repository is a no-op; switching repository stays locked.
	if _, err := actor.ConfirmBindings("req-test", []BindingConfirmItem{{TaskID: "task-1", RepositoryIDs: []string{"repo-1"}}}); err == nil {
		t.Fatal("expected NO_NEW_BINDINGS on re-confirm")
	}
	if _, err := st.DB.Exec(`INSERT INTO repositories(id,name,full_name,gitea_url,created_at) VALUES('repo-2','repo2','org/repo2',?,?)`, f.srv.URL, nowRFC()); err != nil {
		t.Fatal(err)
	}
	_, err := actor.ConfirmBindings("req-test", []BindingConfirmItem{{TaskID: "task-1", RepositoryIDs: []string{"repo-2"}}})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != "TASK_BINDING_LOCKED" {
		t.Fatalf("expected TASK_BINDING_LOCKED, got %v", err)
	}
	if err := st.DB.QueryRow(`SELECT count(*) FROM task_bindings WHERE task_id='task-1'`).Scan(&bindings); err != nil || bindings != 1 {
		t.Fatalf("locked task binding changed: count=%d err=%v", bindings, err)
	}
	if f.createdCount() != 1 {
		t.Fatalf("locked rebind must not create issues: creates=%d", f.createdCount())
	}
}

func TestSyncReposKeepsRepositoryReferencedByBinding(t *testing.T) {
	f := newFakeIssueGitea(t)
	svc, st := newHardeningService(t)
	seedBindingFixture(t, svc, f.srv.URL)
	if _, err := st.DB.Exec(`INSERT INTO task_bindings(id,task_id,repository_id,issue_number,issue_state,created_at) VALUES('b-1','task-1','repo-1',1,'open',?)`, nowRFC()); err != nil {
		t.Fatal(err)
	}
	actor := svc.ForRequest(model.User{ID: "u-1", Username: "zhangxiao", Role: model.RoleMember}, "csrf")
	if err := actor.SyncRepos(); err != nil {
		t.Fatalf("SyncRepos: %v", err)
	}
	var n int
	if err := st.DB.QueryRow(`SELECT count(*) FROM repositories WHERE id='repo-1'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("repository referenced by task_bindings was pruned: n=%d err=%v", n, err)
	}
}

func TestConfirmBindingsRejectsChangingLockedTask(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := DefaultConfig()
	cfg.SandboxMode = "process"
	cfg.SandboxWorkspaceRoot = t.TempDir()
	svc := New(st, cfg)
	now := nowRFC()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := svc.DB.Exec(q, args...); err != nil {
			t.Fatalf("exec failed: %v", err)
		}
	}
	exec(`INSERT INTO requirements(id,title,body_md,author_id,author_name,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		"req-test", "R", "", "u-1", "kexer", "open", now, now)
	exec(`INSERT INTO repositories(id,name,full_name,created_at) VALUES(?,?,?,?)`, "repo-1", "repo-one", "org/repo-one", now)
	exec(`INSERT INTO repositories(id,name,full_name,created_at) VALUES(?,?,?,?)`, "repo-2", "repo-two", "org/repo-two", now)
	exec(`INSERT INTO tasks(id,requirement_id,title,summary,body_md,status,source,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		"task-1", "req-test", "T", "S", "", "draft", "ai", now, now)
	exec(`INSERT INTO task_bindings(id,task_id,repository_id,issue_state,created_at) VALUES(?,?,?,?,?)`,
		"binding-1", "task-1", "repo-1", "creating", now)

	_, err = svc.ConfirmBindings("req-test", []BindingConfirmItem{{TaskID: "task-1", RepositoryIDs: []string{"repo-2"}}})
	if err == nil {
		t.Fatal("expected locked binding error")
	}
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != "TASK_BINDING_LOCKED" || ae.Status != http.StatusConflict {
		t.Fatalf("unexpected error: %v", err)
	}
	var count int
	if err := svc.DB.QueryRow(`SELECT count(*) FROM task_bindings WHERE task_id=?`, "task-1").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("locked task binding changed: count=%d", count)
	}
}
