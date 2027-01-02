package service

import (
	"fmt"
	"testing"
)

func TestPaginationNormalization(t *testing.T) {
	page, size, pages := normalizePagination(99, 10, 10, 100, 25)
	if page != 3 || size != 10 || pages != 3 {
		t.Fatalf("got page=%d size=%d pages=%d", page, size, pages)
	}
	page, size, pages = normalizePagination(0, 0, 10, 100, 0)
	if page != 1 || size != 10 || pages != 0 {
		t.Fatalf("empty got page=%d size=%d pages=%d", page, size, pages)
	}
	page, size, pages = normalizePagination(1, 1000, 10, 100, 5)
	if page != 1 || size != 100 || pages != 1 {
		t.Fatalf("clamp got page=%d size=%d pages=%d", page, size, pages)
	}
}

func TestListPullRequestsPage(t *testing.T) {
	svc, st := newHardeningService(t)
	now := "2026-01-02T00:00:00Z"
	if _, err := st.DB.Exec(`INSERT INTO repositories(id,name,full_name,created_at) VALUES('repo-page','repo','org/repo',?)`, now); err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		id := fmt.Sprintf("pr-%02d", i)
		state := "open"
		if i == 11 {
			state = "closed"
		}
		if _, err := st.DB.Exec(`INSERT INTO pull_requests(id,number,repository_id,title,head_ref,base_ref,head_sha,base_sha,state,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, i+1, "repo-page", fmt.Sprintf("PR %d", i), "feat/x", "main", "head", "base", state, now, now); err != nil {
			t.Fatal(err)
		}
	}
	res, err := svc.ListPullRequestsPage("open", "repo-page", "", 2, 10)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 11 || res.TotalPages != 2 || res.Page != 2 || len(res.Items) != 1 {
		t.Fatalf("unexpected page result: total=%d pages=%d page=%d items=%d", res.Total, res.TotalPages, res.Page, len(res.Items))
	}
	if res.Items[0].ID != "pr-00" {
		t.Fatalf("expected oldest open PR on page 2, got %s", res.Items[0].ID)
	}
	clamped, err := svc.ListPullRequestsPage("", "", "", 99, 10)
	if err != nil {
		t.Fatal(err)
	}
	if clamped.Page != 2 || clamped.Total != 12 || len(clamped.Items) != 2 {
		t.Fatalf("unexpected clamped result: %+v", clamped)
	}
	all, err := svc.ListPullRequests("", "", "")
	if err != nil || len(all) != 12 {
		t.Fatalf("legacy all list: len=%d err=%v", len(all), err)
	}
}

func TestListReposPageFiltersAndStats(t *testing.T) {
	svc, st := newHardeningService(t)
	now := "2026-01-02T00:00:00Z"
	for i := range 12 {
		id := fmt.Sprintf("repo-%02d", i)
		name := fmt.Sprintf("svc-%02d", i)
		lang := "go"
		if i >= 8 {
			lang = "ts"
		}
		prCount := 0
		if i%3 == 0 {
			prCount = 1
		}
		issueCount := 0
		if i%4 == 0 {
			issueCount = 2
		}
		if _, err := st.DB.Exec(`INSERT INTO repositories(id,name,full_name,lang,default_branch,branches,issue_count,pr_count,created_at)
			VALUES(?,?,?,?,?,?,?,?,?)`, id, name, "org/"+name, lang, "main", `["main","dev"]`, issueCount, prCount, now); err != nil {
			t.Fatal(err)
		}
	}
	res, err := svc.ListReposPage("", "all", true, false, 2, 10)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 12 || res.Page != 2 || res.TotalPages != 2 || len(res.Items) != 2 {
		t.Fatalf("unexpected repo page: %+v", res)
	}
	if res.Stats.TotalRepos != 12 || res.Stats.BranchCount != 24 || res.Stats.OpenPRCount != 4 {
		t.Fatalf("unexpected stats: %+v", res.Stats)
	}
	filtered, err := svc.ListReposPage("ts", "pr", true, false, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if filtered.Total != 1 || len(filtered.Items) != 1 || filtered.Items[0].ID != "repo-09" {
		t.Fatalf("unexpected repo filter: %+v", filtered)
	}
}

func TestListNotificationsPage(t *testing.T) {
	svc, st := newHardeningService(t)
	now := "2026-01-02T00:00:00Z"
	for i := range 15 {
		read := 1
		if i < 3 {
			read = 0
		}
		if _, err := st.DB.Exec(`INSERT INTO notifications(id,kind,text,route,read,created_at) VALUES(?,?,?,?,?,?)`,
			fmt.Sprintf("n-%02d", i), "system", fmt.Sprintf("notice %d", i), "/runs", read, now); err != nil {
			t.Fatal(err)
		}
	}
	res, err := svc.ListNotificationsPage(false, 2, 10)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 15 || res.TotalPages != 2 || res.Page != 2 || len(res.Items) != 5 || res.UnreadCount != 3 {
		t.Fatalf("unexpected notifications page: %+v", res)
	}
	if res.Items[0].ID != "n-04" {
		t.Fatalf("unexpected order: first on page 2 = %s", res.Items[0].ID)
	}
}

func TestRunsBoardPaged(t *testing.T) {
	svc, st := newHardeningService(t)
	now := "2026-01-02T00:00:00Z"
	insertRun := func(id, status string, hour int) {
		started := fmt.Sprintf("2026-01-02T%02d:00:00Z", hour%24)
		ended := fmt.Sprintf("2026-01-02T%02d:30:00Z", hour%24)
		if _, err := st.DB.Exec(`INSERT INTO agent_runs(id,kind,mode,assistant_key,requester,status,phase,created_at,queued_at,started_at,ended_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, "implement", "normal", "dev", "u", status, "finalize", now, now, started, ended); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 12 {
		insertRun(fmt.Sprintf("term-%02d", i), "succeeded", i)
	}
	for i := range 7 {
		insertRun(fmt.Sprintf("queue-%02d", i), "queued", i)
	}
	for i := range 6 {
		insertRun(fmt.Sprintf("running-%02d", i), "running", i)
	}
	board := svc.RunsBoardPaged(RunBoardQuery{
		RunningPage: 2, RunningPageSize: 5,
		QueuedPage: 1, QueuedPageSize: 5,
		TerminalPage: 2, TerminalPageSize: 10,
	})
	if board.RunningPage.Total != 6 || board.RunningPage.Page != 2 || board.RunningPage.TotalPages != 2 || len(board.Running) != 1 {
		t.Fatalf("unexpected running page: meta=%+v items=%d", board.RunningPage, len(board.Running))
	}
	if board.QueuedPage.Total != 7 || board.QueuedPage.Page != 1 || board.QueuedPage.TotalPages != 2 || len(board.Queued) != 5 {
		t.Fatalf("unexpected queued page: meta=%+v items=%d", board.QueuedPage, len(board.Queued))
	}
	if board.TerminalPage.Total != 12 || board.TerminalPage.Page != 2 || board.TerminalPage.TotalPages != 2 || len(board.Terminal) != 2 {
		t.Fatalf("unexpected terminal page: meta=%+v items=%d", board.TerminalPage, len(board.Terminal))
	}
	if board.Terminal[0].ID != "term-01" || board.Terminal[1].ID != "term-00" {
		t.Fatalf("unexpected terminal order: %+v", board.Terminal)
	}
	legacy := svc.RunsBoard(8)
	if legacy.TerminalPage.Total != 12 || legacy.TerminalPage.PageSize != 8 || len(legacy.Terminal) != 8 {
		t.Fatalf("legacy RunsBoard(8): meta=%+v items=%d", legacy.TerminalPage, len(legacy.Terminal))
	}
}
