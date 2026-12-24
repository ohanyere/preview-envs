package render

import (
	"strings"
	"testing"
)

func TestDNSName(t *testing.T) {
	for _, tt := range []struct {
		repo       string
		pr         int64
		task, want string
	}{
		{"Team/Repo", 22, "", "pr-team-repo-22"},
		{"abc", 0, "fix-A_2", "task-fix-a-2"},
		{"service", 5, "", "pr-service-5"},
	} {
		if name := dnsName(tt.repo, tt.pr, tt.task); name != tt.want {
			t.Errorf("got %q want %q", name, tt.want)
		}
	}
	repo := strings.Repeat("a", 90)
	first := dnsName(repo, 1, "")
	if len(first) != 63 || first == dnsName(repo, 2, "") || first != dnsName(repo, 1, "") {
		t.Fatal("long names must be stable and distinct")
	}
}
