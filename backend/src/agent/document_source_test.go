package agent

import (
	"context"
	"encoding/json"
	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
	"strings"
	"testing"
)

func TestCurrentDocumentScope(t *testing.T) {
	for _, v := range []struct{ q, w string }{{"根据《A》，参数？", "A"}, {"请根据《任意资料B》查证，只有《任意资料B》。", "任意资料B"}, {"当前用户问题：\n根据《B》问容量\n\n相关会话记忆：\n根据《A》问价格", "B"}, {"推荐一个手机", ""}, {"根据《A》和《B》比较", ""}} {
		if g := explicitDocumentTitle(v.q); g != v.w {
			t.Fatal(v.q, g)
		}
	}
	raw, err := documentScopedArguments(json.RawMessage(`{"query":"A","document_id":"guessed","product_id":"p_other"}`), "A")
	if err != nil {
		t.Fatal(err)
	}
	var a map[string]any
	json.Unmarshal(raw, &a)
	if a["document_title"] != "A" || a["query"] != "" || a["document_id"] != nil || a["product_id"] != "p_other" {
		t.Fatal(a)
	}
}

// Document scoping does not waive existing run evidence limits.

func TestDocumentEvidenceBudgetMySQL(t *testing.T) {
	db := ragtest.Open(t)
	st := store.NewMySQLStore(db)
	ctx := context.Background()
	_, err := st.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: "m_001", Title: "长文预算资料", Content: strings.Repeat("这是一段完整资料，用于验证指定文档仍保留原预算。", 300)})
	if err != nil {
		t.Fatal(err)
	}
	r := &Runtime{store: st, configs: configcenter.NewMemoryCenter([]domain.AppConfig{{ConfigKey: "retrieval.evidence.max_chars", ConfigValue: "50"}})}
	obs := r.toolSearchKnowledge(ctx, json.RawMessage(`{"document_title":"长文预算资料","query":"","limit":3}`))
	if !obs.OK || obs.Result["document_evidence_partial"] != true || !strings.Contains(observationForModel(obs), `"truncated":true`) {
		t.Fatal(observationForModel(obs))
	}
}
