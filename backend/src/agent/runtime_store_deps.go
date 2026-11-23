package agent

import "github.com/LYP-leo/xzxg-shop/backend/src/store"

// runtimeStoreDeps binds the required domain readers and the independently
// optional store capabilities used by Agent. A nil optional reader preserves
// the caller's fallback for stores that only implement the base contract.
type runtimeStoreDeps struct {
	catalog            store.ProductCatalogReader
	runs               store.SessionRunStore
	checkedSearch      store.ProductSearchCheckedReader
	categoryTree       store.ProductCategoryTreeReader
	inventory          store.ProductInventoryReader
	presence           store.ProductPresenceReader
	brandLabels        store.ProductBrandLabelReader
	rerankDetails      store.ProductRerankDetailReader
	productUserSources store.ProductUserSourceReader
	cartCatalog        store.CartCatalogReader
	cartProduct        store.CartProductReader
	runGuard           store.RunExecutionGuard
	runDeadline        store.RunExecutionDeadlineReader
	structuredMemory   store.StructuredMemoryStore
}

func bindRuntimeStoreDeps(s store.Store) *runtimeStoreDeps {
	deps := &runtimeStoreDeps{catalog: s, runs: s}
	deps.checkedSearch, _ = s.(store.ProductSearchCheckedReader)
	deps.categoryTree, _ = s.(store.ProductCategoryTreeReader)
	deps.inventory, _ = s.(store.ProductInventoryReader)
	deps.presence, _ = s.(store.ProductPresenceReader)
	deps.brandLabels, _ = s.(store.ProductBrandLabelReader)
	deps.rerankDetails, _ = s.(store.ProductRerankDetailReader)
	deps.productUserSources, _ = s.(store.ProductUserSourceReader)
	deps.cartCatalog, _ = s.(store.CartCatalogReader)
	deps.cartProduct, _ = s.(store.CartProductReader)
	deps.runGuard, _ = s.(store.RunExecutionGuard)
	deps.runDeadline, _ = s.(store.RunExecutionDeadlineReader)
	deps.structuredMemory, _ = s.(store.StructuredMemoryStore)
	return deps
}

func (r *Runtime) storeDependencies() *runtimeStoreDeps {
	if r.storeDeps != nil {
		return r.storeDeps
	}
	// Older test fixtures construct Runtime literals without NewRuntime.
	return bindRuntimeStoreDeps(r.store)
}
