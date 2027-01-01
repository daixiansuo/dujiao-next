package application

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	mappingcontract "github.com/dujiao-next/internal/modules/catalog/mapping/contract"
	mappingdomain "github.com/dujiao-next/internal/modules/catalog/mapping/domain"
	siteconnectioncontract "github.com/dujiao-next/internal/modules/siteconnection/contract"

	siteconnectiondomain "github.com/dujiao-next/internal/modules/siteconnection/domain"

	productcontract "github.com/dujiao-next/internal/modules/catalog/product/contract"
	productdomain "github.com/dujiao-next/internal/modules/catalog/product/domain"

	"github.com/dujiao-next/internal/cache"
	"github.com/dujiao-next/internal/constants"
	"github.com/dujiao-next/internal/logger"
	settingsintegration "github.com/dujiao-next/internal/modules/settings/schema/integration"
	"github.com/dujiao-next/internal/shared/money"
	"github.com/dujiao-next/internal/upstream"

	"github.com/shopspring/decimal"
)

// SyncProduct 通过详情接口同步单品；停售先持久化，分类与价格失败不影响停售处理。
func (s *Service) SyncProduct(mappingID uint) error {
	mapping, err := s.mappings.GetByID(mappingID)
	if err != nil {
		return err
	}
	if mapping == nil {
		return mappingcontract.ErrMappingNotFound
	}
	conn, err := s.connections.GetByID(mapping.ConnectionID)
	if err != nil {
		return err
	}
	if conn == nil {
		return siteconnectioncontract.ErrNotFound
	}
	adapter, err := s.connections.GetAdapter(conn)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	observedAt := time.Now().UTC()
	product, err := adapter.GetProduct(ctx, mapping.UpstreamProductID)
	if err != nil {
		if errors.Is(err, upstream.ErrUpstreamProductDeleted) {
			return s.markUpstreamUnavailable(mapping, mappingdomain.UpstreamStatusDeleted, observedAt)
		}
		if errors.Is(err, upstream.ErrUpstreamProductUnavailable) {
			return s.markUpstreamUnavailable(mapping, mappingdomain.UpstreamStatusInactive, observedAt)
		}
		return fmt.Errorf("fetch upstream product: %w", err)
	}
	if product == nil || product.ID != mapping.UpstreamProductID {
		return upstream.ErrUpstreamInvalidResponse
	}
	if !product.IsActive {
		return s.markUpstreamUnavailable(mapping, mappingdomain.UpstreamStatusInactive, observedAt)
	}
	parents, ready := s.upstreamCategoryParents(ctx, adapter, conn)
	return s.syncProductFromData(mapping, conn, product, &observedAt, parents, ready)
}

var errIncompleteWholesale = errors.New("incomplete upstream wholesale prices")

func (s *Service) collectWholesalePrices(mapping *mappingdomain.Mapping, local *productdomain.Product, conn *siteconnectiondomain.Connection, upProduct *upstream.UpstreamProduct, markupPercent decimal.Decimal, fields map[string]interface{}) error {
	localProductID := local.ID
	localSKUs, err := s.skus.ListByProduct(localProductID, false)
	if err != nil {
		return err
	}
	skuMappings, err := s.skuMappings.ListByProductMapping(mapping.ID)
	if err != nil {
		return err
	}
	// 日常同步要求明确的映射，不能把未知的上游 ID 回退到恰好同名的本地 SKU。
	index := buildUpstreamWholesaleSKUIndex(localSKUs, nil, skuMappings)
	counts := make(map[uint]int, len(skuMappings))
	for _, row := range skuMappings {
		counts[row.UpstreamSKUID]++
	}
	for _, tier := range upProduct.WholesalePrices {
		if tier.SKUID != 0 && (counts[tier.SKUID] != 1 || index.byUpstreamID[tier.SKUID].ID == 0) {
			return fmt.Errorf("%w: unknown or ambiguous SKU %d", errIncompleteWholesale, tier.SKUID)
		}
		if code := strings.ToLower(strings.TrimSpace(tier.SKUCode)); code != "" && index.byCode[code].ID == 0 {
			return fmt.Errorf("%w: unknown SKU code", errIncompleteWholesale)
		}
	}
	wholesalePrices := convertUpstreamWholesalePrices(upProduct.WholesalePrices, conn.ExchangeRate, markupPercent, conn.PriceMarkupAmount.Decimal, conn.PriceMarkupMode, conn.PriceRoundingMode, index)
	if len(wholesalePrices) != len(upProduct.WholesalePrices) {
		logger.Warnw("sync_upstream_wholesale_prices_incomplete",
			"mapping_id", mapping.ID,
			"connection_id", mapping.ConnectionID,
			"upstream_product_id", mapping.UpstreamProductID,
			"local_product_id", localProductID,
			"upstream_tier_count", len(upProduct.WholesalePrices),
			"converted_tier_count", len(wholesalePrices),
		)
		return errIncompleteWholesale
	}
	if !syncJSONEqual(local.WholesalePrices, wholesalePrices) {
		fields["wholesale_prices"] = wholesalePrices
	}
	return nil
}

// markUpstreamUnavailable 原子下架商品和规格、清零缓存；保留映射开关以继续发现恢复。
func (s *Service) markUpstreamUnavailable(mapping *mappingdomain.Mapping, status string, observedAt time.Time) error {
	if mapping == nil {
		return mappingcontract.ErrMappingNotFound
	}
	if err := s.persistAvailability(mapping, &upstream.UpstreamProduct{ID: mapping.UpstreamProductID}, status, observedAt); err != nil {
		return err
	}
	logger.Infow("upstream_product_unavailable", "mapping_id", mapping.ID,
		"connection_id", mapping.ConnectionID, "upstream_product_id", mapping.UpstreamProductID,
		"local_product_id", mapping.LocalProductID, "status", status)
	return nil
}

// SyncAllStock 同步所有活跃映射的库存（供定时任务调用）
// 使用 Redis 锁防止任务重叠执行，并发调用上游 API 提升吞吐量
func (s *Service) SyncAllStock(cfg settingsintegration.UpstreamSyncConfig) error {
	ctx := context.Background()
	const lockKey = "upstream:sync_stock_running"

	locked, err := cache.SetNX(ctx, lockKey, "1", 30*time.Minute)
	if err != nil {
		logger.Warnw("sync_stock_lock_error", "error", err)
		// Redis 不可用时降级为直接执行
	} else if !locked {
		logger.Debugw("sync_stock_skip_already_running")
		return nil
	}
	defer cache.Del(ctx, lockKey)

	mappings, err := s.mappings.ListAllActive()
	if err != nil {
		return err
	}
	if len(mappings) == 0 {
		return nil
	}

	// ── 按连接分组 ──
	byConn := make(map[uint][]mappingdomain.Mapping)
	for _, m := range mappings {
		byConn[m.ConnectionID] = append(byConn[m.ConnectionID], m)
	}

	var mu sync.Mutex
	var errs []error
	var wg sync.WaitGroup

	// 每个连接并发处理，并发数由配置控制
	concurrency := cfg.SyncConnConcurrency
	if concurrency < 1 {
		concurrency = 1
	}
	sem := make(chan struct{}, concurrency)

	for connID, connMappings := range byConn {
		wg.Add(1)
		sem <- struct{}{}
		go func(connID uint, connMappings []mappingdomain.Mapping) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := s.SyncConnectionStock(connID, connMappings, cfg.SyncPageSize, cfg.SyncMaxPages); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
				logger.Warnw("sync_connection_stock_failed", "connection_id", connID, "error", err)
			}
		}(connID, connMappings)
	}
	wg.Wait()
	return errors.Join(errs...)
}

// EnsureUpstreamStockForOrder 兼容单规格调用，正式购买共用批量核验，查询失败不能放行。
func (s *Service) EnsureUpstreamStockForOrder(localSKUID uint, requiredQty int) error {
	return s.CheckUpstreamPurchasable(context.Background(), []mappingcontract.PurchaseItem{{LocalSKUID: localSKUID, Quantity: requiredQty}})
}

// fullSyncIntervalFloor 保留旧间隔计算的兼容常量；库存任务已改为每轮全量，不再依赖此阈值。
const fullSyncIntervalFloor = 24 * time.Hour

// fullSyncIntervalSyncMultiplier 全量间隔相对增量同步间隔的倍数。
// 例如增量间隔=6h 时，全量间隔=max(24h, 6h*3)=24h；增量=12h 时，全量=max(24h, 36h)=36h。
const fullSyncIntervalSyncMultiplier = 3

// computeFullSyncInterval 保留既有间隔计算接口；SyncConnectionStock 不再使用增量水位。
func (s *Service) computeFullSyncInterval() time.Duration {
	floor := fullSyncIntervalFloor
	if s == nil || s.settings == nil {
		return floor
	}
	syncInterval, err := s.settings.GetUpstreamSyncInterval("")
	if err != nil || syncInterval <= 0 {
		return floor
	}
	scaled := syncInterval * time.Duration(fullSyncIntervalSyncMultiplier)
	if scaled > floor {
		return scaled
	}
	return floor
}

// SyncConnectionStock 每轮读取完整列表。列表缺失只触发详情复核，绝不直接推断删除。
// 分页不完整时仍刷新已取得商品，其余保留；网络和写入失败进入任务汇总错误。
func (s *Service) SyncConnectionStock(connectionID uint, connMappings []mappingdomain.Mapping, pageSize int, maxPages int) error {
	started := time.Now()
	conn, err := s.connections.GetByID(connectionID)
	if err != nil {
		return fmt.Errorf("get connection %d: %w", connectionID, err)
	}
	if conn == nil {
		return siteconnectioncontract.ErrNotFound
	}
	adapter, err := s.connections.GetAdapter(conn)
	if err != nil {
		return err
	}
	if pageSize <= 0 || maxPages <= 0 {
		return fmt.Errorf("invalid sync pagination")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	products := make(map[uint]upstream.UpstreamProduct)
	// 库存只扫描未过滤的全站目录。分页漂移时不消费异常页，也不做缺失推断。
	scan := catalogScan{size: pageSize, includeInactive: true, maxPages: maxPages}
	var failures []error
	updated, missing, inactive, deleted, skipped, failed := 0, 0, 0, 0, 0, 0
	// 记录持续缺席的停售商品，按站点判断是否需要额外详情复核，避免每轮逐条重查。
	var missingStopped int
	var oldestStoppedSeconds int64
	logger.Infow("sync_connection_stock_started", "connection_id", connectionID, "mappings", len(connMappings))
	for !scan.complete {
		pageCtx, pageCancel := context.WithTimeout(ctx, 2*time.Minute)
		items, listErr := scan.next(pageCtx, adapter)
		pageCancel()
		if listErr != nil {
			failures = append(failures, fmt.Errorf("list page %d: %w", scan.page+1, listErr))
			break
		}
		if scan.invalid {
			failures = append(failures, fmt.Errorf("%w: stock scan %s", upstream.ErrUpstreamInvalidResponse, scan.reason))
			break
		}
		for _, product := range items {
			products[product.ID] = product
		}
	}
	parents, priceReady := s.upstreamCategoryParents(ctx, adapter, conn)
	for i := range connMappings {
		mapping := &connMappings[i]
		if mapping.ConnectionID != connectionID {
			failed++
			failures = append(failures, fmt.Errorf("mapping %d: %w", mapping.ID, mappingcontract.ErrMappingNotFound))
			continue
		}
		if !mapping.IsActive {
			skipped++
			continue
		}
		product, exists := products[mapping.UpstreamProductID]
		observedAt := started.UTC()
		if !exists {
			missing++
			if !scan.complete {
				skipped++
				continue
			}
			if mapping.UpstreamStatus == mappingdomain.UpstreamStatusInactive || mapping.UpstreamStatus == mappingdomain.UpstreamStatusDeleted {
				missingStopped++
				if mapping.LastSyncedAt != nil {
					oldestStoppedSeconds = max(oldestStoppedSeconds, int64(started.Sub(*mapping.LastSyncedAt).Seconds()))
				}
				skipped++
				continue
			}
			// 已停售且仍缺失不重复请求。仍在售的缺失商品逐个详情复核，沿用适配器节流。
			observedAt = time.Now().UTC()
			detailCtx, detailCancel := context.WithTimeout(ctx, 30*time.Second)
			detail, detailErr := adapter.GetProduct(detailCtx, mapping.UpstreamProductID)
			detailCancel()
			if detailErr != nil {
				status := ""
				if errors.Is(detailErr, upstream.ErrUpstreamProductDeleted) {
					status = mappingdomain.UpstreamStatusDeleted
				}
				if errors.Is(detailErr, upstream.ErrUpstreamProductUnavailable) {
					status = mappingdomain.UpstreamStatusInactive
				}
				if status != "" {
					if writeErr := s.markUpstreamUnavailable(mapping, status, observedAt); writeErr != nil {
						failed++
						failures = append(failures, fmt.Errorf("mapping %d: %w", mapping.ID, writeErr))
					} else if status == mappingdomain.UpstreamStatusDeleted {
						deleted++
					} else {
						inactive++
					}
				} else {
					failed++
					failures = append(failures, fmt.Errorf("mapping %d detail: %w", mapping.ID, detailErr))
					logger.Warnw("sync_missing_product_check_failed", "connection_id", connectionID, "mapping_id", mapping.ID, "upstream_product_id", mapping.UpstreamProductID, "error", detailErr)
				}
				continue
			}
			if detail == nil || detail.ID != mapping.UpstreamProductID {
				failed++
				failures = append(failures, upstream.ErrUpstreamInvalidResponse)
				continue
			}
			product = *detail
		}
		if !product.IsActive {
			if err := s.markUpstreamUnavailable(mapping, mappingdomain.UpstreamStatusInactive, observedAt); err != nil {
				failed++
				failures = append(failures, fmt.Errorf("mapping %d: %w", mapping.ID, err))
			} else {
				inactive++
			}
			continue
		}
		if err := s.syncProductFromData(mapping, conn, &product, &observedAt, parents, priceReady); err != nil {
			failed++
			failures = append(failures, fmt.Errorf("mapping %d: %w", mapping.ID, err))
			logger.Warnw("sync_product_apply_failed", "mapping_id", mapping.ID, "connection_id", connectionID, "error", err)
		} else {
			updated++
		}
	}
	logger.Infow("sync_connection_stock_done", "connection_id", connectionID, "mappings", len(connMappings),
		"upstream_fetched", len(products), "includes_inactive", scan.includesInactive, "fetch_complete", scan.complete,
		"stopped_missing", missingStopped, "stopped_missing_oldest_check_seconds", oldestStoppedSeconds,
		"updated", updated, "missing", missing, "inactive", inactive, "deleted", deleted, "skipped", skipped,
		"failed", failed, "errors", len(failures), "duration_ms", time.Since(started).Milliseconds())
	return errors.Join(failures...)
}

// nil 表示该字段没有可信的更新值，合法的零价仍然写入。
type skuSyncPrices struct {
	source, cost, sale *money.Amount
}

func prepareSyncPrices(mappingID uint, skus []upstream.UpstreamSKU, conn *siteconnectiondomain.Connection, markup decimal.Decimal, applyPrice bool) map[uint]skuSyncPrices {
	quotes := make(map[uint]skuSyncPrices, len(skus))
	for _, sku := range skus {
		price, err := decimal.NewFromString(sku.PriceAmount)
		if err != nil || price.IsNegative() {
			logger.Warnw("sync_sku_price_invalid", "mapping_id", mappingID, "upstream_sku_id", sku.ID)
			continue
		}
		source := money.FromDecimal(price)
		quote := skuSyncPrices{source: &source}
		if conn.ExchangeRate.IsPositive() {
			cost := money.FromDecimal(convertCurrency(price, conn.ExchangeRate))
			quote.cost = &cost
			if applyPrice {
				sale := money.FromDecimal(CalculateLocalPrice(price, conn.ExchangeRate, markup, conn.PriceMarkupAmount.Decimal, conn.PriceMarkupMode, conn.PriceRoundingMode))
				quote.sale = &sale
			}
		}
		quotes[sku.ID] = quote
	}
	return quotes
}

// syncMappedSKU 返回价格是否可用于复售、规格是否有变化。写入失败必须由上层回滚整个定价事务。
func syncMappedSKU(repos mappingcontract.AvailabilityRepositories, localProductID uint, row mappingdomain.SKUMapping, sku upstream.UpstreamSKU, prices skuSyncPrices, autoPrice bool) (ready, changed bool, err error) {
	local, err := repos.SKUs.GetByID(row.LocalSKUID)
	if err != nil {
		return false, false, err
	}
	if local == nil || local.ProductID != localProductID {
		return false, false, fmt.Errorf("local sku %d missing or mismatched", row.LocalSKUID)
	}
	fields := productcontract.SKUSyncFields{
		Specification: (len(local.SpecValuesJSON) > 0 || len(sku.SpecValues) > 0) && !syncJSONEqual(local.SpecValuesJSON, sku.SpecValues),
	}
	local.SpecValuesJSON = sku.SpecValues
	if prices.source != nil && !row.UpstreamPrice.Equal(prices.source.Decimal) {
		if err := repos.SKUMappings.UpdatePrice(row.ID, *prices.source); err != nil {
			return false, false, err
		}
	}
	if prices.cost != nil && !local.CostPriceAmount.Equal(prices.cost.Decimal) {
		local.CostPriceAmount = *prices.cost
		fields.Cost = true
	}
	if autoPrice && prices.sale != nil && !local.PriceAmount.Equal(prices.sale.Decimal) {
		local.PriceAmount = *prices.sale
		fields.Price = true
	}
	changed = fields != (productcontract.SKUSyncFields{})
	if changed {
		if err := repos.SKUs.UpdateSyncFields(local, fields); err != nil {
			return false, false, err
		}
		if (fields.Price || fields.Cost) && local.PriceAmount.LessThan(local.CostPriceAmount.Decimal) {
			logger.Warnw("sync_sku_below_cost", "mapping_id", row.ProductMappingID, "local_sku_id", local.ID, "price", local.PriceAmount.String(), "cost", local.CostPriceAmount.String())
		}
	}
	if autoPrice {
		return prices.sale != nil, changed, nil
	}
	return !local.PriceAmount.IsNegative(), changed, nil
}

// syncProductFromData 先保存停售，再将复售、规格与价格在同一事务提交。
// 元数据写入失败不能撤销已确认的停售，也不能提前释放待复售的旧价格。
func (s *Service) syncProductFromData(mapping *mappingdomain.Mapping, conn *siteconnectiondomain.Connection, product *upstream.UpstreamProduct, observedAt *time.Time, parents map[uint]uint, applyPrice bool) error {
	if product == nil || product.ID != mapping.UpstreamProductID || conn.ID != mapping.ConnectionID {
		return upstream.ErrUpstreamInvalidResponse
	}
	// PostgreSQL 时间戳精度为微秒，两个事务必须使用同一可精确落库的时间，
	// 避免第一笔写入向上舍入后，第二笔将自己的快照误判为过期。
	at := observedAt.UTC().Truncate(time.Microsecond)
	status := mappingdomain.UpstreamStatusActive
	if !product.IsActive {
		status = mappingdomain.UpstreamStatusInactive
	}
	if err := s.persistAvailability(mapping, product, status, at); err != nil {
		return err
	}
	if !product.IsActive {
		return nil
	}
	validRate := conn.ExchangeRate.IsPositive()
	if !validRate {
		logger.Warnw("sync_exchange_rate_invalid", "connection_id", conn.ID, "mapping_id", mapping.ID)
	}
	if applyPrice && !categoryPricingReady(conn, product.CategoryID, parents) {
		applyPrice = false
		logger.Warnw("sync_category_path_incomplete", "mapping_id", mapping.ID, "category_id", product.CategoryID)
	}
	applyPrice = validRate && applyPrice && supportedPriceMarkupMode(conn)
	updateSalePrice := conn.AutoSyncPrice && applyPrice
	markup := ResolveCategoryMarkup(conn.PriceMarkupPercent, conn.CategoryMarkups, product.CategoryID, parents)
	prices := prepareSyncPrices(mapping.ID, product.SKUs, conn, markup, applyPrice)
	// 第一阶段已落库明确的停售。第二阶段只允许定价完整的规格复售，
	// 待定价属于业务结果，提交其他规格及有效成本后再向调用方报告。
	recoverable := make(map[uint]bool)
	var pending []error
	err := s.persistAvailabilityAndSync(mapping, product, status, at, recoverable, func(repos mappingcontract.AvailabilityRepositories, fresh *mappingdomain.Mapping) error {
		local, err := repos.Products.GetByID(strconv.FormatUint(uint64(fresh.LocalProductID), 10))
		if err != nil {
			return err
		}
		if local == nil {
			return mappingcontract.ErrMappingNotFound
		}
		fields := map[string]interface{}{}
		skuChanged := false
		if product.ManualFormSchema != nil && !syncJSONEqual(local.ManualFormSchemaJSON, product.ManualFormSchema) {
			fields["manual_form_schema_json"] = product.ManualFormSchema
		}
		rows, err := repos.SKUMappings.ListByProductMapping(fresh.ID)
		if err != nil {
			return err
		}
		// 同一个上游规格可对应多个本地 SKU，逐一计算和检查复售条件。
		byID := make(map[uint][]mappingdomain.SKUMapping, len(rows))
		for _, row := range rows {
			byID[row.UpstreamSKUID] = append(byID[row.UpstreamSKUID], row)
		}
		for _, sku := range product.SKUs {
			quote := prices[sku.ID]
			if mapped := byID[sku.ID]; len(mapped) > 0 {
				for _, row := range mapped {
					ready, changed, err := syncMappedSKU(repos, local.ID, row, sku, quote, conn.AutoSyncPrice)
					if err != nil {
						return err
					}
					skuChanged = skuChanged || changed
					if !sku.IsActive || row.UpstreamIsActive {
						continue
					}
					if ready {
						recoverable[row.LocalSKUID] = true
					} else {
						pending = append(pending, fmt.Errorf("%w: SKU %d awaiting pricing", mappingcontract.ErrUpstreamCheckFailed, row.LocalSKUID))
					}
				}
				continue
			}
			// 新规格首次定价与已有规格自动改价开关无关。
			if quote.sale == nil {
				continue
			}
			newSKU := productdomain.ProductSKU{ProductID: local.ID, SKUCode: sku.SKUCode, SpecValuesJSON: sku.SpecValues,
				PriceAmount: *quote.sale, CostPriceAmount: *quote.cost, IsActive: local.IsActive && fresh.IsActive && sku.IsActive}
			if err := createUpstreamSKU(repos.SKUs, &newSKU); err != nil {
				return err
			}
			row := &mappingdomain.SKUMapping{ProductMappingID: fresh.ID, LocalSKUID: newSKU.ID, UpstreamSKUID: sku.ID,
				UpstreamPrice: *quote.source, UpstreamIsActive: false,
				UpstreamStock: 0, StockSyncedAt: &at}
			if err := createUpstreamSKUMapping(repos.SKUMappings, row); err != nil {
				return err
			}

			skuChanged = true
			if sku.IsActive {
				recoverable[row.LocalSKUID] = true
			}
		}
		bound := &Service{products: repos.Products, skus: repos.SKUs, skuMappings: repos.SKUMappings}
		if validRate {
			if err := bound.collectProductPrices(local, updateSalePrice, fields); err != nil {
				return err
			}
		}
		fulfillment := product.FulfillmentType
		if fulfillment != constants.FulfillmentTypeAuto {
			fulfillment = constants.FulfillmentTypeManual
		}
		if fresh.UpstreamCategoryID != product.CategoryID || fresh.UpstreamFulfillmentType != fulfillment {
			if err := repos.Mappings.UpdateSyncMetadata(fresh.ID, product.CategoryID, fulfillment); err != nil {
				return err
			}
			// 对外展示的交付类型来自映射，变化也必须进入商品增量结果。
			fields["updated_at"] = time.Now().UTC()
		}
		if updateSalePrice && len(product.WholesalePrices) > 0 {
			if err := bound.collectWholesalePrices(fresh, local, conn, product, markup, fields); err != nil {
				if !errors.Is(err, errIncompleteWholesale) {
					return err
				}
				// 阶梯按整件商品替换，任何一项无法转换时保留原整套，暂缓本轮复售。
				clear(recoverable)
				pending = append(pending, fmt.Errorf("%w: %w", mappingcontract.ErrUpstreamCheckFailed, err))
			}
		}
		return bound.applyProductChanges(local.ID, fields, skuChanged)
	})
	if err != nil {
		return err
	}
	mapping.UpstreamCategoryID = product.CategoryID
	return errors.Join(pending...)
}

// 比较序列化结果，兼容数据库解码后的数字类型和 JSON 对象键顺序。
func syncJSONEqual(left, right interface{}) bool {
	a, err := json.Marshal(left)
	if err != nil {
		return false
	}
	b, err := json.Marshal(right)
	return err == nil && bytes.Equal(a, b)
}

// persistAvailability 原子更新库存及停售。at 是发请求前的采样时间，防止旧响应覆盖新拒绝。
// 商品及规格的运营开关独立保存，上游恢复后由目录和交易读取最新映射。
func (s *Service) persistAvailability(expected *mappingdomain.Mapping, product *upstream.UpstreamProduct, status string, at time.Time) error {
	// 单独核验只保留现有可售范围；复售必须经过完整的规格和价格同步。
	return s.persistAvailabilityAndSync(expected, product, status, at, nil, nil)
}

func (s *Service) persistAvailabilityAndSync(expected *mappingdomain.Mapping, product *upstream.UpstreamProduct, status string, at time.Time, recoverable map[uint]bool, synchronize func(mappingcontract.AvailabilityRepositories, *mappingdomain.Mapping) error) error {
	unit, ok := s.transactions.(mappingcontract.AvailabilityUnitOfWork)
	if !ok {
		return fmt.Errorf("availability transaction is required")
	}
	if product == nil || product.ID != expected.UpstreamProductID {
		return upstream.ErrUpstreamInvalidResponse
	}
	mappingID := expected.ID
	byID := make(map[uint]upstream.UpstreamSKU, len(product.SKUs))
	if product.IsActive {
		for _, sku := range product.SKUs {
			if _, exists := byID[sku.ID]; sku.ID == 0 || exists || sku.StockQuantity < -1 {
				return upstream.ErrUpstreamInvalidResponse
			}
			byID[sku.ID] = sku
		}
	}
	var priorStatus string
	var persistedStatus string
	var changedSKUs int
	err := unit.WithinAvailabilityTransaction(func(repos mappingcontract.AvailabilityRepositories) error {
		mapping, err := repos.Mappings.GetByIDForUpdate(mappingID)
		if err != nil {
			return err
		}
		if mapping == nil || mapping.LocalProductID != expected.LocalProductID || mapping.UpstreamProductID != expected.UpstreamProductID || mapping.ConnectionID != expected.ConnectionID {
			return mappingcontract.ErrMappingNotFound
		}
		if mapping.LastSyncedAt != nil && mapping.LastSyncedAt.After(at) {
			return fmt.Errorf("mapping %d has newer availability", mappingID)
		}
		priorStatus = mapping.UpstreamStatus
		if synchronize != nil {
			if err := synchronize(repos, mapping); err != nil {
				return err
			}
		}
		nextStatus := status
		if len(recoverable) == 0 && status == mappingdomain.UpstreamStatusActive && !mappingcontract.IsUpstreamProductActive(priorStatus) {
			nextStatus = priorStatus
		}
		persistedStatus = nextStatus
		// 各入口统一先锁映射、再锁规格，避免 PostgreSQL 并发时形成反向锁等待。
		// 初次核验已经记下本轮时间，第二阶段只写需要复售的映射。
		if synchronize == nil || priorStatus != nextStatus {
			if err := repos.Mappings.UpdateSyncState(mappingID, nextStatus, at); err != nil {
				return err
			}
		}
		local, err := repos.Products.GetByID(strconv.FormatUint(uint64(mapping.LocalProductID), 10))
		if err != nil {
			return err
		}
		if local == nil {
			return mappingcontract.ErrMappingNotFound
		}
		available := mappingcontract.IsUpstreamProductActive(nextStatus) && product.IsActive
		changed := priorStatus != nextStatus
		skuMappings, err := repos.SKUMappings.ListByProductMapping(mappingID)
		if err != nil {
			return err
		}
		for _, sm := range skuMappings {
			sku, found := byID[sm.UpstreamSKUID]
			active, stock := available && found && sku.IsActive && (sm.UpstreamIsActive || recoverable[sm.LocalSKUID]), 0
			if active {
				stock = sku.StockQuantity
			}
			if synchronize != nil && sm.UpstreamIsActive == active && sm.UpstreamStock == stock {
				continue
			}
			if sm.UpstreamIsActive != active {
				changedSKUs++
			}
			changed = changed || sm.UpstreamIsActive != active || sm.UpstreamStock != stock
			if err := repos.SKUMappings.UpdateStockState(sm.ID, stock, active, at); err != nil {
				return err
			}
		}
		if changed {
			// 下游按商品更新时间拉取变更，只在状态或库存实际变化时推进。
			return repos.Products.QuickUpdate(strconv.FormatUint(uint64(local.ID), 10), map[string]interface{}{"updated_at": time.Now().UTC()})
		}
		return nil
	})
	if err != nil {
		logger.Warnw("upstream_availability_write_failed", "mapping_id", mappingID, "status", status, "error", err)
	} else {
		expected.UpstreamStatus, expected.LastSyncedAt = persistedStatus, &at
		if priorStatus == persistedStatus && changedSKUs == 0 {
			return nil
		}
		logger.Infow("upstream_availability_changed", "mapping_id", mappingID,
			"upstream_product_id", product.ID, "previous_status", priorStatus, "status", persistedStatus,
			"changed_skus", changedSKUs, "observed_at", at)
	}
	return err
}

type purchaseMapping struct {
	mapping *mappingdomain.Mapping
	items   map[uint]int
}

// CheckUpstreamPurchasable 对正式购买作失败即阻断的核验，不修改售价或创建规格。
// 一次核验按上游商品复用详情，按上游规格汇总数量；缓存充足和无限库存都需核验状态。
func (s *Service) CheckUpstreamPurchasable(ctx context.Context, items []mappingcontract.PurchaseItem) error {
	if len(items) == 0 {
		return nil
	}
	if s == nil || s.skuMappings == nil || s.mappings == nil || s.products == nil || s.skus == nil {
		return mappingcontract.ErrUpstreamCheckFailed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	remote := true
	if s.settings != nil {
		if cfg, err := s.settings.GetUpstreamSyncConfig(""); err == nil {
			remote = cfg.PreOrderStockCheckEnabled
		}
	}
	groups := make(map[uint]*purchaseMapping)
	totals := make(map[string]int)
	for _, item := range items {
		if item.LocalSKUID == 0 || item.Quantity <= 0 {
			return mappingcontract.ErrUpstreamCheckFailed
		}
		sku, err := s.skus.GetByID(item.LocalSKUID)
		if err != nil {
			return fmt.Errorf("%w: %v", mappingcontract.ErrUpstreamCheckFailed, err)
		}
		if sku == nil || !sku.IsActive || (item.ProductID != 0 && sku.ProductID != item.ProductID) {
			return mappingcontract.ErrUpstreamProductNotFound
		}
		local, err := s.products.GetByID(strconv.FormatUint(uint64(sku.ProductID), 10))
		if err != nil {
			return fmt.Errorf("%w: %v", mappingcontract.ErrUpstreamCheckFailed, err)
		}
		if local == nil || !local.IsActive {
			return mappingcontract.ErrUpstreamProductNotFound
		}
		if local.FulfillmentType != constants.FulfillmentTypeUpstream {
			continue
		}
		sm, err := s.skuMappings.GetByLocalSKUID(item.LocalSKUID)
		if err != nil {
			return fmt.Errorf("%w: %v", mappingcontract.ErrUpstreamCheckFailed, err)
		}
		if sm == nil {
			return mappingcontract.ErrMappingNotFound
		}
		mapping, err := s.mappings.GetByID(sm.ProductMappingID)
		if err != nil {
			return fmt.Errorf("%w: %v", mappingcontract.ErrUpstreamCheckFailed, err)
		}
		if mapping == nil || mapping.LocalProductID != local.ID {
			return mappingcontract.ErrMappingNotFound
		}
		if !mapping.IsActive {
			return mappingcontract.ErrMappingInactive
		}
		if !mappingcontract.IsUpstreamProductActive(mapping.UpstreamStatus) || !sm.UpstreamIsActive {
			return mappingcontract.ErrUpstreamProductNotFound
		}
		group := groups[mapping.ID]
		if group == nil {
			group = &purchaseMapping{mapping: mapping, items: make(map[uint]int)}
			groups[mapping.ID] = group
		}
		group.items[sm.UpstreamSKUID] += item.Quantity
		key := fmt.Sprintf("%d/%d", mapping.ConnectionID, sm.UpstreamSKUID)
		totals[key] += item.Quantity
	}
	type observation struct {
		product *upstream.UpstreamProduct
		at      time.Time
	}
	products := make(map[string]observation)
	for _, group := range groups {
		mapping := group.mapping
		if !remote {
			rows, err := s.skuMappings.ListByProductMapping(mapping.ID)
			if err != nil {
				return mappingcontract.ErrUpstreamCheckFailed
			}
			byID := make(map[uint]mappingdomain.SKUMapping, len(rows))
			for _, sm := range rows {
				byID[sm.UpstreamSKUID] = sm
			}
			for id := range group.items {
				sm, exists := byID[id]
				if !exists || !sm.UpstreamIsActive {
					return mappingcontract.ErrUpstreamProductNotFound
				}
				if sm.UpstreamStock < -1 {
					return mappingcontract.ErrUpstreamCheckFailed
				}
				if sm.UpstreamStock >= 0 && sm.UpstreamStock < totals[fmt.Sprintf("%d/%d", mapping.ConnectionID, id)] {
					return mappingcontract.ErrUpstreamStockInsufficient
				}
			}
			continue
		}
		key := fmt.Sprintf("%d/%d", mapping.ConnectionID, mapping.UpstreamProductID)
		cached := products[key]
		product, at := cached.product, cached.at
		if product == nil {
			at = time.Now().UTC()
		}
		if product == nil {
			if s.connections == nil {
				return mappingcontract.ErrUpstreamCheckFailed
			}
			conn, err := s.connections.GetByID(mapping.ConnectionID)
			if err != nil || conn == nil {
				return mappingcontract.ErrUpstreamCheckFailed
			}
			adapter, err := s.connections.GetAdapter(conn)
			if err != nil {
				return mappingcontract.ErrUpstreamCheckFailed
			}
			product, err = adapter.GetProduct(ctx, mapping.UpstreamProductID)
			if err != nil {
				status := ""
				if errors.Is(err, upstream.ErrUpstreamProductDeleted) {
					status = mappingdomain.UpstreamStatusDeleted
				}
				if errors.Is(err, upstream.ErrUpstreamProductUnavailable) {
					status = mappingdomain.UpstreamStatusInactive
				}
				if status != "" {
					if writeErr := s.markUpstreamUnavailable(mapping, status, at); writeErr != nil {
						return fmt.Errorf("%w: %v", mappingcontract.ErrUpstreamCheckFailed, writeErr)
					}
					return mappingcontract.ErrUpstreamProductNotFound
				}
				logger.Warnw("upstream_purchase_check_failed", "mapping_id", mapping.ID, "connection_id", mapping.ConnectionID, "error", err)
				return fmt.Errorf("%w: %v", mappingcontract.ErrUpstreamCheckFailed, err)
			}
			if product == nil || product.ID != mapping.UpstreamProductID {
				return mappingcontract.ErrUpstreamCheckFailed
			}
			products[key] = observation{product: product, at: at}
		}
		status := mappingdomain.UpstreamStatusActive
		if !product.IsActive {
			status = mappingdomain.UpstreamStatusInactive
		}
		if err := s.persistAvailability(mapping, product, status, at); err != nil {
			return fmt.Errorf("%w: %v", mappingcontract.ErrUpstreamCheckFailed, err)
		}
		if !product.IsActive {
			return mappingcontract.ErrUpstreamProductNotFound
		}
		byID := make(map[uint]upstream.UpstreamSKU, len(product.SKUs))
		for _, sku := range product.SKUs {
			byID[sku.ID] = sku
		}
		for id := range group.items {
			sku, exists := byID[id]
			if !exists || !sku.IsActive {
				return mappingcontract.ErrUpstreamProductNotFound
			}
			if sku.StockQuantity < -1 {
				return mappingcontract.ErrUpstreamCheckFailed
			}
			if sku.StockQuantity >= 0 && sku.StockQuantity < totals[fmt.Sprintf("%d/%d", mapping.ConnectionID, id)] {
				return mappingcontract.ErrUpstreamStockInsufficient
			}
		}
	}
	return nil
}

// ReportUpstreamUnavailable 消费采购的结构化拒绝，仅更新被拒绝商品或规格。
// 库存不足只更新库存，其余拒绝暂停对应上游商品或规格。
func (s *Service) ReportUpstreamUnavailable(ctx context.Context, productID, skuID uint, code string) error {
	code = strings.ToLower(strings.TrimSpace(code))
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	mapping, err := s.mappings.GetByLocalProductID(productID)
	if err != nil {
		return err
	}
	if mapping == nil {
		return mappingcontract.ErrMappingNotFound
	}
	at := time.Now().UTC()
	switch code {
	case "product_not_found", "product_unavailable", "product_deleted":
		status := mappingdomain.UpstreamStatusInactive
		if code == "product_deleted" {
			status = mappingdomain.UpstreamStatusDeleted
		}
		return s.markUpstreamUnavailable(mapping, status, at)
	case "sku_not_found", "sku_deleted", "sku_unavailable", "product_out_of_stock", "sku_out_of_stock", "insufficient_stock":
		unit, ok := s.transactions.(mappingcontract.AvailabilityUnitOfWork)
		if !ok {
			return fmt.Errorf("availability transaction is required")
		}
		outOfStock := code == "product_out_of_stock" || code == "sku_out_of_stock" || code == "insufficient_stock"
		err := unit.WithinAvailabilityTransaction(func(repos mappingcontract.AvailabilityRepositories) error {
			fresh, err := repos.Mappings.GetByIDForUpdate(mapping.ID)
			if err != nil {
				return err
			}
			if fresh == nil {
				return mappingcontract.ErrMappingNotFound
			}
			// 与商品同步保持相同锁顺序，旧状态和后续任一步失败都整体回滚。
			if err := repos.Mappings.UpdateSyncState(mapping.ID, fresh.UpstreamStatus, at); err != nil {
				return err
			}
			sm, err := repos.SKUMappings.GetByLocalSKUID(skuID)
			if err != nil {
				return err
			}
			if sm == nil || sm.ProductMappingID != mapping.ID {
				return mappingcontract.ErrMappingNotFound
			}
			active := outOfStock && sm.UpstreamIsActive
			if err := repos.SKUMappings.UpdateStockState(sm.ID, 0, active, at); err != nil {
				return err
			}
			if sm.UpstreamIsActive != active || sm.UpstreamStock != 0 {
				return repos.Products.QuickUpdate(strconv.FormatUint(uint64(productID), 10), map[string]interface{}{"updated_at": time.Now().UTC()})
			}
			return nil
		})
		if err == nil {
			logger.Infow("upstream_sku_unavailable", "mapping_id", mapping.ID, "local_sku_id", skuID, "reason", code)
		}
		return err
	default:
		return nil
	}
}
