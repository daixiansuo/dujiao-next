package application

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dujiao-next/internal/cache"
	"github.com/dujiao-next/internal/logger"

	mappingcontract "github.com/dujiao-next/internal/modules/catalog/mapping/contract"
	mappingdomain "github.com/dujiao-next/internal/modules/catalog/mapping/domain"
	siteconnectioncontract "github.com/dujiao-next/internal/modules/siteconnection/contract"
	siteconnectiondomain "github.com/dujiao-next/internal/modules/siteconnection/domain"

	categoryapp "github.com/dujiao-next/internal/modules/catalog/category/application"
	categorydomain "github.com/dujiao-next/internal/modules/catalog/category/domain"

	"github.com/dujiao-next/internal/shared/jsonmap"
	"github.com/dujiao-next/internal/upstream"
)

// 按 ID 批量导入时，仅大批量才探测整站扫描是否更省请求。
const upstreamBatchScanMinIDs = 50

var ErrUpstreamCategoryChanged = errors.New("upstream product category changed")

// 部分旧上游首屏即返回全站商品，并回报大于请求值的固定页大小。
// 此时没有下一页，步长不参与翻页；总数、页码和 ID 仍交由严格扫描器校验。
type importListAdapter struct{ upstream.Adapter }

func (a importListAdapter) ListProducts(ctx context.Context, opts upstream.ListProductsOpts) (*upstream.ProductListResult, error) {
	page, err := a.Adapter.ListProducts(ctx, opts)
	if err == nil && page != nil && opts.Page == 1 && page.PageSize > opts.PageSize && len(page.Items) == page.Total {
		single := *page
		single.PageSize = 0
		return &single, nil
	}
	return page, err
}

// 分类能力、自动建分类和分类加价共用一次请求。分类 0 只能全量拉取后本地过滤。
func importCategories(adapter upstream.Adapter, category uint, needTree bool) (map[uint]upstream.UpstreamCategory, uint, error) {
	if category == 0 && !needTree {
		return nil, 0, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if !needTree {
		// 能力探测不重试、不消耗为交易预留的突发额度。
		ctx = upstream.WithCatalogPreview(ctx)
	}
	result, err := adapter.ListCategories(ctx)
	if err != nil {
		var cooldown *upstream.PreviewCooldown
		if !needTree && !errors.As(err, &cooldown) && upstream.PreviewFailure(err) != "auth" {
			// 固定加价等不依赖分类树的导入仍可使用旧站的完整目录。
			return nil, 0, nil
		}
		return nil, 0, fmt.Errorf("fetch upstream categories: %w", err)
	}
	if result == nil || !result.Supported || !result.ProductCategoryFilter {
		category = 0
	}
	if !needTree {
		return nil, category, nil
	}
	categories, err := upstreamCategoryMap(result)
	return categories, category, err
}

// 正式导入只接受严格扫描结果。按 ID 复核时复用探测页，扫描不划算就改取详情。
// 整分类传入 selected=0，必须完整扫描并保留该分类的原始范围供校验。
func scanImportProducts(adapter upstream.Adapter, size, selected int, categoryID uint, keep func(upstream.UpstreamProduct) bool) (map[uint]upstream.UpstreamProduct, []uint, error) {
	scan := catalogScan{size: size, categoryID: categoryID}
	products := make(map[uint]upstream.UpstreamProduct)
	var ids []uint
	for !scan.complete {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		items, err := scan.next(ctx, importListAdapter{adapter})
		cancel()
		if err != nil {
			return nil, nil, err
		}
		if scan.invalid {
			if scan.categoryID != 0 && scan.reason == "category_mismatch" {
				// 已声明支持却忽略条件。丢弃所有过滤页，只允许一次从第一页全站重扫。
				logger.Warnw("upstream_category_filter_ignored", "category_id", categoryID)
				scan = catalogScan{size: scan.size}
				clear(products)
				ids = nil
				continue
			}
			return nil, nil, ErrCatalogIncomplete
		}
		if selected > 0 && !scan.complete && scan.page == 1 && (scan.total+scan.size-1)/scan.size >= selected {
			return nil, nil, nil
		}
		for _, p := range items {
			if keep(p) {
				products[p.ID] = p
				ids = append(ids, p.ID)
			}
		}
	}
	return products, ids, nil
}

// 扫描和详情两条路径在写入前统一校验。明确传入分类 0 表示仅允许未分类商品。
func verifiedBatchProduct(adapter upstream.Adapter, id uint, fresh map[uint]upstream.UpstreamProduct, expected *uint) (*upstream.UpstreamProduct, error) {
	p, found := fresh[id]
	product := &p
	if !found {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var err error
		product, err = adapter.GetProduct(ctx, id)
		if errors.Is(err, upstream.ErrUpstreamProductDeleted) || errors.Is(err, upstream.ErrUpstreamProductUnavailable) {
			return nil, mappingcontract.ErrUpstreamProductNotFound
		}
		if err != nil {
			return nil, fmt.Errorf("fetch upstream product: %w", err)
		}
	}
	if product == nil || id == 0 || product.ID != id || !product.IsActive {
		return nil, mappingcontract.ErrUpstreamProductNotFound
	}
	if expected != nil && product.CategoryID != *expected {
		return nil, ErrUpstreamCategoryChanged
	}
	return product, nil
}

// acquireBatchImportLock 同一连接同时只允许一个批量导入：大批量导入常超过 HTTP 超时，
// 管理员重试时后台仍在跑上一批，并发导入会产生重复商品。
func acquireBatchImportLock(connectionID uint) (func(), error) {
	ctx := context.Background()
	key := fmt.Sprintf("mapping:batch_import:%d", connectionID)
	locked, err := cache.SetNX(ctx, key, "1", 2*time.Hour)
	if err != nil {
		// Redis 不可用时降级为不加锁
		return func() {}, nil
	}
	if !locked {
		return nil, mappingcontract.ErrBatchImportInProgress
	}
	return func() { _ = cache.Del(ctx, key) }, nil
}

// BatchUpstreamProductImportOutcome 单个商品批量导入结果（供 handler 组装响应）
type BatchUpstreamProductImportOutcome struct {
	UpstreamProductID uint
	Mapping           *mappingdomain.Mapping
	Err               error
}

// BatchImportUpstreamProducts 批量按 ID 导入上游商品。
// 当 autoCreateCategory 为 true 且未指定本地分类时，会一次性预拉取上游分类列表，
// 避免逐个商品都触发一次 ListCategories（N+1）。
func (s *Service) BatchImportUpstreamProducts(
	connectionID uint,
	upstreamProductIDs []uint,
	categoryID uint,
	autoCreateCategory bool,
	batchID string,
	expectedUpstreamCategoryID ...uint,
) (outcomes []BatchUpstreamProductImportOutcome, err error) {
	started := time.Now()
	strategy := "detail"
	var existing, created int
	logger.Infow("upstream_batch_import_started", "connection_id", connectionID, "batch_id", batchID, "selected", len(upstreamProductIDs))
	defer func() {
		if err != nil {
			logger.Warnw("upstream_batch_import_failed", "connection_id", connectionID, "batch_id", batchID,
				"error_type", fmt.Sprintf("%T", err), "elapsed", time.Since(started))
			return
		}
		logger.Infow("upstream_batch_import_finished", "connection_id", connectionID, "batch_id", batchID,
			"strategy", strategy, "created", created, "existing", existing,
			"failed", len(outcomes)-existing-created, "elapsed", time.Since(started))
	}()
	if len(upstreamProductIDs) == 0 {
		return nil, nil
	}
	release, err := acquireBatchImportLock(connectionID)
	if err != nil {
		return nil, err
	}
	defer release()

	conn, err := s.connections.GetByID(connectionID)
	if err != nil {
		return nil, err
	}
	if conn == nil {
		return nil, siteconnectioncontract.ErrNotFound
	}
	if !supportedPriceMarkupMode(conn) {
		return nil, siteconnectioncontract.ErrInvalid
	}

	// 需要上游分类树的两种情况，都只在整批开始前拉一次：
	//   1. 开自动创建分类（要给每个商品找到/建本地分类）；
	//   2. 连接配了分类加价（要按分类算价，含父分类继承）。
	// 否则每个商品都会各自 ListCategories 一次，200 个商品就是 200 次请求。
	adapter, err := s.connections.GetAdapter(conn)
	if err != nil {
		return nil, err
	}
	needCatMap := (autoCreateCategory && categoryID == 0) || usesCategoryMarkup(conn)
	var expected *uint
	var probeCategory uint
	if len(expectedUpstreamCategoryID) > 0 {
		expected = &expectedUpstreamCategoryID[0]
		if len(upstreamProductIDs) >= upstreamBatchScanMinIDs {
			probeCategory = *expected
		}
	}
	catMap, filter, err := importCategories(adapter, probeCategory, needCatMap)
	if err != nil {
		return nil, err
	}
	var scanned map[uint]upstream.UpstreamProduct
	if len(upstreamProductIDs) >= upstreamBatchScanMinIDs {
		selected := make(map[uint]bool, len(upstreamProductIDs))
		for _, id := range upstreamProductIDs {
			selected[id] = true
		}
		var scanErr error
		scanned, _, scanErr = scanImportProducts(adapter, importPageSize, len(selected), filter, func(p upstream.UpstreamProduct) bool { return selected[p.ID] })
		if scanErr != nil {
			// 解析出的目录不完整时可以重取详情。限流、网络、鉴权错误不能放大成 N 个请求。
			if !errors.Is(scanErr, ErrCatalogIncomplete) {
				return nil, scanErr
			}
			logger.Warnw("upstream_batch_import_scan_fallback", "connection_id", connectionID, "batch_id", batchID,
				"elapsed", time.Since(started), "error_type", fmt.Sprintf("%T", scanErr), "incomplete", errors.Is(scanErr, ErrCatalogIncomplete))
		} else if scanned != nil {
			strategy = "scan"
		}
	}
	outcomes = make([]BatchUpstreamProductImportOutcome, 0, len(upstreamProductIDs))
	for _, id := range upstreamProductIDs {
		var mapping *mappingdomain.Mapping
		importErr := s.ensureNoMapping(connectionID, id)
		if importErr == nil {
			var product *upstream.UpstreamProduct
			product, importErr = verifiedBatchProduct(adapter, id, scanned, expected)
			if importErr == nil {
				mapping, importErr = s.importUpstreamProductData(connectionID, conn, adapter, product, categoryID, "", autoCreateCategory, catMap, batchID)
			}
		}
		if importErr == nil {
			created++
		} else if errors.Is(importErr, mappingcontract.ErrMappingAlreadyExists) {
			existing++
		}
		outcomes = append(outcomes, BatchUpstreamProductImportOutcome{
			UpstreamProductID: id,
			Mapping:           mapping,
			Err:               importErr,
		})
	}
	return outcomes, nil
}

// BatchImportByCategoryResult 按分类批量导入结果
type BatchImportByCategoryResult struct {
	MappedIDs     []uint                `json:"mapped_ids"`
	ImportBatchID string                `json:"import_batch_id"`
	CreatedCount  int                   `json:"created_count"`
	ExistingCount int                   `json:"existing_count"`
	Total         int                   `json:"total"`
	SuccessCount  int                   `json:"success_count"`
	CategoryID    uint                  `json:"category_id"`
	CategoryName  string                `json:"category_name,omitempty"`
	Errors        []CategoryImportError `json:"errors,omitempty"`
}

type CategoryImportError struct {
	UpstreamProductID uint   `json:"upstream_product_id"`
	Error             string `json:"error"`
	Cause             error  `json:"-"`
}

type categoryReview struct {
	categories map[uint]upstream.UpstreamCategory
	strategy   string
	existing   map[uint]bool
	fresh      map[uint]upstream.UpstreamProduct
}

// 保留完整版本的原始 ID 和顺序。只用未映射数评估请求成本，不能缩小整站复核的校验范围。
func (s *Service) categoryTargets(conn *siteconnectiondomain.Connection, adapter upstream.Adapter, category uint, version string, needTree bool) ([]uint, *categoryReview, error) {
	size := importPageSize
	var targets []uint
	review := &categoryReview{strategy: "scan"}
	if version != "" {
		e := s.catalogs.entry(conn)
		e.mu.Lock()
		if e.version != version || !e.scan.complete || e.scan.changed || e.scan.invalid {
			e.mu.Unlock()
			return nil, nil, ErrCatalogIncomplete
		}
		size = e.scan.size
		pages := e.scan.page
		for _, p := range e.items {
			if p.CategoryID == category {
				targets = append(targets, p.ID)
			}
		}
		e.mu.Unlock()
		if len(targets) == 0 {
			return targets, review, nil
		}
		mapped, err := s.GetMappedUpstreamIDs(conn.ID)
		if err != nil {
			return nil, nil, err
		}
		review.existing = make(map[uint]bool, len(mapped))
		for _, id := range mapped {
			review.existing[id] = true
		}
		pending := 0
		for _, id := range targets {
			if !review.existing[id] {
				pending++
			}
		}
		if pending == 0 {
			return targets, review, nil
		}
		if pending <= pages {
			review.strategy = "detail"
		}
	}
	probeCategory := category
	if review.strategy == "detail" {
		probeCategory = 0
	}
	categories, filter, err := importCategories(adapter, probeCategory, needTree)
	if err != nil {
		return nil, nil, err
	}
	review.categories = categories
	if review.strategy == "detail" {
		// 先复核全部待写商品。若后面的商品已换分类，前面的商品也不能提前写入。
		review.fresh = make(map[uint]upstream.UpstreamProduct)
		for _, id := range targets {
			if review.existing[id] {
				continue
			}
			product, err := verifiedBatchProduct(adapter, id, nil, &category)
			if errors.Is(err, ErrUpstreamCategoryChanged) || errors.Is(err, mappingcontract.ErrUpstreamProductNotFound) {
				return nil, nil, ErrCatalogIncomplete
			}
			if err != nil {
				return nil, nil, err
			}
			review.fresh[id] = *product
		}
		return targets, review, nil
	}
	// 未传版本的旧客户端仍须完成严格扫描，不能依据预览残页写入。
	fresh, ids, err := scanImportProducts(adapter, size, 0, filter, func(p upstream.UpstreamProduct) bool { return p.CategoryID == category })
	if err != nil {
		return nil, nil, err
	}
	if version == "" {
		targets = ids
	}
	if len(targets) != len(fresh) {
		return nil, nil, ErrCatalogIncomplete
	}
	for _, id := range targets {
		if product, ok := fresh[id]; !ok || (version != "" && !review.existing[id] && !product.IsActive) {
			return nil, nil, ErrCatalogIncomplete
		}
	}
	review.fresh = fresh
	return targets, review, nil
}

// BatchImportByCategory 按上游分类批量导入商品
func (s *Service) BatchImportByCategory(
	connectionID uint,
	upstreamCategoryID uint,
	autoCreateCategory bool,
	localCategoryID uint,
	batchID string,
	catalogVersion ...string,
) (result *BatchImportByCategoryResult, err error) {
	started := time.Now()
	logger.Infow("upstream_category_import_started", "connection_id", connectionID, "batch_id", batchID, "category_id", upstreamCategoryID)
	defer func() {
		if err != nil || result == nil {
			logger.Warnw("upstream_category_import_failed", "connection_id", connectionID, "batch_id", batchID,
				"error_type", fmt.Sprintf("%T", err), "incomplete", errors.Is(err, ErrCatalogIncomplete), "elapsed", time.Since(started))
			return
		}
		logger.Infow("upstream_category_import_finished", "connection_id", connectionID, "batch_id", batchID,
			"total", result.Total, "created", result.CreatedCount, "existing", result.ExistingCount,
			"failed", len(result.Errors), "elapsed", time.Since(started))
	}()
	release, err := acquireBatchImportLock(connectionID)
	if err != nil {
		return nil, err
	}
	defer release()
	conn, err := s.connections.GetByID(connectionID)
	if err != nil {
		return nil, err
	}
	if conn == nil {
		return nil, siteconnectioncontract.ErrNotFound
	}
	if !supportedPriceMarkupMode(conn) {
		return nil, siteconnectioncontract.ErrInvalid
	}

	adapter, err := s.connections.GetAdapter(conn)
	if err != nil {
		return nil, err
	}

	// 上游「未分类」商品没有分类可供自动创建，必须由管理员指定本地分类
	if autoCreateCategory && localCategoryID == 0 && upstreamCategoryID == 0 {
		return nil, mappingcontract.ErrUpstreamProductNoCategory
	}

	var version string
	if len(catalogVersion) > 0 {
		version = catalogVersion[0]
	}
	needTree := (autoCreateCategory && localCategoryID == 0) || usesCategoryMarkup(conn)
	targets, review, err := s.categoryTargets(conn, adapter, upstreamCategoryID, version, needTree)
	if err != nil {
		return nil, err
	}
	result = &BatchImportByCategoryResult{ImportBatchID: batchID, Total: len(targets), CategoryID: localCategoryID}
	for _, id := range targets {
		if review.existing[id] {
			result.ExistingCount++
		}
	}
	result.SuccessCount = result.ExistingCount
	if result.Total == result.ExistingCount {
		result.MappedIDs = targets
		return result, nil
	}
	// 网络复核期间管理员可能刷新目录、更新连接，写入前再次确认版本。
	if version != "" {
		latest, err := s.connections.GetByID(connectionID)
		if err != nil {
			return nil, err
		}
		if latest == nil {
			return nil, siteconnectioncontract.ErrNotFound
		}
		e := s.catalogs.entry(latest)
		e.mu.Lock()
		valid := e.version == version && e.scan.complete && !e.scan.invalid && !e.scan.changed
		e.mu.Unlock()
		if !valid {
			return nil, ErrCatalogIncomplete
		}
	}
	logger.Infow("upstream_category_import_review", "connection_id", connectionID, "batch_id", batchID, "strategy", review.strategy, "pending", result.Total-result.ExistingCount, "elapsed", time.Since(started))

	// 确定本地分类 ID
	categoryID := localCategoryID
	categoryName := ""

	catMap := review.categories
	if autoCreateCategory && categoryID == 0 {
		cat, createErr := s.findOrCreateCategoryFromUpstream(upstreamCategoryID, catMap)
		if createErr != nil {
			return nil, fmt.Errorf("auto create category: %w", createErr)
		}
		categoryID = cat.ID
		if nameMap, ok := cat.NameJSON["zh-CN"]; ok {
			if n, ok := nameMap.(string); ok {
				categoryName = n
			}
		}
	}

	result.CategoryID, result.CategoryName = categoryID, categoryName
	for _, id := range targets {
		if review.existing[id] {
			result.MappedIDs = append(result.MappedIDs, id)
			continue
		}
		// 预筛选之后可能发生并发映射，待写入项仍需逐条检查。
		importErr := s.ensureNoMapping(connectionID, id)
		if importErr == nil {
			var product *upstream.UpstreamProduct
			product, importErr = verifiedBatchProduct(adapter, id, review.fresh, &upstreamCategoryID)
			if importErr == nil {
				_, importErr = s.importUpstreamProductData(connectionID, conn, adapter, product, categoryID, "", autoCreateCategory, catMap, batchID)
			}
		}
		switch {
		case importErr == nil:
			result.CreatedCount++
		case errors.Is(importErr, mappingcontract.ErrMappingAlreadyExists):
			result.ExistingCount++
		default:
			result.Errors = append(result.Errors, CategoryImportError{UpstreamProductID: id, Error: importErr.Error(), Cause: importErr})
			continue
		}
		result.SuccessCount++
		result.MappedIDs = append(result.MappedIDs, id)
	}

	return result, nil
}

// findOrCreateCategoryFromUpstream 根据上游分类信息查找或创建本地分类
func (s *Service) findOrCreateCategoryFromUpstream(
	upstreamCategoryID uint, catMap map[uint]upstream.UpstreamCategory,
) (*categorydomain.Category, error) {
	if upstreamCategoryID == 0 {
		return nil, fmt.Errorf("upstream category %d not found", upstreamCategoryID)
	}
	// 先收集完整祖先链，再从上到下创建；超出三级时不留下截断的分类树。
	chain := make([]upstream.UpstreamCategory, 0, categorydomain.MaxDepth)
	seen := make(map[uint]bool)
	for id := upstreamCategoryID; id > 0; {
		if seen[id] || len(chain) >= categorydomain.MaxDepth {
			return nil, categoryapp.ErrParentInvalid
		}
		target, ok := catMap[id]
		if !ok {
			return nil, fmt.Errorf("upstream category %d not found", id)
		}
		seen[id] = true
		chain = append(chain, target)
		id = target.ParentID
	}

	var category *categorydomain.Category
	var parentID uint
	for i := len(chain) - 1; i >= 0; i-- {
		var err error
		category, err = s.findOrCreateLocalCategory(chain[i].Slug, chain[i].Name, parentID)
		if err != nil {
			return nil, err
		}
		parentID = category.ID
	}
	return category, nil
}

// findOrCreateLocalCategory 按 slug 查找或创建本地分类
func (s *Service) findOrCreateLocalCategory(slug string, nameJSON jsonmap.JSON, parentID uint) (*categorydomain.Category, error) {
	// 先查找是否已存在同 slug 分类
	existing, err := s.categories.GetBySlug(slug)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return existing, nil
	}

	deleted, err := s.categories.GetBySlugUnscoped(slug)
	if err != nil {
		return nil, err
	}
	if deleted != nil {
		categories, listErr := s.categories.List()
		if listErr != nil {
			return nil, listErr
		}
		// 恢复与新建共用层级规则，避免旧分类被恢复到第四层。
		categories = append(categories, *deleted)
		if !categorydomain.CanSetParent(categories, deleted.ID, parentID) {
			return nil, categoryapp.ErrParentInvalid
		}
		deleted.ParentID = parentID
		deleted.NameJSON = nameJSON
		deleted.IsActive = true
		if err := s.categories.Restore(deleted); err != nil {
			return nil, err
		}
		return deleted, nil
	}

	// 不存在，创建新分类
	if s.categoryCreator == nil {
		return nil, fmt.Errorf("category service not available")
	}

	cat, err := s.categoryCreator.Create(categoryapp.UpsertInput{
		ParentID: parentID,
		Slug:     slug,
		NameJSON: map[string]interface{}(nameJSON),
	})
	if err != nil {
		// slug 冲突，追加后缀重试
		if errors.Is(err, categoryapp.ErrSlugExists) {
			for i := 2; i <= 10; i++ {
				suffixedSlug := fmt.Sprintf("%s-%d", slug, i)
				cat, err = s.categoryCreator.Create(categoryapp.UpsertInput{
					ParentID: parentID,
					Slug:     suffixedSlug,
					NameJSON: map[string]interface{}(nameJSON),
				})
				if err == nil {
					return cat, nil
				}
				if !errors.Is(err, categoryapp.ErrSlugExists) {
					return nil, err
				}
			}
			return nil, fmt.Errorf("slug conflict after retries: %s", slug)
		}
		return nil, err
	}
	return cat, nil
}
