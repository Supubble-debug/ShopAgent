package agent

import (
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func TestMemorySourceBoundariesIgnoreInventedSummary(t *testing.T) {
	r := &Runtime{}
	q := r.formatQueryWithMemory("macbook pro和air都没有吗", conversationMemory{HasRelevantMemory: true, MemorySummary: "虚构摘要：用户明确不要苹果", UsedRecordIDs: []string{"old"}, Records: []domain.ConversationRecord{{RunID: "old", MessageID: "mold", UserQuery: "也没有macbook pro", FinalAnswer: "用户不要苹果，所以平台没有 MacBook", ProductIDs: []string{"p1", "p2"}, ToolEvidence: []domain.ConversationToolEvidence{{EventID: "evt", RunID: "old", Speaker: "tool", Historical: true}}}}})
	if strings.Contains(q, "虚构摘要") {
		t.Fatal(q)
	}
	for _, want := range []string{`"speaker":"user"`, `"speaker":"assistant"`, "source_message_id=mold", "source_run_id=old", "unverified_historical_claim", "历史工具证据", "库存价格必须本轮重新查询", "macbook pro和air都没有吗"} {
		if !strings.Contains(q, want) {
			t.Fatal(want, q)
		}
	}
}
