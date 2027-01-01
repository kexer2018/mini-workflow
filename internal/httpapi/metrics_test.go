package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"mini-workflow/internal/model"
	"mini-workflow/internal/service"
	"mini-workflow/internal/store"
)

func TestMetricsRequiresAdmin(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := service.DefaultConfig()
	cfg.SandboxMode = "process"
	cfg.SandboxWorkspaceRoot = t.TempDir()
	svc := service.New(st, cfg)
	srv := New(svc, "")
	cases := []struct {
		role string
		want int
	}{
		{model.RoleMember, http.StatusForbidden},
		{model.RoleAdmin, http.StatusOK},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/api/metrics", nil)
		scoped := svc.ForRequest(model.User{ID: "u-1", Username: "u", Role: tc.role}, "csrf")
		req = req.WithContext(context.WithValue(req.Context(), svcContextKey{}, scoped))
		rec := httptest.NewRecorder()
		srv.handleMetrics(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("role=%s status=%d want=%d body=%s", tc.role, rec.Code, tc.want, rec.Body.String())
		}
	}
}
