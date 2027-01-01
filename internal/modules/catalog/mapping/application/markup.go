package application

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	mappingcontract "github.com/dujiao-next/internal/modules/catalog/mapping/contract"
	mappingdomain "github.com/dujiao-next/internal/modules/catalog/mapping/domain"
	siteconnectioncontract "github.com/dujiao-next/internal/modules/siteconnection/contract"
	siteconnectiondomain "github.com/dujiao-next/internal/modules/siteconnection/domain"

	productdomain "github.com/dujiao-next/internal/modules/catalog/product/domain"

	"github.com/dujiao-next/internal/logger"
	"github.com/dujiao-next/internal/shared/money"
	"github.com/dujiao-next/internal/upstream"
)

// categoryPricingReady 区分明确到达根分类与父链断裂。后者不能按默认比例覆盖本地售价。
func categoryPricingReady(conn *siteconnectiondomain.Connection, categoryID uint, parents map[uint]uint) bool {
	if !usesCategoryMarkup(conn) {
		return true
	}
	for depth := 0; categoryID != 0 && depth < maxCategoryDepth; depth++ {
		if raw, exists := conn.CategoryMarkups[strconv.FormatUint(uint64(categoryID), 10)]; exists {
			_, valid := parseCategoryMarkup(raw)
			return valid
		}
		parent, exists := parents[categoryID]
		if !exists {
			return false
		}
		categoryID = parent
	}
	return categoryID == 0
}

// ReapplyMarkup 对指定连接的所有映射商品重新应用加价规则。
// 会访问上游（补齐分类 ID、拉分类树），耗时可能到分钟级，不要放在保存请求里同步调用。
func (s *Service) ReapplyMarkup(connectionID uint) (int, error) {
	conn, err := s.connections.GetByID(connectionID)
	if err != nil {
		return 0, err
	}
	if conn == nil {
		return 0, siteconnectioncontract.ErrNotFound
	}

	if !supportedPriceMarkupMode(conn) {
		return 0, siteconnectioncontract.ErrInvalid
	}
	// 配了分类加价时，先补齐旧映射缺失的上游分类 ID，再取分类树用于继承。
	// 任一步拿不到就整体放弃改价：拿不到父分类只能按默认加价算，
	// 会把「父分类 50%」的商品写成 0%，比不改更糟。
	var categoryParents map[uint]uint
	if usesCategoryMarkup(conn) {
		adapter, adapterErr := s.connections.GetAdapter(conn)
		if adapterErr != nil {
			logger.Warnw("reapply_markup_get_adapter_failed", "connection_id", connectionID, "error", adapterErr)
			return 0, mappingcontract.ErrUpstreamCategoryUnavailable
		}
		mappings, listErr := s.mappings.ListActiveByConnection(connectionID)
		if listErr != nil {
			return 0, listErr
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if !s.backfillUpstreamCategoryIDs(ctx, adapter, connectionID, mappings) {
			return 0, mappingcontract.ErrUpstreamCategoryUnavailable
		}
		parents, ok := s.upstreamCategoryParents(ctx, adapter, conn)
		if !ok {
			return 0, mappingcontract.ErrUpstreamCategoryUnavailable
		}
		categoryParents = parents
	}

	return s.reapplyMarkupPrices(conn, categoryParents)
}

// ReapplyMarkupLocal 只用本地已知的分类 ID 重算，不访问上游。
// 供连接保存这种必须快速返回的路径使用：拿不到父分类的商品只按分类自身配置算；
// 分类 ID 为 0 的旧映射在配了分类加价时直接跳过（无法判断它该用哪个分类的加价，
// 按默认价写回就是错价），留待「重新应用加价」补齐。
func (s *Service) ReapplyMarkupLocal(connectionID uint) (int, error) {
	conn, err := s.connections.GetByID(connectionID)
	if err != nil {
		return 0, err
	}
	if conn == nil {
		return 0, siteconnectioncontract.ErrNotFound
	}
	return s.reapplyMarkupPrices(conn, nil)
}

// reapplyMarkupPrices 按解析好的分类加价重算本地售价。
// categoryParents 为 nil 表示这批加价没有分类树（本地重算路径）：此时无法判断
// 分类 ID 为 0 或需要向父分类继承的映射该用哪个加价，按默认价写回就是错价，
// 一律跳过，留给「重新应用加价」拉完分类树再算。
func (s *Service) reapplyMarkupPrices(conn *siteconnectiondomain.Connection, categoryParents map[uint]uint) (int, error) {
	if !supportedPriceMarkupMode(conn) {
		return 0, siteconnectioncontract.ErrInvalid
	}
	mappings, err := s.mappings.ListActiveByConnection(conn.ID)
	if err != nil {
		return 0, err
	}
	unit, ok := s.transactions.(mappingcontract.AvailabilityUnitOfWork)
	if !ok {
		return 0, errors.New("markup transaction is required")
	}
	started := time.Now()
	logger.Infow("reapply_markup_started", "connection_id", conn.ID, "mappings", len(mappings))
	updated, skipped, failed := 0, 0, 0
	var failures []error
	for _, candidate := range mappings {
		applied := false
		err := unit.WithinAvailabilityTransaction(func(repos mappingcontract.AvailabilityRepositories) error {
			// 先锁映射再读价格，防止同步或采购拒绝与重算交叉写入；不回写映射状态。
			mapping, err := repos.Mappings.GetByIDForUpdate(candidate.ID)
			if err != nil {
				return err
			}
			if mapping == nil || mapping.ConnectionID != conn.ID {
				return mappingcontract.ErrMappingNotFound
			}
			if !mapping.IsActive {
				return nil
			}
			if categoryParents == nil && usesCategoryMarkup(conn) &&
				(mapping.UpstreamCategoryID == 0 || categoryMarkupsNeedParents(conn.CategoryMarkups, mapping.UpstreamCategoryID)) {
				return nil
			}
			if !categoryPricingReady(conn, mapping.UpstreamCategoryID, categoryParents) {
				return mappingcontract.ErrUpstreamCategoryUnavailable
			}
			skuMappings, err := repos.SKUMappings.ListByProductMapping(mapping.ID)
			if err != nil {
				return err
			}
			if len(skuMappings) == 0 {
				return nil
			}
			localProduct, err := repos.Products.GetByID(strconv.FormatUint(uint64(mapping.LocalProductID), 10))
			if err != nil {
				return err
			}
			if localProduct == nil {
				return mappingcontract.ErrMappingNotFound
			}
			markupPercent := ResolveCategoryMarkup(conn.PriceMarkupPercent, conn.CategoryMarkups, mapping.UpstreamCategoryID, categoryParents)
			skuChanged := false
			for _, sm := range skuMappings {
				sku, err := repos.SKUs.GetByID(sm.LocalSKUID)
				if err != nil {
					return err
				}
				if sku == nil || sku.ProductID != mapping.LocalProductID {
					return fmt.Errorf("mapped SKU %d is missing or belongs to another product", sm.LocalSKUID)
				}
				price := CalculateLocalPrice(sm.UpstreamPrice.Decimal, conn.ExchangeRate, markupPercent, conn.PriceMarkupAmount.Decimal, conn.PriceMarkupMode, conn.PriceRoundingMode)
				cost := convertCurrency(sm.UpstreamPrice.Decimal, conn.ExchangeRate)
				if sku.PriceAmount.Equal(price.Round(2)) && sku.CostPriceAmount.Equal(cost.Round(2)) {
					continue
				}
				skuChanged = true
				if err := repos.SKUs.UpdatePrices(sku.ID, money.FromDecimal(price.Round(2)), money.FromDecimal(cost.Round(2))); err != nil {
					return fmt.Errorf("update SKU %d prices: %w", sku.ID, err)
				}
			}
			// 汇总也必须读取本事务写入后的 SKU；任一步失败回滚整件商品，不能留下半套价格。
			bound := &Service{products: repos.Products, skus: repos.SKUs}
			if err := bound.recalcProductPrice(localProduct, skuChanged); err != nil {
				return err
			}
			applied = true
			return nil
		})
		if err != nil {
			failed++
			failures = append(failures, fmt.Errorf("mapping %d: %w", candidate.ID, err))
			logger.Warnw("reapply_markup_product_failed", "connection_id", conn.ID, "mapping_id", candidate.ID,
				"product_id", candidate.LocalProductID, "error", err)
			continue
		}
		if applied {
			updated++
		} else {
			skipped++
		}
	}
	logger.Infow("reapply_markup_done", "connection_id", conn.ID, "updated", updated,
		"skipped", skipped, "failed", failed, "duration_ms", time.Since(started).Milliseconds())
	return updated, errors.Join(failures...)
}

// backfillUpstreamCategoryIDs 为还没有上游分类 ID 的旧映射补齐分类 ID（就地修改 mappings）。
// 一次遍历上游全部商品；没有需要补的映射时不发请求。上游本身未分类的商品拿到的仍是 0，
// 之后每次重算会再拉一遍，但只发生在配置了分类加价的连接上。
// 返回 false 表示列表读取或分类回填写入失败，调用方必须放弃这一轮改价。
func (s *Service) backfillUpstreamCategoryIDs(ctx context.Context, adapter upstream.Adapter, connectionID uint, mappings []mappingdomain.Mapping) bool {
	needs := false
	for i := range mappings {
		if mappings[i].UpstreamCategoryID == 0 {
			needs = true
			break
		}
	}
	if !needs {
		return true
	}
	products, err := listAllUpstreamProducts(ctx, adapter, s.upstreamScanPageSize())
	if err != nil {
		logger.Warnw("backfill_upstream_category_ids_failed", "connection_id", connectionID, "error", err)
		return false
	}
	categoryByProduct := make(map[uint]uint, len(products))
	for _, p := range products {
		categoryByProduct[p.ID] = p.CategoryID
	}
	for i := range mappings {
		if mappings[i].UpstreamCategoryID != 0 {
			continue
		}
		categoryID := categoryByProduct[mappings[i].UpstreamProductID]
		if categoryID == 0 {
			continue
		}
		mappings[i].UpstreamCategoryID = categoryID
		// 只更新这一列：Update 走 db.Save 会整行写回，若这期间定时同步改了
		// 下架状态或 last_synced_at，整行写回会把它们覆盖回旧值。
		if err := s.mappings.UpdateUpstreamCategoryID(mappings[i].ID, categoryID); err != nil {
			logger.Warnw("backfill_upstream_category_id_update_failed",
				"mapping_id", mappings[i].ID, "error", err)
			return false
		}
	}
	return true
}

// recalcProductPrice 显式重算时同时更新最低成本和售价。
func (s *Service) recalcProductPrice(product *productdomain.Product, skuChanged bool) error {
	fields := map[string]interface{}{}
	if err := s.collectProductPrices(product, true, fields); err != nil {
		return err
	}
	return s.applyProductChanges(product.ID, fields, skuChanged)
}

// 即使变更仅影响非最低价 SKU，也需推进商品编辑版本，避免旧表单覆盖已同步数据。
func (s *Service) applyProductChanges(productID uint, fields map[string]interface{}, skuChanged bool) error {
	if len(fields) == 0 {
		if !skuChanged {
			return nil
		}
		fields["updated_at"] = time.Now().UTC()
	}
	return s.products.QuickUpdate(strconv.FormatUint(uint64(productID), 10), fields)
}

func (s *Service) collectProductPrices(product *productdomain.Product, updateSalePrice bool, fields map[string]interface{}) error {
	allSKUs, err := s.skus.ListByProduct(product.ID, true)
	if err != nil {
		return err
	}
	previousPrice, previousCost := product.PriceAmount, product.CostPriceAmount
	if !setMinActiveSKUPrices(product, allSKUs) {
		return nil
	}
	if !updateSalePrice {
		product.PriceAmount = previousPrice
	} else if !previousPrice.Equal(product.PriceAmount.Decimal) {
		fields["price_amount"] = product.PriceAmount
	}
	if !previousCost.Equal(product.CostPriceAmount.Decimal) {
		fields["cost_price_amount"] = product.CostPriceAmount
	}
	return nil
}

// setMinActiveSKUPrices 从已加载的 SKU 汇总售价和成本，不进行数据库查询。
func setMinActiveSKUPrices(product *productdomain.Product, skus []productdomain.ProductSKU) bool {
	found := false
	for _, sku := range skus {
		if !sku.IsActive {
			continue
		}
		if !found || sku.PriceAmount.LessThan(product.PriceAmount.Decimal) {
			product.PriceAmount = sku.PriceAmount
		}
		if !found || sku.CostPriceAmount.LessThan(product.CostPriceAmount.Decimal) {
			product.CostPriceAmount = sku.CostPriceAmount
		}
		found = true
	}
	if found {
		product.PriceAmount = money.FromDecimal(product.PriceAmount.Round(2))
		product.CostPriceAmount = money.FromDecimal(product.CostPriceAmount.Round(2))
	}
	return found
}
