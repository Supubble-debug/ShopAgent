package agent

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"
)

var readToolFields = map[string][]string{
	toolSearchProducts:    {"query", "limit", "constraints", "negative", "min_price", "max_price", "rerank_model_enabled", "llm_filter_enabled"},
	toolCheckProductStock: {"targets", "min_price_cents", "max_price_cents"},
	toolSearchImage:       {"file_id", "object_key", "image_url", "limit"},
	toolSearchKnowledge:   {"query", "document_title", "document_id", "product_id", "limit"},
	toolGetCart:           {}, toolListOrders: {"status", "limit"}, toolGetOrder: {"order_id"}, toolPreviewDiscount: {},
	toolListCoupons: {"limit"}, toolListUserCoupons: {"status", "limit"}, toolListPromotions: {"merchant_id", "limit"}, toolListReviews: {"product_id", "limit"},
}

var orderQueryStatuses = []string{"", "pending_payment", "pending_ship", "shipped", "completed", "canceled", "closed_timeout", "refund_requested", "refunded"}
var userCouponQueryStatuses = []string{"", "unused", "used", "expired"}

type readToolArguments struct {
	Query, DocumentTitle, DocumentID, ProductID, OrderID, MerchantID, Status string
	FileID, ObjectKey, ImageURL                                              string
	Limit                                                                    int
	// Negative and price bounds come from the current tool call.
	Constraints, Negative                productSearchArguments
	RerankModelEnabled, LLMFilterEnabled *bool
	StockTargets                         []string
	MinPriceCents, MaxPriceCents         *int64
}

func decodeReadToolArguments(tool string, raw json.RawMessage) (readToolArguments, *toolArgumentError) {
	return decodeReadArguments(tool, raw, true)
}

// Cross-field knowledge scope validation can be deferred until a trusted title
// is applied, but structure, type, presence/null and value checks cannot be waived.
func decodeReadArguments(tool string, raw json.RawMessage, checkCross bool) (readToolArguments, *toolArgumentError) {
	var args readToolArguments
	fields, ok := readToolFields[tool]
	if !ok {
		return args, &toolArgumentError{Code: "invalid_value", Field: "$", Reason: "工具没有读参数契约"}
	}
	allowMissing := tool == toolGetCart || tool == toolPreviewDiscount || tool == toolListOrders || tool == toolListCoupons || tool == toolListUserCoupons || tool == toolListPromotions || tool == toolSearchImage
	o := decodeToolArgumentObject(raw, fields, allowMissing, "")
	if o.err != nil {
		return args, o.err
	}
	defaultLimit, maxLimit := 5, 20
	switch tool {
	case toolSearchProducts:
		args.Query = o.stringField("query", true, "", 1, 1024)
		defaultLimit, maxLimit = 5, 10
		args.Constraints = o.productConstraints("constraints")
		args.Negative = o.productConstraints("negative")
		args.MinPriceCents = o.productPriceField("min_price")
		args.MaxPriceCents = o.productPriceField("max_price")
		if args.MinPriceCents != nil && args.MaxPriceCents != nil && *args.MinPriceCents > *args.MaxPriceCents {
			o.fail("invalid_value", "max_price", "价格上限不能低于下限")
		}
		args.RerankModelEnabled = o.boolField("rerank_model_enabled")
		args.LLMFilterEnabled = o.boolField("llm_filter_enabled")
	case toolCheckProductStock:
		if _, exists := o.field("targets", true); exists {
			args.StockTargets = o.stringListField("targets", 4, 128)
			if len(args.StockTargets) == 0 {
				o.fail("invalid_value", "targets", "至少提供一个具体商品、品牌或型号")
			}
			for i, target := range args.StockTargets {
				if len(strings.Fields(target)) > 8 {
					o.fail("invalid_value", fmt.Sprintf("targets[%d]", i), "每个对象最多 8 个词")
				}
			}
		}
		const maxCatalogPriceCents = 9_999_999_999
		args.MinPriceCents = o.int64Field("min_price_cents", false, 0, maxCatalogPriceCents)
		args.MaxPriceCents = o.int64Field("max_price_cents", false, 0, maxCatalogPriceCents)
		if args.MinPriceCents != nil && args.MaxPriceCents != nil && *args.MinPriceCents > *args.MaxPriceCents {
			o.fail("invalid_value", "max_price_cents", "价格上限不能低于下限")
		}
	case toolSearchImage:
		args.FileID = o.stringField("file_id", false, "", 0, 64)
		args.ObjectKey = o.stringField("object_key", false, "", 0, 512)
		args.ImageURL = o.stringField("image_url", false, "", 0, 2048)
		if o.err == nil && args.ImageURL != "" {
			if err := validateImageURL(args.ImageURL); err != nil {
				o.err = err
			}
		}
		defaultLimit, maxLimit = 5, 10
	case toolSearchKnowledge:
		args.Query = o.stringField("query", false, "", 0, 1024)
		args.DocumentTitle = o.stringField("document_title", false, "", 0, 256)
		args.DocumentID = o.stringField("document_id", false, "", 0, 64)
		args.ProductID = o.stringField("product_id", false, "", 0, 64)
		defaultLimit, maxLimit = 3, 8
		if checkCross && args.Query == "" && args.DocumentTitle == "" && args.DocumentID == "" && args.ProductID == "" {
			o.fail("invalid_value", "$", "query 与 document_title/document_id/product_id 至少提供一个非空值；范围查询允许空 query")
		}
	case toolListOrders:
		args.Status = o.stringField("status", false, "", 0, 32)
		if !containsString(orderQueryStatuses, args.Status) {
			o.fail("invalid_value", "status", "订单查询状态仅支持："+strings.Join(orderQueryStatuses, ", "))
		}
		defaultLimit, maxLimit = 5, 10
	case toolGetOrder:
		args.OrderID = o.stringField("order_id", true, "", 1, 64)
	case toolListUserCoupons:
		args.Status = o.stringField("status", false, "", 0, 32)
		if !containsString(userCouponQueryStatuses, args.Status) {
			o.fail("invalid_value", "status", "用户券查询状态仅支持空字符串、unused、used、expired")
		}
	case toolListPromotions:
		args.MerchantID = o.stringField("merchant_id", false, "", 0, 64)
	case toolListReviews:
		args.ProductID = o.stringField("product_id", true, "", 1, 64)
	}
	if containsString(fields, "limit") {
		limit := o.intField("limit", false, 1, int64(maxLimit))
		if limit != nil {
			args.Limit = *limit
		} else if o.err == nil {
			args.Limit = defaultLimit
		}
	}
	if o.err != nil {
		return readToolArguments{}, o.err
	}
	return args, nil
}

func (o *toolArgumentObject) productPriceField(name string) *int64 {
	raw, exists := o.field(name, false)
	if !exists {
		return nil
	}
	if raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
		o.fail("invalid_type", name, "必须是以元为单位的 JSON 数字")
		return nil
	}
	cents, err := productMoneyCents(string(raw))
	if err != nil {
		o.fail("invalid_value", name, "价格必须非负、可精确换算为整数分，且在 int64 范围内")
		return nil
	}
	return &cents
}

func (o *toolArgumentObject) productConstraints(name string) productSearchArguments {
	raw, exists := o.field(name, false)
	if !exists {
		return productSearchArguments{}
	}
	fields := []string{"brands", "terms", "categories"}
	if name == "negative" {
		fields = append(fields, "features")
	}
	child := decodeToolArgumentObject(raw, fields, false, name)
	result := productSearchArguments{}
	if child.err == nil {
		result.Brands = child.stringListField("brands", 20, 64)
		result.Terms = child.stringListField("terms", 20, 128)
		result.Categories = child.stringListField("categories", 20, 128)
		if name == "negative" {
			result.Features = child.stringListField("features", 20, 128)
		}
	}
	if child.err != nil {
		o.err = child.err
	}
	return result
}

func (o *toolArgumentObject) stringListField(name string, maxItems, maxChars int) []string {
	raw, exists := o.field(name, false)
	if !exists {
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		o.fail("invalid_type", name, "必须是字符串数组")
		return nil
	}
	if len(items) > maxItems {
		o.fail("invalid_value", name, fmt.Sprintf("数组最多 %d 项", maxItems))
		return nil
	}
	values := make([]string, 0, len(items))
	for i, item := range items {
		field := fmt.Sprintf("%s[%d]", name, i)
		if string(item) == "null" {
			o.fail("null_not_allowed", field, "数组元素不能为 null")
			return nil
		}
		var value string
		if err := json.Unmarshal(item, &value); err != nil {
			o.fail("invalid_type", field, "数组元素必须是字符串")
			return nil
		}
		value = strings.TrimSpace(value)
		if length := utf8.RuneCountInString(value); length == 0 || length > maxChars {
			o.fail("invalid_value", field, fmt.Sprintf("元素去除首尾空白后必须为 1..%d 字符", maxChars))
			return nil
		}
		values = append(values, value)
	}
	return values
}

func validateImageURL(value string) *toolArgumentError {
	invalid := func(reason string) *toolArgumentError {
		return &toolArgumentError{Code: "invalid_value", Field: "image_url", Reason: reason}
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return invalid("必须提供合法 http(s) 图片 URL 或 API 文件路径")
	}
	apiID := fileIDFromAPIFileURL(value)
	if parsed.IsAbs() {
		if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
			return invalid("图片 URL 必须为带 host 的 http(s) URL")
		}
	} else if !strings.HasPrefix(parsed.Path, "/api/v1/files/") || parsed.Host != "" || apiID == "" {
		return invalid("相对图片 URL 只接受 /api/v1/files/file_... 路径")
	}
	if strings.Contains(parsed.Path, "/api/v1/files/") && (apiID == "" || utf8.RuneCountInString(apiID) > 64) {
		return invalid("API 文件 URL 必须包含不超过 64 字符的 file_... 文件 ID")
	}
	return nil
}

func resolveReadImageSource(args readToolArguments, attachments []imageToolSource) (readToolArguments, *toolArgumentError) {
	// Explicit fields were all validated, including ones hidden by source priority.
	normalizeImageToolSource(&args.FileID, &args.ObjectKey, &args.ImageURL)
	if args.FileID != "" || args.ObjectKey != "" || args.ImageURL != "" {
		return args, nil
	}
	for _, source := range attachments {
		if source.FileID == "" && source.ObjectKey == "" && source.ImageURL == "" {
			continue
		}
		// Validate the selected attachment with exactly the same field contract.
		raw, _ := json.Marshal(map[string]any{"file_id": source.FileID, "object_key": source.ObjectKey, "image_url": source.ImageURL, "limit": args.Limit})
		candidate, err := decodeReadToolArguments(toolSearchImage, raw)
		if err != nil {
			return readToolArguments{}, err
		}
		normalizeImageToolSource(&candidate.FileID, &candidate.ObjectKey, &candidate.ImageURL)
		return candidate, nil
	}
	return readToolArguments{}, &toolArgumentError{Code: "missing_field", Field: "$", Reason: "必须提供 file_id/object_key/image_url 或可用图片附件"}
}
