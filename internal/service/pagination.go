package service

import "mini-workflow/internal/model"

const (
	listDefaultPageSize = 10
	listMaxPageSize     = 100
)

// normalizePagination clamps page/pageSize and computes totalPages. It also
// clamps page to the last page when total > 0 so a stale page number never
// produces an empty result.
func normalizePagination(page, pageSize, defaultSize, maxSize, total int) (int, int, int) {
	if defaultSize <= 0 {
		defaultSize = listDefaultPageSize
	}
	if maxSize <= 0 {
		maxSize = listMaxPageSize
	}
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = defaultSize
	}
	if pageSize > maxSize {
		pageSize = maxSize
	}
	pages := 0
	if total > 0 {
		pages = (total + pageSize - 1) / pageSize
		if page > pages {
			page = pages
		}
	}
	return page, pageSize, pages
}

type PullListResult struct {
	Items      []model.PullRequest `json:"items"`
	Total      int                 `json:"total"`
	Page       int                 `json:"page"`
	PageSize   int                 `json:"page_size"`
	TotalPages int                 `json:"total_pages"`
}

type RepoListStats struct {
	TotalRepos  int `json:"total_repos"`
	BranchCount int `json:"branch_count"`
	OpenPRCount int `json:"open_pr_count"`
}

type RepoListResult struct {
	Items      []model.Repository `json:"items"`
	Total      int                `json:"total"`
	Page       int                `json:"page"`
	PageSize   int                `json:"page_size"`
	TotalPages int                `json:"total_pages"`
	Stats      RepoListStats      `json:"stats"`
}

type NotificationListResult struct {
	Items       []model.Notification `json:"items"`
	UnreadCount int                  `json:"unread_count"`
	Total       int                  `json:"total"`
	Page        int                  `json:"page"`
	PageSize    int                  `json:"page_size"`
	TotalPages  int                  `json:"total_pages"`
}

type SSHKeyListResult struct {
	Items        []model.SSHKey `json:"items"`
	CloneExample string         `json:"clone_example"`
	Total        int            `json:"total"`
	Page         int            `json:"page"`
	PageSize     int            `json:"page_size"`
	TotalPages   int            `json:"total_pages"`
}
