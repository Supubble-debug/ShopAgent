package agent

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type cartSKUConstraint struct {
	Value string   `json:"value"`
	Keys  []string `json:"keys"`
}
type cartProductFacts struct {
	Product domain.ProductDetail
	SKUs    []domain.ProductSKU
	Found   bool
	Err     error
}
type cartFactsReader struct {
	runtime *Runtime
	cache   map[string]cartProductFacts
}

func (r *cartFactsReader) get(ctx context.Context, id string) cartProductFacts {
	if f, ok := r.cache[id]; ok {
		return f
	}
	f := cartProductFacts{}
	if reader, ok := r.runtime.store.(interface {
		GetCartProduct(context.Context, string) (domain.ProductDetail, []domain.ProductSKU, bool, error)
	}); ok {
		f.Product, f.SKUs, f.Found, f.Err = reader.GetCartProduct(ctx, id)
	} else {
		f.Product, f.Found = r.runtime.store.GetProduct(ctx, id)
		if f.Found {
			f.SKUs = r.runtime.store.ListProductSKUs(ctx, id)
		}
		f.Err = ctx.Err()
	}
	r.cache[id] = f
	return f
}

var cartUnitSpec = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?(?:gb|tb|mb|英寸|cm|mm|ml|l|kg|g)$`)
var cartPhysicalSize = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?(?:英寸|cm|mm)$`)
var cartPlainNumber = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?$`)
var cartLatinPart = regexp.MustCompile(`[a-z][a-z0-9]*`)
var cartCurrentDirective = regexp.MustCompile(`^(?:现在|这次|再)?(?:请|帮我|给我|为我|把|将|往|向|在)`)
var cartPastCommand = regexp.MustCompile(`^(?:我|我们)?(?:刚才|之前|曾经|先前|上次)(?:我|我们)?(?:已经|把|将|加|往|向|给|在)`)
var cartCompletedAdd = regexp.MustCompile(`(?:加入购物车|加到购物车|放进购物车|加购)(?:了|过)[。！!\s]*$`)
var cartBareAdd = regexp.MustCompile(`^(?:请)?(?:给我|帮我|为我)(?:再)?(?:加|添加|加入)(?:\s|[0-9一二两三四五六七八九十]|一台|这个|这款)`)

var cartObjectAdd = regexp.MustCompile(`^(?:请)?(?:把|将).+(?:加|添加)(?:` + cartNumberToken + `)\s*` + cartCountUnits + `[。！!\s]*$`)

func cartAddRequest(q string) bool {
	return looksCartAdd(q) || cartBareAdd.MatchString(strings.TrimSpace(q)) || cartObjectAdd.MatchString(strings.TrimSpace(q))
}

// Joined names are aliases only when adjacent catalog components prove them:
// "Model X" -> "ModelX". This performs no edit-distance correction, and the
// exact joined suffix prevents X from becoming XR or XS.
func cartJoinedName(token, text string) bool {
	if len(token) < 3 {
		return false
	}
	indices := cartLatinPart.FindAllStringIndex(cartNormalize(text), -1)
	text = cartNormalize(text)
	for i := 0; i+1 < len(indices); i++ {
		a, b := indices[i], indices[i+1]
		if strings.TrimSpace(text[a[1]:b[0]]) != "" {
			continue
		}
		if text[a[0]:a[1]]+text[b[0]:b[1]] == token {
			return true
		}
	}
	return false
}
func cartFixedText(p domain.ProductDetail) string {
	text := p.Name + " | " + p.Brand
	for _, attr := range p.Attributes {
		text += " | " + attr.Value + attr.Unit
	}
	return text
}
func cartSpecKind(value string) string {
	value = strings.ToLower(value)
	switch {
	case containsAny(value, []string{"内存", "运存", "ram"}):
		return "ram"
	case containsAny(value, []string{"存储", "硬盘", "容量", "storage", "rom"}):
		return "storage"
	case containsAny(value, []string{"颜色", "color", "colour"}):
		return "color"
	case containsAny(value, []string{"芯片", "处理器", "cpu", "processor"}):
		return "processor"
	case containsAny(value, []string{"尺寸", "屏幕", "size", "screen"}):
		return "size"
	}
	return value
}
func cartSpecHint(q, token string) string {
	q = cartNormalize(q)
	where := strings.Index(q, cartNormalize(token))
	if where < 0 {
		return ""
	}
	before := []rune(q[:where])
	if len(before) > 6 {
		before = before[len(before)-6:]
	}
	for _, label := range []string{"内存", "运存", "存储", "硬盘", "容量", "颜色", "芯片", "处理器", "尺寸", "屏幕", "ram", "storage", "color"} {
		if strings.HasSuffix(strings.TrimSpace(string(before)), label) {
			return cartSpecKind(label)
		}
	}
	return ""
}
func cartHasUnit(value string) bool { return cartUnitSpec.MatchString(cartCompact(value)) }
func cartSameUnit(a, b string) bool {
	unit := func(v string) string {
		return strings.TrimLeftFunc(cartCompact(v), func(r rune) bool { return unicode.IsNumber(r) || r == '.' })
	}
	x, y := unit(a), unit(b)
	return x != "" && (x == y || ((x == "gb" || x == "tb") && (y == "gb" || y == "tb")))
}
func cartSpecAnalysis(q string, tokens []string, p domain.ProductDetail, skus []domain.ProductSKU) ([]cartSKUConstraint, []string) {
	constraints := []cartSKUConstraint{}
	conflicts := []string{}
	fixed := cartFixedText(p)
	for _, token := range tokens {
		keys := []string{}
		hint := cartSpecHint(q, token)
		identity := cartMatches([]string{token}, fixed)
		for _, sku := range skus {
			for key, value := range sku.Specs {
				if hint != "" && cartSpecKind(key) != hint {
					continue
				}
				exactComponent := false
				for _, component := range cartWords.FindAllString(cartNormalize(value), -1) {
					if cartCompact(component) == cartCompact(token) {
						exactComponent = true
					}
				}
				variable := cartHasUnit(token) || hint != "" || exactComponent || !identity
				if cartPlainNumber.MatchString(token) && identity && hint == "" {
					variable = false
				}
				if variable && cartMatches([]string{token}, value) {
					keys = appendUnique(keys, key)
				}
			}
		}
		matchedSKUValue := len(keys) > 0
		if len(keys) == 0 && (cartHasUnit(token) || hint != "" || strings.HasSuffix(token, "色")) {
			for _, sku := range skus {
				for key, value := range sku.Specs {
					if hint != "" && cartSpecKind(key) != hint {
						continue
					}
					if cartSameUnit(token, value) || (strings.HasSuffix(token, "色") && cartSpecKind(key) == "color") {
						keys = appendUnique(keys, key)
					}
				}
			}
		}
		if !identity && !matchedSKUValue && cartPhysicalSize.MatchString(cartCompact(token)) {
			fixedSize := false
			for _, word := range cartWords.FindAllString(cartNormalize(fixed), -1) {
				if cartPhysicalSize.MatchString(cartCompact(word)) && cartSameUnit(token, word) {
					fixedSize = true
				}
			}
			alternatives := []string{}
			for _, sku := range skus {
				for _, value := range sku.Specs {
					if cartSameUnit(token, value) {
						alternatives = appendUnique(alternatives, cartCompact(value))
					}
				}
			}
			if fixedSize && len(alternatives) <= 1 {
				conflicts = append(conflicts, token)
				continue
			}
		}
		if len(keys) > 0 {
			sort.Strings(keys)
			constraints = append(constraints, cartSKUConstraint{token, keys})
			continue
		}
		// Fixed model/screen/chip facts need not be repeated in every SKU. A legacy
		// SKU with no structured specs may use its own name as evidence instead.
		if identity {
			continue
		}
		legacy := false
		for _, sku := range skus {
			if len(sku.Specs) == 0 && cartMatches([]string{token}, sku.SkuName) {
				legacy = true
			}
		}
		if legacy {
			constraints = append(constraints, cartSKUConstraint{Value: token, Keys: []string{"$sku_name"}})
			continue
		}
		if cartHasUnit(token) || strings.HasSuffix(token, "色") || hint != "" {
			constraints = append(constraints, cartSKUConstraint{Value: token, Keys: []string{"$unmatched_spec"}})
		} else {
			conflicts = append(conflicts, token)
		}
	}
	return constraints, conflicts
}
func cartSKUHas(sku domain.ProductSKU, c cartSKUConstraint) bool {
	for _, key := range c.Keys {
		if key == "$sku_name" && len(sku.Specs) == 0 && cartMatches([]string{c.Value}, sku.SkuName) {
			return true
		}
		if value, ok := sku.Specs[key]; ok && cartMatches([]string{c.Value}, value) {
			return true
		}
	}
	return false
}
func mergeCartSpecs(old, current []cartSKUConstraint) []cartSKUConstraint {
	out := []cartSKUConstraint{}
	for _, prev := range old {
		replaced := false
		for _, next := range current {
			for _, a := range prev.Keys {
				for _, b := range next.Keys {
					if cartSpecKind(a) == cartSpecKind(b) {
						replaced = true
					}
				}
			}
		}
		if !replaced {
			out = append(out, prev)
		}
	}
	return append(out, current...)
}
func cartSKUQuestion(p domain.ProductDetail, skus []domain.ProductSKU, n int) string {
	values := map[string][]string{}
	for _, sku := range skus {
		for key, value := range sku.Specs {
			values[key] = appendUnique(values[key], value)
		}
	}
	keys := []string{}
	for key, v := range values {
		if len(v) > 1 {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	choices := []string{}
	for _, key := range keys {
		sort.Strings(values[key])
		choices = append(choices, key+"（"+strings.Join(values[key], " / ")+"）")
	}
	if len(choices) == 0 {
		for _, sku := range skus {
			choices = append(choices, sku.SkuName)
		}
	}
	return fmt.Sprintf("已确定商品“%s”，请确认规格：%s；本次新增数量保留为%d件。", p.Name, strings.Join(choices, "；"), n)
}
func cartCatalogAnchor(tokens []string) string {
	anchor := ""
	for _, token := range tokens {
		if cartHasUnit(token) || cartPlainNumber.MatchString(token) || strings.HasSuffix(token, "色") {
			continue
		}
		token = strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsNumber(r) {
				return r
			}
			return -1
		}, token)
		if len([]rune(token)) > len([]rune(anchor)) {
			anchor = token
		}
	}
	if len([]rune(anchor)) < 2 || len([]rune(anchor)) > 80 {
		return ""
	}
	return anchor
}
func (r *Runtime) cartCatalogCandidates(ctx context.Context, run domain.AgentRun, tokens []string) ([]cartCandidate, string, error) {
	anchor := cartCatalogAnchor(tokens)
	if anchor == "" {
		return nil, "missing_product_identity", nil
	}
	reader, ok := r.store.(interface {
		LookupCartProducts(context.Context, string) ([]domain.ProductCard, bool, error)
	})
	if !ok {
		return nil, "catalog_reader_unavailable", nil
	}
	products, truncated, err := reader.LookupCartProducts(ctx, anchor)
	if err != nil {
		return nil, "catalog_query_failed", err
	}
	if truncated {
		return nil, "catalog_scope_incomplete", nil
	}
	out := []cartCandidate{}
	for _, p := range products {
		out = append(out, cartCandidate{Product: p, RunID: run.RunID, MessageID: run.MessageID, Catalog: true})
	}
	return out, "", nil
}

// The same value can mean different dimensions (e.g. RAM vs storage). A
// preferred SKU cannot resolve that semantic ambiguity when the resulting SKU
// sets differ. An explicit field label narrows Keys during extraction.
func cartAmbiguousSpec(c cartSKUConstraint, skus []domain.ProductSKU) bool {
	sets := map[string][]string{}
	for _, key := range c.Keys {
		kind := cartSpecKind(key)
		for _, sku := range skus {
			if v, ok := sku.Specs[key]; ok && cartMatches([]string{c.Value}, v) {
				sets[kind] = appendUnique(sets[kind], sku.SkuID)
			}
		}
	}
	signatures := map[string]bool{}
	for _, ids := range sets {
		sort.Strings(ids)
		signatures[strings.Join(ids, "\x00")] = true
	}
	return len(signatures) > 1
}
