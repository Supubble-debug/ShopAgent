package agent

import (
	"context"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// Catalog identity relevance, not an attribute requirement filter. Unknown
// taxonomy/identities retain the existing relevance path rather than guessing.
type productCategoryScope struct {
	Status, Object string
	Known, Allowed map[string]bool
	categoryNames  map[string]string
}

func (r *Runtime) productRecallCategoryScope(ctx context.Context, query string) productCategoryScope {
	return productCategoryScopeForQuery(r.productCategoryTree(ctx), query)
}

func (r *Runtime) productCategoryTree(ctx context.Context) []domain.Category {
	reader, ok := r.store.(interface {
		ProductCategoryTreeForRelevance(context.Context) []domain.Category
	})
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return reader.ProductCategoryTreeForRelevance(ctx)
}

type productCategoryRule struct {
	name    string
	aliasOf string
	parent  string
	// family preserves the broader relevance fallback used by inventory,
	// history and named products. It does not establish directional containment.
	family string
	mixed  bool
}

// The catalog attaches specific apparel, footwear and audio leaves directly to
// mixed departments. Record the known relationships where the tree has gaps.
var productCategoryDefinitions = []productCategoryRule{
	// Keep the historical family order for equally long task suffix matches.
	{name: "鞋", family: "鞋"},
	{name: "鞋子", aliasOf: "鞋", family: "鞋"},
	{name: "运动鞋", parent: "鞋", family: "鞋"},
	{name: "休闲鞋", parent: "鞋", family: "鞋"},
	{name: "跑鞋", aliasOf: "跑步鞋", family: "鞋"},
	{name: "球鞋", parent: "运动鞋", family: "鞋"},
	{name: "手机", family: "手机"},
	{name: "智能手机", parent: "手机", family: "手机"},
	{name: "耳机", family: "耳机"},
	{name: "真无线耳机", parent: "耳机", family: "耳机"},
	{name: "电脑", family: "电脑"},
	{name: "计算机", aliasOf: "电脑", family: "电脑"},
	{name: "笔记本", parent: "电脑", family: "电脑"},
	{name: "笔记本电脑", aliasOf: "笔记本"},
	{name: "有线耳机", parent: "耳机"},
	{name: "跑步鞋", parent: "运动鞋"},
	{name: "篮球鞋", parent: "运动鞋"},
	{name: "男鞋", parent: "鞋"},
	{name: "女鞋", parent: "鞋"},
	{name: "徒步鞋", parent: "鞋"},
	{name: "衣服"},
	{name: "服装", aliasOf: "衣服"},
	{name: "t恤", parent: "衣服"},
	{name: "短袖t恤", parent: "t恤"},
	{name: "速干t恤", parent: "t恤"},
	{name: "卫衣", parent: "衣服"},
	{name: "衬衫", parent: "衣服"},
	{name: "男装", parent: "衣服"},
	{name: "女装", parent: "衣服"},
	{name: "运动长裤", parent: "衣服"},
	{name: "运动短裤", parent: "衣服"},
	{name: "瑜伽裤", parent: "衣服"},
	{name: "户外裤", parent: "衣服"},
	{name: "服饰运动", mixed: true},
	{name: "服饰鞋包", mixed: true},
	{name: "耳机音箱", mixed: true},
}

var productCategoryRules = func() map[string]productCategoryRule {
	rules := make(map[string]productCategoryRule, len(productCategoryDefinitions))
	for _, rule := range productCategoryDefinitions {
		rules[rule.name] = rule
	}
	return rules
}()

func productCategoryScopeForQuery(categories []domain.Category, query string) productCategoryScope {
	scope := productCategoryScope{Status: "taxonomy_unavailable", Known: map[string]bool{}, Allowed: map[string]bool{}}
	if len(categories) == 0 {
		return scope
	}
	scope.Status = "unresolved"
	query = strings.ToLower(query)
	terms := strings.Fields(query)
	hasTerm := func(value string) bool {
		for _, term := range terms {
			if term == value {
				return true
			}
		}
		return false
	}
	// Bounded object-family aliases supplement catalog names. No material,
	// weight or other attribute is inferred, and no model call is introduced.
	family := ""
	for _, term := range terms {
		if next := productCategoryRules[term].family; next != "" {
			if family != "" && family != next {
				return scope // multiple objects: keep existing semantic gate
			}
			family = next
		}
	}
	conflictingObjects := false
	var find func([]domain.Category)
	find = func(nodes []domain.Category) {
		for _, node := range nodes {
			// A broad parent does not prove the item's specific object type.
			scope.Known[node.CategoryID] = len(node.Children) == 0
			name := strings.ToLower(strings.TrimSpace(node.Name))
			if name != "" && hasTerm(name) && scope.Object != "" && !strings.Contains(name, scope.Object) && !strings.Contains(scope.Object, name) {
				conflictingObjects = true
			}
			if name != "" && hasTerm(name) && len(name) > len(scope.Object) {
				scope.Object = name
			}
			find(node.Children)
		}
	}
	find(categories)
	if conflictingObjects || scope.Object != "" && family != "" && !strings.Contains(scope.Object, family) {
		return scope
	}
	if scope.Object == "" {
		scope.Object = family
	}
	if scope.Object == "" {
		return scope
	}
	var allow func([]domain.Category, bool)
	allow = func(nodes []domain.Category, inherited bool) {
		for _, node := range nodes {
			name := strings.ToLower(node.Name)
			match := inherited || strings.Contains(name, scope.Object) || name != "" && strings.Contains(scope.Object, name)
			// 服饰鞋包 must not authorize its clothing leaves for a shoe query.
			if family == scope.Object && len(node.Children) > 0 {
				match = inherited || name == scope.Object
			}
			if match {
				scope.Allowed[node.CategoryID] = true
			}
			allow(node.Children, match)
		}
	}
	allow(categories, false)
	if len(scope.Allowed) > 0 {
		scope.Status = "known_catalog_category_checked"
	}
	return scope
}

func (s productCategoryScope) filter(products []domain.ProductCard) ([]domain.ProductCard, []string) {
	if s.Status != "known_catalog_category_checked" {
		return products, nil
	}
	kept, dropped := []domain.ProductCard{}, []string{}
	for _, p := range products {
		if s.Known[p.CategoryID] && !s.Allowed[p.CategoryID] {
			dropped = append(dropped, p.ProductID)
		} else {
			kept = append(kept, p)
		}
	}
	return kept, dropped
}

func categoryScopeMatchesInquiry(scope productCategoryScope, target string) bool {
	return scope.Status == "known_catalog_category_checked" && scope.Object != "" && (scope.Object == target || target == scope.Object+"子")
}

func canonicalProductCategory(name string) string {
	name = canonPreference(name)
	return firstNonEmpty(productCategoryRules[name].aliasOf, name)
}

func productCategoryContains(scope, category string) bool {
	for category != "" {
		if category == scope {
			return true
		}
		category = productCategoryRules[category].parent
	}
	return false
}

type recommendationCatalogScope struct {
	productCategoryScope
	names map[string]bool
}

// The same catalog walk establishes allowed query names and allowed result IDs.
// An ambiguous name must be in scope on every catalog path unless its relation
// is already defined in the rules.
func recommendationCategoryScope(categories []domain.Category, object string) recommendationCatalogScope {
	scope := recommendationCatalogScope{
		productCategoryScope: productCategoryScope{
			Status: "taxonomy_unavailable", Object: object, Known: map[string]bool{}, Allowed: map[string]bool{}, categoryNames: map[string]string{},
		},
		names: map[string]bool{},
	}
	root := canonicalProductCategory(object)
	var walk func([]domain.Category, bool)
	walk = func(nodes []domain.Category, inside bool) {
		for _, node := range nodes {
			name := canonicalProductCategory(node.Name)
			mixed := productCategoryRules[name].mixed
			inScope := (inside && !mixed) || productCategoryContains(root, name)
			if prior, seen := scope.names[name]; name != "" {
				scope.names[name] = inScope && (!seen || prior)
			}
			broader := name != root && productCategoryContains(name, root)
			scope.Known[node.CategoryID] = name != "" && len(node.Children) == 0 && !mixed && !broader
			if inScope {
				scope.Allowed[node.CategoryID] = true
				if !mixed && name != "" {
					scope.categoryNames[node.CategoryID] = node.Name
				}
			}
			walk(node.Children, inScope)
		}
	}
	walk(categories, false)
	if len(categories) > 0 {
		scope.Status = "known_catalog_category_checked"
	}
	return scope
}

func (s recommendationCatalogScope) knows(name string) bool {
	name = canonicalProductCategory(name)
	_, catalog := s.names[name]
	_, rule := productCategoryRules[name]
	return catalog || rule
}

func (s recommendationCatalogScope) includes(name string) bool {
	name = canonicalProductCategory(name)
	return productCategoryContains(canonicalProductCategory(s.Object), name) || s.names[name]
}
