package render

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
)

func dnsName(repo string, pr int64, task string) string {
	raw := fmt.Sprintf("pr-%s-%d", repo, pr)
	if task != "" {
		raw = "task-" + task
	}
	raw = strings.ToLower(raw)
	name := strings.Trim(regexp.MustCompile("[^a-z0-9-]+").ReplaceAllString(raw, "-"), "-")
	if len(name) > 63 {
		digest := sha256.Sum256([]byte(raw))
		return fmt.Sprintf("%s-%x", name[:50], digest[:6])
	}
	return name
}
