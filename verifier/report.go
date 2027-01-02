package verifier

import (
	"fmt"
	"strings"
	"time"

	"github.com/lin9527ya/blade/db"
)

// RenderVerificationNote renders a concise deterministic Markdown verification
// section appended to a finding's report upon independent verification.
func RenderVerificationNote(finding *db.DBFinding, verifiedBy, reason, artifactSHA, preview string) string {
	var b strings.Builder
	b.WriteString("## 独立核验存证（PROVEN）\n\n")
	fmt.Fprintf(&b, "- **核验来源**：`%s`\n", verifiedBy)
	fmt.Fprintf(&b, "- **核验时间**：%s\n", time.Now().UTC().Format(time.RFC3339))
	if strings.TrimSpace(reason) != "" {
		fmt.Fprintf(&b, "- **核验依据**：%s\n", strings.TrimSpace(reason))
	}
	if strings.TrimSpace(artifactSHA) != "" {
		fmt.Fprintf(&b, "- **不可变存证 SHA-256**：`%s`\n", strings.TrimSpace(artifactSHA))
	}
	if strings.TrimSpace(preview) != "" {
		b.WriteString("\n### 新鲜重放响应预览\n\n```text\n")
		if len(preview) > 1024 {
			preview = preview[:1024] + "\n...(truncated)"
		}
		b.WriteString(preview)
		b.WriteString("\n```\n")
	}
	return b.String()
}
