package agent

import (
	"context"
	"encoding/json"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"reflect"
	"strings"
	"testing"
)

func TestProductInquiryFiniteGrammarAndNegativeSources(t *testing.T) {
	for _, tc := range []struct {
		text     string
		targets  []string
		negative []string
	}{
		{"也没有macbook pro", []string{"macbook pro"}, nil},
		{"MacBook Pro没有吗", []string{"MacBook Pro"}, nil},
		{"macbook pro和air都没有吗", []string{"macbook pro", "macbook air"}, nil},
		{"不要苹果，推荐电脑", nil, []string{"苹果"}},
		{"我不买苹果，但想知道有没有 MacBook", []string{"MacBook"}, []string{"苹果"}},
		{"你说“不要苹果”，是吗？", nil, nil},
		{"如果不要苹果会怎样", nil, nil},
		{"不要下单，查库存", nil, nil},
		{"取消对苹果的排除", nil, nil},
	} {
		t.Run(tc.text, func(t *testing.T) {
			if got := productInquiryTargets(tc.text); !reflect.DeepEqual(got, tc.targets) {
				t.Fatal(got, tc.targets)
			}
			scope := domain.ProductUserSources{Current: domain.UserMessage{Content: tc.text, MessageID: "m"}}
			got := sortedExclusionValues(effectiveExclusions(exclusionEvents(scope, "r"), nil))
			if strings.Join(got, ",") != strings.Join(tc.negative, ",") {
				t.Fatal(got, tc.negative)
			}
		})
	}
	sources := domain.ProductUserSources{History: []domain.ConversationRecord{{MessageID: "old", RunID: "oldrun", UserQuery: "不要苹果，推荐电脑", FinalAnswer: "用户不要所有电脑"}}, Current: domain.UserMessage{Content: "这次推荐苹果", MessageID: "new"}}
	if got := effectiveExclusions(exclusionEvents(sources, "r"), []string{"Apple 苹果"}); len(got) != 0 {
		t.Fatal("latest correction did not remove preference", got)
	}
	sources.Current.Content = "现在可以考虑 Apple"
	if got := effectiveExclusions(exclusionEvents(sources, "r"), []string{"Apple 苹果"}); len(got) != 0 {
		t.Fatal("catalog alias correction ignored", got)
	}
}

func TestProductPreferenceColloquialCancellation(t *testing.T) {
	for _, tc := range []struct {
		text       string
		clear      bool
		remaining  string
		standalone bool
	}{
		{text: "不限品牌", clear: true, standalone: true},
		{text: "品牌不限。", clear: true, standalone: true},
		{text: "品牌不限了", clear: true, standalone: true},
		{text: "取消排除", clear: true, standalone: true},
		{text: "不用排除品牌了！", clear: true, standalone: true},
		{text: "什么品牌都行", clear: true, standalone: true},
		{text: "什么牌子都可以", clear: true, standalone: true},
		{text: "取消排除，推荐笔记本", clear: true},
		{text: "取消排除，仍然不要苹果", clear: true, remaining: "苹果"},
		{text: "推荐笔记本，预算500元以内，品牌不限", remaining: "Nike,苹果"},
		{text: "不要苹果，什么品牌都行", remaining: "Nike,苹果"},
		{text: "不限品牌的笔记本推荐几款", remaining: "Nike,苹果"},
		{text: "如果没有合适的，取消排除", remaining: "Nike,苹果"},
		{text: "助手说，品牌不限了", remaining: "Nike,苹果"},
		{text: "什么品牌都行吗？", remaining: "Nike,苹果"},
		{text: "取消排除，帮我下单", remaining: "Nike,苹果"},
		{text: "取消排除预算上限", remaining: "Nike,苹果"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			sources := domain.ProductUserSources{
				History: []domain.ConversationRecord{{MessageID: "old", RunID: "old-run", UserQuery: "不要苹果，不要Nike"}},
				Current: domain.UserMessage{MessageID: "current", Content: tc.text},
			}
			events := exclusionEvents(sources, "run")
			clears := 0
			for _, event := range events {
				if event.Action == "clear_all" {
					clears++
					if event.MessageID != sources.Current.MessageID || event.RunID != "run" || event.Speaker != "user" || !strings.Contains(tc.text, event.Quote) || event.Quote == "" {
						t.Fatal("cancellation lost its original user source", event)
					}
				}
			}
			if clears > 1 || (clears == 1) != tc.clear {
				t.Fatal("unexpected cancellation events", events)
			}
			remaining := strings.Join(sortedExclusionValues(effectiveExclusions(events, nil)), ",")
			if remaining != tc.remaining {
				t.Fatalf("remaining exclusions = %q, want %q", remaining, tc.remaining)
			}
			edit := standaloneProductPreferenceEdit(sources.Current, "run")
			if (len(edit) == 1 && edit[0].Action == "clear_all") != tc.standalone {
				t.Fatal("unexpected standalone edit", edit)
			}
		})
	}
}

func TestProductSearchIgnoresUngroundedNegative(t *testing.T) {
	for _, raw := range []string{`{"query":"MacBook","negative":{"brands":["苹果","Apple"]}}`, `{"query":"MacBook","negative":{"terms":["MacBook"]}}`} {
		spy := newReadToolSpy()
		r := readRuntime(spy)
		run := domain.AgentRun{RunID: "r", AccountID: "a"}
		ctx := withProductUserSources(context.Background(), run, domain.UserMessage{MessageID: "m", Content: "也没有macbook pro"}, []domain.ConversationRecord{{RunID: "old", UserQuery: "推荐电脑", FinalAnswer: "用户不要苹果，平台不销售 MacBook"}})
		obs := r.toolSearchProducts(ctx, run, json.RawMessage(raw))
		if !obs.OK || obs.Result["negative_applied"] != false {
			t.Fatal(observationForModel(obs))
		}
		if spy.calls[toolSearchProducts] != 1 {
			t.Fatal("ungrounded filter blocked recall", spy.calls)
		}
	}
}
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
