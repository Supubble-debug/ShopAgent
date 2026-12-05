package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type rerankAblationVariant struct {
	Name  string `json:"name"`
	Query string `json:"query"`
}

func rerankAblationVariants(original string) []rerankAblationVariant {
	labeled := "召回关键词：运动鞋\n正向约束：{\"terms\":[\"轻便\",\"透气\",\"网面\"]}"
	plain := strings.Replace(labeled, "召回关键词：", "", 1)
	return []rerankAblationVariant{
		{Name: "A_no_original_labeled", Query: labeled},
		{Name: "B_original_labeled", Query: "本轮用户原文：" + original + "\n" + labeled},
		{Name: "C_no_original_plain", Query: plain},
		{Name: "D_original_plain", Query: "本轮用户原文：" + original + "\n" + plain},
	}
}

func rerankAblationCatalog() []domain.ProductCard {
	return []domain.ProductCard{
		{ProductID: "p_race", Name: "轻便透气运动鞋 碳板竞速款", Price: "999.00", CategoryID: "shoes", Tags: []string{"轻便", "透气", "网面"}, SellingPoints: []string{"单只180g", "厚底碳板竞速结构", "面向比赛，外观醒目"}},
		{ProductID: "p_basket", Name: "网面透气运动鞋 篮球款", Price: "459.00", CategoryID: "shoes", SellingPoints: []string{"单只430g", "厚实中帮结构", "篮球场使用"}},
		{ProductID: "p_daily", Name: "日常通勤步行运动鞋", Price: "399.00", CategoryID: "shoes", Tags: []string{"轻便", "透气", "网面", "夏季", "通勤"}, SellingPoints: []string{"单只220g", "适合每天一万步的日常步行", "鞋底轻巧，外观简洁"}},
		{ProductID: "p_casual", Name: "轻便透气运动休闲鞋", Price: "479.00", CategoryID: "shoes", Tags: []string{"轻便", "透气", "网面"}, SellingPoints: []string{"单只260g", "夏季日常短途出行", "大面积彩色图案"}},
		{ProductID: "p_winter", Name: "冬季保暖运动鞋", Price: "299.00", CategoryID: "shoes", SellingPoints: []string{"单只450g", "加绒高帮，厚实鞋底", "冬季保暖"}},
		{ProductID: "p_trail", Name: "防水越野运动鞋", Price: "499.00", CategoryID: "shoes", SellingPoints: []string{"单只390g", "封闭防水鞋面", "厚实防护结构，山地越野"}},
	}
}

func TestRerankAblationChangesOnlyDemandText(t *testing.T) {
	original := "帮我推荐一双运动鞋，预算500元以内，夏天通勤穿，每天步行约一万步，希望轻便透气、外观简洁，品牌不限。"
	v := rerankAblationVariants(original)
	if strings.TrimPrefix(v[1].Query, "本轮用户原文："+original+"\n") != v[0].Query || strings.TrimPrefix(v[3].Query, "本轮用户原文："+original+"\n") != v[2].Query {
		t.Fatal("original-message comparison contains other edits")
	}
	if strings.Replace(v[0].Query, "召回关键词：", "", 1) != v[2].Query || strings.Replace(v[1].Query, "召回关键词：", "", 1) != v[3].Query {
		t.Fatal("prefix comparison contains other edits")
	}
}

// Explicit live opt-in. Eighteen calls maximum: two original user examples,
// 2x2 original/prefix conditions, twice each; two extra synthetic length probes.
// Fixed synthetic documents, order, model, instruction and top_n. No recall,
// requirement extraction, hard filter, business DB access or configuration write.
func TestRerankLiveOriginalAndPrefixAblation(t *testing.T) {
	if os.Getenv("SHOPAGENT_RERANK_ABLATION_LIVE") != "1" {
		t.Skip("explicit live-provider opt-in required")
	}
	out := os.Getenv("SHOPAGENT_RERANK_ABLATION_OUT")
	if out == "" {
		t.Fatal("request/response artifact directory required")
	}
	if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	rc := RuntimeConfigFromEnv()
	center := configcenter.NewNacosCenter("http://127.0.0.1:8848", "", "XZXG_SHOP", "xzxg-shop-app-config.json", configcenter.DefaultConfigs(rc.Models.APIKey))
	values := center.GetMap(ctx)
	client := NewLLMClient(rc.Models)
	catalog := rerankAblationCatalog()
	docs := make([]RerankDocument, 0, len(catalog))
	documentTexts := []string{}
	for _, p := range catalog {
		d := productRerankDocument(p)
		docs = append(docs, RerankDocument{ID: p.ProductID, Text: d})
		documentTexts = append(documentTexts, d)
	}
	config := RerankConfig{BaseURL: values["retrieval.product.rerank.base_url"], APIKey: firstNonEmpty(values["retrieval.product.rerank.api_key"], values["ai.qwen.api_key"], values["ai.api_key"]), Model: firstNonEmpty(values["retrieval.product.rerank.model"], "qwen3-vl-rerank"), TopN: len(docs)}
	if config.APIKey == "" && rc.Models.APIKey == "" {
		t.Fatal("live rerank key unavailable")
	}
	var capturedRequest, capturedResponse json.RawMessage
	var canonicalParameters json.RawMessage
	client.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		var decoded struct {
			Model string `json:"model"`
			Input struct {
				Query     string   `json:"query"`
				Documents []string `json:"documents"`
			} `json:"input"`
			Parameters json.RawMessage `json:"parameters"`
		}
		if err := json.Unmarshal(body, &decoded); err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(documentTexts, decoded.Input.Documents) || decoded.Model != config.Model {
			return nil, fmt.Errorf("model/documents changed across variants")
		}
		if canonicalParameters == nil {
			canonicalParameters = append(json.RawMessage(nil), decoded.Parameters...)
		} else if !bytes.Equal(canonicalParameters, decoded.Parameters) {
			return nil, fmt.Errorf("parameters changed across variants")
		}
		capturedRequest = append(json.RawMessage(nil), body...)
		req.Body = io.NopCloser(bytes.NewReader(body))
		response, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			return nil, err
		}
		responseBody, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
		_ = response.Body.Close()
		if err != nil {
			return nil, err
		}
		capturedResponse = append(json.RawMessage(nil), responseBody...)
		response.Body = io.NopCloser(bytes.NewReader(responseBody))
		return response, nil
	})
	rows := []map[string]any{}
	flush := func() {
		raw, err := json.MarshalIndent(rows, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, "requests-results.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	defer flush()
	cases := []struct{ ID, Original string }{
		{"summer_commute", "帮我找一双适合夏天通勤的运动鞋，不要太厚重。"},
		{"multi_condition", "帮我推荐一双运动鞋，预算500元以内，夏天通勤穿，每天步行约一万步，希望轻便透气、外观简洁，品牌不限。"},
	}
	for repeat := 0; repeat < 2; repeat++ {
		for _, c := range cases {
			variants := rerankAblationVariants(c.Original)
			if c.ID == "multi_condition" {
				padding := strings.Repeat("这是一段专门用于长度测试的占位说明，不增加任何商品选择条件。", 30)
				variants = append(variants, rerankAblationVariant{Name: "E_original_synthetic_padding", Query: strings.Replace(variants[1].Query, c.Original, c.Original+"\n"+padding, 1)})
			}
			for n := range variants {
				index := n
				if repeat == 1 {
					index = len(variants) - 1 - n
				}
				v := variants[index]
				capturedRequest, capturedResponse = nil, nil
				started := time.Now()
				ranking, err := client.Rerank(ctx, config, v.Query, docs)
				if err != nil {
					t.Fatalf("%s %s repeat=%d: %v", c.ID, v.Name, repeat+1, err)
				}
				if len(ranking) != len(docs) {
					t.Fatalf("incomplete ranking: %d/%d", len(ranking), len(docs))
				}
				h := sha256.Sum256(capturedRequest)
				row := map[string]any{"case": c.ID, "variant": v.Name, "repeat": repeat + 1, "original": c.Original, "query_chars": utf8.RuneCountInString(v.Query), "query_bytes": len(v.Query), "model": config.Model, "catalog_kind": "fixed_synthetic", "request": capturedRequest, "response": capturedResponse, "request_sha256": hex.EncodeToString(h[:]), "ranking": ranking, "duration_ms": time.Since(started).Milliseconds()}
				rows = append(rows, row)
				flush()
				t.Logf("%s %s repeat=%d chars=%d top=%s", c.ID, v.Name, repeat+1, utf8.RuneCountInString(v.Query), ranking[0].ID)
			}
		}
	}
}
