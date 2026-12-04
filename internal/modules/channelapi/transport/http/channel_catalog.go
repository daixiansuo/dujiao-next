package channelhttp

import (
	"fmt"
	"math"
	"strings"

	mappingcontract "github.com/dujiao-next/internal/modules/catalog/mapping/contract"
	mappingdomain "github.com/dujiao-next/internal/modules/catalog/mapping/domain"

	productdomain "github.com/dujiao-next/internal/modules/catalog/product/domain"

	"github.com/dujiao-next/internal/constants"
	"github.com/dujiao-next/internal/logger"
	domaincatalog "github.com/dujiao-next/internal/modules/catalog"
	memberlevelapp "github.com/dujiao-next/internal/modules/memberlevel/application"
	"github.com/dujiao-next/internal/platform/http/ginutil"
	"github.com/dujiao-next/internal/shared/jsonmap"
	"github.com/dujiao-next/internal/shared/money"

	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
)

// GetCategories GET /api/v1/channel/catalog/categories?locale=zh-CN
func (h *Handler) GetCategories(c *gin.Context) {
	locale := c.DefaultQuery("locale", "zh-CN")
	defaultLocale := "zh-CN"

	categories, err := h.CategoryService.ListActive()
	if err != nil {
		logger.Errorw("channel_catalog_list_categories", "error", err)
		respondChannelError(c, 500, 500, "internal_error", "error.internal_error", err)
		return
	}

	type categoryItem struct {
		ID           uint   `json:"id"`
		ParentID     uint   `json:"parent_id"`
		Name         string `json:"name"`
		Icon         string `json:"icon"`
		Slug         string `json:"slug"`
		ProductCount int64  `json:"product_count"`
	}

	// 统计每个分类的直接商品数
	directCounts := make(map[uint]int64, len(categories))
	childrenByParent := make(map[uint][]uint)
	for _, cat := range categories {
		count, err := h.CategoryProducts.CountActiveProducts(fmt.Sprintf("%d", cat.ID))
		if err != nil {
			logger.Warnw("channel_catalog_count_products", "category_id", cat.ID, "error", err)
			count = 0
		}
		directCounts[cat.ID] = count
		if cat.ParentID != 0 {
			childrenByParent[cat.ParentID] = append(childrenByParent[cat.ParentID], cat.ID)
		}
	}

	// 保留原有空分类与直接商品数语义，返回可见一级分类下面的完整层级。
	visibleIDs := make(map[uint]bool)
	var includeBranch func(uint)
	includeBranch = func(id uint) {
		if visibleIDs[id] {
			return
		}
		visibleIDs[id] = true
		for _, childID := range childrenByParent[id] {
			includeBranch(childID)
		}
	}
	for _, cat := range categories {
		if cat.ParentID == 0 {
			count := directCounts[cat.ID]
			if count > 0 || len(childrenByParent[cat.ID]) > 0 {
				includeBranch(cat.ID)
			}
		}
	}

	var items []categoryItem
	for _, cat := range categories {
		if !visibleIDs[cat.ID] {
			continue
		}
		items = append(items, categoryItem{
			ID:           cat.ID,
			ParentID:     cat.ParentID,
			Name:         resolveLocalizedJSON(cat.NameJSON, locale, defaultLocale),
			Icon:         cat.Icon,
			Slug:         cat.Slug,
			ProductCount: directCounts[cat.ID],
		})
	}

	respondChannelSuccess(c, gin.H{"items": items})
}

type channelWholesalePrice struct {
	SKUID       uint   `json:"sku_id,omitempty"`
	SKUCode     string `json:"sku_code,omitempty"`
	MinQuantity int    `json:"min_quantity"`
	UnitPrice   string `json:"unit_price"`
}

// loadChannelPriceBook 读一次渠道用户的专属价快照；失败按"没有专属价"处理。
func (h *Handler) loadChannelPriceBook(userID uint) memberlevelapp.UserPriceBook {
	if h.MemberLevelService == nil || userID == 0 {
		return memberlevelapp.UserPriceBook{}
	}
	book, err := h.MemberLevelService.LoadUserPriceBook(userID)
	if err != nil {
		logger.Warnw("channel_catalog_load_user_price_book_failed", "user_id", userID, "error", err)
		return memberlevelapp.UserPriceBook{}
	}
	return book
}

func normalizeChannelWholesalePrices(tiers productdomain.WholesalePriceTiers) []channelWholesalePrice {
	if len(tiers) == 0 {
		return nil
	}
	items := make([]channelWholesalePrice, 0, len(tiers))
	for _, tier := range tiers {
		if tier.MinQuantity <= 0 || tier.UnitPrice.Decimal.LessThanOrEqual(decimal.Zero) {
			continue
		}
		items = append(items, channelWholesalePrice{
			SKUID:       tier.SKUID,
			SKUCode:     tier.SKUCode,
			MinQuantity: tier.MinQuantity,
			UnitPrice:   tier.UnitPrice.String(),
		})
	}
	return items
}

// GetProducts GET /api/v1/channel/catalog/products?locale=zh-CN&category_id=1&page=1&page_size=5
func (h *Handler) GetProducts(c *gin.Context) {
	locale := c.DefaultQuery("locale", "zh-CN")
	defaultLocale := "zh-CN"
	categoryID := c.DefaultQuery("category_id", "")
	page, pageSize := ginutil.ParsePaginationWithBounds(c, "page", "page_size", 5, 20)
	exact := c.DefaultQuery("exact", "") == "1"

	var products []productdomain.Product
	var total int64
	var err error
	if exact {
		products, total, err = h.ProductService.ListPublicExact(categoryID, page, pageSize)
	} else {
		products, total, err = h.ProductService.ListPublic(categoryID, "", page, pageSize)
	}
	if err != nil {
		logger.Errorw("channel_catalog_list_products", "error", err)
		respondChannelError(c, 500, 500, "internal_error", "error.internal_error", err)
		return
	}

	if err := h.ProductService.ApplyAutoStockCounts(products); err != nil {
		logger.Warnw("channel_catalog_apply_stock", "error", err)
	}

	// 批量解析映射商品的真实交付类型，并将上游 SKU 库存写回到本地库存字段
	fulfillmentTypeMap := h.applyUpstreamMappings(products)

	currency, err := h.SettingService.GetSiteCurrency("CNY")
	if err != nil {
		logger.Warnw("channel_catalog_get_currency", "error", err)
		currency = "CNY"
	}

	// 可选：通过 channel_user_id 获取用户会员等级
	var userID, memberLevelID uint
	if cuid := channelUserIDFromQuery(c); cuid != "" {
		user, _, err := h.UserAuthService.ResolveTelegramChannelIdentity(TelegramIdentityInput{
			ChannelUserID: cuid,
		})
		if err == nil && user != nil {
			userID, memberLevelID = user.ID, user.MemberLevelID
		}
	}
	// 专属价整页读一次，避免每个 SKU 都查库。
	priceBook := h.loadChannelPriceBook(userID)

	type productItem struct {
		ID                  uint                    `json:"id"`
		Title               string                  `json:"title"`
		Summary             string                  `json:"summary"`
		ImageURL            string                  `json:"image_url"`
		PriceFrom           string                  `json:"price_from"`
		MemberPriceFrom     string                  `json:"member_price_from,omitempty"`
		WholesalePrices     []channelWholesalePrice `json:"wholesale_prices,omitempty"`
		Currency            string                  `json:"currency"`
		StockStatus         string                  `json:"stock_status"`
		StockCount          int64                   `json:"stock_count"`
		StockDisplayMode    string                  `json:"stock_display_mode"`
		StockDisplay        string                  `json:"stock_display"`
		StockRangeMin       *int                    `json:"stock_range_min"`
		StockRangeMax       *int                    `json:"stock_range_max"`
		StockQuantityHidden bool                    `json:"stock_quantity_hidden"`
		CategoryName        string                  `json:"category_name"`
	}

	items := make([]productItem, 0, len(products))
	for _, p := range products {
		if p.FulfillmentType == constants.FulfillmentTypeUpstream && !p.IsActive {
			continue
		}
		title := resolveLocalizedJSON(p.TitleJSON, locale, defaultLocale)
		desc := resolveLocalizedJSON(p.DescriptionJSON, locale, defaultLocale)
		summary := truncate(stripHTML(desc), 100)

		var imageURL string
		if len(p.Images) > 0 {
			imageURL = string(p.Images[0])
		}

		// 映射商品使用真实交付类型计算库存
		ft := p.FulfillmentType
		if eft, ok := fulfillmentTypeMap[p.ID]; ok {
			ft = eft
		}

		stockCount := domaincatalog.StockQuantity(ft, p.AutoStockAvailable, p.ManualStockTotal)
		stockStatus := domaincatalog.StorefrontStockPolicy().Status(stockCount)
		stockDisplay := domaincatalog.StorefrontStockPolicy().Display(p.StockDisplayMode, stockStatus, stockCount)
		item := productItem{
			ID:                  p.ID,
			Title:               title,
			Summary:             summary,
			ImageURL:            imageURL,
			PriceFrom:           p.PriceAmount.String(),
			WholesalePrices:     normalizeChannelWholesalePrices(p.WholesalePrices),
			Currency:            currency,
			StockStatus:         stockStatus,
			StockCount:          stockCount,
			StockDisplayMode:    stockDisplay.Mode,
			StockDisplay:        stockDisplay.Display,
			StockRangeMin:       stockDisplay.RangeMin,
			StockRangeMax:       stockDisplay.RangeMax,
			StockQuantityHidden: stockDisplay.QuantityHidden,
			CategoryName:        resolveLocalizedJSON(p.Category.NameJSON, locale, defaultLocale),
		}

		// 计算会员价
		if (userID > 0 || memberLevelID > 0) && h.MemberLevelService != nil {
			memberPrice, hit, _ := h.MemberLevelService.ResolveCatalogPrice(priceBook, memberLevelID, p.ID, 0, p.PriceAmount.Decimal)
			if hit && memberPrice.LessThan(p.PriceAmount.Decimal) {
				item.MemberPriceFrom = money.FromDecimal(memberPrice).String()
			}
		}

		items = append(items, item)
	}

	totalPages := int64(math.Ceil(float64(total) / float64(pageSize)))

	respondChannelSuccess(c, gin.H{
		"items":      items,
		"total":      total,
		"page":       page,
		"page_size":  pageSize,
		"total_page": totalPages,
	})
}

// GetProductDetail GET /api/v1/channel/catalog/products/:id?locale=zh-CN
func (h *Handler) GetProductDetail(c *gin.Context) {
	locale := c.DefaultQuery("locale", "zh-CN")
	defaultLocale := "zh-CN"
	id := c.Param("id")

	product, err := h.ProductRepo.GetByID(id)
	if err != nil {
		logger.Errorw("channel_catalog_get_product", "id", id, "error", err)
		respondChannelError(c, 500, 500, "internal_error", "error.internal_error", err)
		return
	}
	if product == nil || !product.IsActive || !product.Category.IsActive {
		respondChannelError(c, 404, 404, "product_not_found", "error.product_not_found", nil)
		return
	}

	// 计算库存（ApplyAutoStockCounts 接受 []productdomain.Product 并修改 slice 元素）
	stockSlice := []productdomain.Product{*product}
	if err := h.ProductService.ApplyAutoStockCounts(stockSlice); err != nil {
		logger.Warnw("channel_catalog_apply_stock_detail", "error", err)
	}
	fulfillmentTypeMap := h.applyUpstreamMappings(stockSlice)
	*product = stockSlice[0]
	if !product.IsActive {
		respondChannelError(c, 404, 404, "product_not_found", "error.product_not_found", nil)
		return
	}

	currency, err := h.SettingService.GetSiteCurrency("CNY")
	if err != nil {
		logger.Warnw("channel_catalog_get_currency_detail", "error", err)
		currency = "CNY"
	}

	effectiveFT := product.FulfillmentType
	if eft, ok := fulfillmentTypeMap[product.ID]; ok {
		effectiveFT = eft
	}

	title := resolveLocalizedJSON(product.TitleJSON, locale, defaultLocale)
	description := stripHTML(resolveLocalizedJSON(product.ContentJSON, locale, defaultLocale))

	var imageURL string
	if len(product.Images) > 0 {
		imageURL = string(product.Images[0])
	}

	// 可选：通过 channel_user_id 获取用户会员等级
	var userID, memberLevelID uint
	if cuid := channelUserIDFromQuery(c); cuid != "" {
		user, _, err := h.UserAuthService.ResolveTelegramChannelIdentity(TelegramIdentityInput{
			ChannelUserID: cuid,
		})
		if err == nil && user != nil {
			userID, memberLevelID = user.ID, user.MemberLevelID
		}
	}
	// 专属价整页读一次，避免每个 SKU 都查库。
	priceBook := h.loadChannelPriceBook(userID)

	type skuItem struct {
		ID                  uint   `json:"id"`
		SKUCode             string `json:"sku_code"`
		SpecValues          string `json:"spec_values"`
		Price               string `json:"price"`
		MemberPrice         string `json:"member_price,omitempty"`
		StockStatus         string `json:"stock_status"`
		StockCount          int64  `json:"stock_count"`
		StockDisplayMode    string `json:"stock_display_mode"`
		StockDisplay        string `json:"stock_display"`
		StockRangeMin       *int   `json:"stock_range_min"`
		StockRangeMax       *int   `json:"stock_range_max"`
		StockQuantityHidden bool   `json:"stock_quantity_hidden"`
	}

	skus := make([]skuItem, 0, len(product.SKUs))
	for _, sku := range product.SKUs {
		if !sku.IsActive {
			continue
		}
		specValues := resolveLocalizedJSON(sku.SpecValuesJSON, locale, defaultLocale)
		stockCount := domaincatalog.StockQuantity(effectiveFT, sku.AutoStockAvailable, sku.ManualStockTotal)
		stockStatus := domaincatalog.StorefrontStockPolicy().Status(stockCount)
		stockDisplay := domaincatalog.StorefrontStockPolicy().Display(product.StockDisplayMode, stockStatus, stockCount)
		si := skuItem{
			ID:                  sku.ID,
			SKUCode:             sku.SKUCode,
			SpecValues:          specValues,
			Price:               sku.PriceAmount.String(),
			StockStatus:         stockStatus,
			StockCount:          stockCount,
			StockDisplayMode:    stockDisplay.Mode,
			StockDisplay:        stockDisplay.Display,
			StockRangeMin:       stockDisplay.RangeMin,
			StockRangeMax:       stockDisplay.RangeMax,
			StockQuantityHidden: stockDisplay.QuantityHidden,
		}
		if (userID > 0 || memberLevelID > 0) && h.MemberLevelService != nil {
			memberPrice, hit, _ := h.MemberLevelService.ResolveCatalogPrice(priceBook, memberLevelID, product.ID, sku.ID, sku.PriceAmount.Decimal)
			if hit && memberPrice.LessThan(sku.PriceAmount.Decimal) {
				si.MemberPrice = money.FromDecimal(memberPrice).String()
			}
		}
		skus = append(skus, si)
	}

	// 商品级会员价
	var memberPriceFrom string
	if (userID > 0 || memberLevelID > 0) && h.MemberLevelService != nil {
		mp, hit, _ := h.MemberLevelService.ResolveCatalogPrice(priceBook, memberLevelID, product.ID, 0, product.PriceAmount.Decimal)
		if hit && mp.LessThan(product.PriceAmount.Decimal) {
			memberPriceFrom = money.FromDecimal(mp).String()
		}
	}

	stockCount := domaincatalog.StockQuantity(effectiveFT, product.AutoStockAvailable, product.ManualStockTotal)
	stockStatus := domaincatalog.StorefrontStockPolicy().Status(stockCount)
	stockDisplay := domaincatalog.StorefrontStockPolicy().Display(product.StockDisplayMode, stockStatus, stockCount)
	respondChannelSuccess(c, gin.H{
		"id":                    product.ID,
		"category_id":           product.CategoryID,
		"title":                 title,
		"description":           description,
		"image_url":             imageURL,
		"price_from":            product.PriceAmount.String(),
		"member_price_from":     memberPriceFrom,
		"wholesale_prices":      normalizeChannelWholesalePrices(product.WholesalePrices),
		"currency":              currency,
		"stock_status":          stockStatus,
		"stock_count":           stockCount,
		"stock_display_mode":    stockDisplay.Mode,
		"stock_display":         stockDisplay.Display,
		"stock_range_min":       stockDisplay.RangeMin,
		"stock_range_max":       stockDisplay.RangeMax,
		"stock_quantity_hidden": stockDisplay.QuantityHidden,
		"category_name":         resolveLocalizedJSON(product.Category.NameJSON, locale, defaultLocale),
		"fulfillment_type":      effectiveFT,
		"min_purchase_quantity": normalizeChannelMinPurchaseQuantity(product.MinPurchaseQuantity),
		"max_purchase_quantity": normalizeChannelMaxPurchaseQuantity(product.MaxPurchaseQuantity),
		"manual_form_schema":    normalizeChannelManualFormSchema(product.ManualFormSchemaJSON, locale, defaultLocale),
		"purchase_note":         "",
		"skus":                  skus,
	})
}

func normalizeChannelManualFormSchema(schema jsonmap.JSON, locale, defaultLocale string) gin.H {
	fieldsRaw, ok := schema["fields"]
	if !ok {
		return gin.H{"fields": []gin.H{}}
	}

	fieldList, ok := fieldsRaw.([]interface{})
	if !ok {
		return gin.H{"fields": []gin.H{}}
	}

	fields := make([]gin.H, 0, len(fieldList))
	for _, rawField := range fieldList {
		fieldMap, ok := rawField.(map[string]interface{})
		if !ok {
			continue
		}

		field := gin.H{}
		if key, ok := fieldMap["key"].(string); ok {
			field["key"] = key
		}
		if typeValue, ok := fieldMap["type"].(string); ok {
			field["type"] = typeValue
		}
		if required, ok := fieldMap["required"].(bool); ok {
			field["required"] = required
		}
		if label := localizedFieldText(fieldMap["label"], locale, defaultLocale); label != "" {
			field["label"] = label
		}
		if placeholder := localizedFieldText(fieldMap["placeholder"], locale, defaultLocale); placeholder != "" {
			field["placeholder"] = placeholder
		}
		if regex, ok := fieldMap["regex"].(string); ok && strings.TrimSpace(regex) != "" {
			field["regex"] = regex
		}
		if minValue, ok := fieldMap["min"]; ok {
			field["min"] = minValue
		}
		if maxValue, ok := fieldMap["max"]; ok {
			field["max"] = maxValue
		}
		if maxLen, ok := fieldMap["max_len"]; ok {
			field["max_len"] = maxLen
		}
		if options, ok := fieldMap["options"].([]string); ok {
			field["options"] = options
		} else if optionsRaw, ok := fieldMap["options"].([]interface{}); ok {
			options := make([]string, 0, len(optionsRaw))
			for _, rawOption := range optionsRaw {
				option := strings.TrimSpace(fmt.Sprintf("%v", rawOption))
				if option == "" || option == "<nil>" {
					continue
				}
				options = append(options, option)
			}
			if len(options) > 0 {
				field["options"] = options
			}
		}

		fields = append(fields, field)
	}

	return gin.H{"fields": fields}
}

func localizedFieldText(raw interface{}, locale, defaultLocale string) string {
	switch value := raw.(type) {
	case string:
		return strings.TrimSpace(value)
	case jsonmap.JSON:
		return strings.TrimSpace(resolveLocalizedJSON(value, locale, defaultLocale))
	case map[string]interface{}:
		return strings.TrimSpace(resolveLocalizedJSON(jsonmap.JSON(value), locale, defaultLocale))
	default:
		text := strings.TrimSpace(fmt.Sprintf("%v", raw))
		if text == "<nil>" {
			return ""
		}
		return text
	}
}

func normalizeChannelMaxPurchaseQuantity(value int) int {
	if value <= 0 {
		return 0
	}
	return value
}

func normalizeChannelMinPurchaseQuantity(value int) int {
	if value <= 0 {
		return 0
	}
	return value
}

// applyUpstreamMappings 一次性完成 upstream 映射商品的处理：
//  1. 批量解析每个映射商品的真实交付类型（auto / manual）；
//  2. 批量拉取 SKU 映射，并将上游库存写回 Product/SKU 的本地库存字段，
//     使下游共享库存策略无需感知 upstream 即可正确工作。
//
// 返回 productID -> displayFulfillmentType 映射，调用方据此决定对外展示的交付类型。
// 必须在 ApplyAutoStockCounts 之后调用。
//
// 映射缺失或无法读取时关闭对外销售状态。
func (h *Handler) applyUpstreamMappings(products []productdomain.Product) map[uint]string {
	ftMap := make(map[uint]string)

	var mappedIDs []uint
	for _, p := range products {
		if p.FulfillmentType == constants.FulfillmentTypeUpstream {
			mappedIDs = append(mappedIDs, p.ID)
		}
	}
	if len(mappedIDs) == 0 {
		return ftMap
	}

	if h.ProductMappingRepo == nil || h.SKUMappingRepo == nil {
		stopMappedProducts(products)
		return ftMap
	}
	mappings, err := h.ProductMappingRepo.ListByLocalProductIDs(mappedIDs)
	if err != nil {
		logger.Warnw("channel_catalog_list_product_mappings", "error", err)
		stopMappedProducts(products)
		return ftMap
	}

	mappingByProduct := make(map[uint]*mappingdomain.Mapping, len(mappings))
	mappingIDs := make([]uint, 0, len(mappings))
	for i := range mappings {
		m := &mappings[i]
		mappingByProduct[m.LocalProductID] = m
		mappingIDs = append(mappingIDs, m.ID)
		ft := m.UpstreamFulfillmentType
		if ft != constants.FulfillmentTypeAuto {
			ft = constants.FulfillmentTypeManual
		}
		ftMap[m.LocalProductID] = ft
	}

	skuMappings, err := h.SKUMappingRepo.ListByProductMappingIDs(mappingIDs)
	if err != nil {
		logger.Warnw("channel_catalog_list_sku_mappings", "error", err)
		stopMappedProducts(products)
		return ftMap
	}

	// 按 productMappingID 分桶
	skusByMapping := make(map[uint][]*mappingdomain.SKUMapping, len(mappingIDs))
	for i := range skuMappings {
		sm := &skuMappings[i]
		skusByMapping[sm.ProductMappingID] = append(skusByMapping[sm.ProductMappingID], sm)
	}

	for i := range products {
		p := &products[i]
		if p.FulfillmentType != constants.FulfillmentTypeUpstream {
			continue
		}
		mapping := mappingByProduct[p.ID]
		if !p.IsActive || mapping == nil || !mapping.IsActive || !mappingcontract.IsUpstreamProductActive(mapping.UpstreamStatus) {
			p.IsActive = false
			p.SKUs = nil
			continue
		}
		displayType := ftMap[p.ID]

		smByLocal := make(map[uint]*mappingdomain.SKUMapping)
		for _, sm := range skusByMapping[mapping.ID] {
			smByLocal[sm.LocalSKUID] = sm
		}

		hasUnlimited := false
		totalStock := 0
		activeSKUs := make([]productdomain.ProductSKU, 0, len(p.SKUs))
		for _, sku := range p.SKUs {
			sm, ok := smByLocal[sku.ID]
			if !sku.IsActive || !ok || !sm.UpstreamIsActive || sm.UpstreamStock < -1 {
				continue
			}
			writeSKUStock(&sku, displayType, sm.UpstreamStock)
			activeSKUs = append(activeSKUs, sku)
			if sm.UpstreamStock == -1 {
				hasUnlimited = true
			} else {
				totalStock += sm.UpstreamStock
			}
		}
		p.SKUs = activeSKUs
		if len(activeSKUs) > 0 {
			p.PriceAmount = activeSKUs[0].PriceAmount
			for _, sku := range activeSKUs[1:] {
				if sku.PriceAmount.LessThan(p.PriceAmount.Decimal) {
					p.PriceAmount = sku.PriceAmount
				}
			}
		}

		switch {
		case len(activeSKUs) == 0:
			p.IsActive = false
			writeProductStock(p, displayType, 0)
		case hasUnlimited:
			writeProductStock(p, displayType, -1)
		default:
			writeProductStock(p, displayType, totalStock)
		}
	}

	return ftMap
}

// writeProductStock 按 displayType 把库存值写回 Product 的对应字段。stock<0 表示无限。
func writeProductStock(p *productdomain.Product, displayType string, stock int) {
	if displayType == constants.FulfillmentTypeAuto {
		if stock < 0 {
			p.AutoStockAvailable = -1
		} else {
			p.AutoStockAvailable = int64(stock)
		}
		return
	}
	if stock < 0 {
		p.ManualStockTotal = constants.ManualStockUnlimited
	} else {
		p.ManualStockTotal = stock
	}
}

// writeSKUStock 同 writeProductStock，作用于 SKU。
func writeSKUStock(sku *productdomain.ProductSKU, displayType string, stock int) {
	if displayType == constants.FulfillmentTypeAuto {
		if stock < 0 {
			sku.AutoStockAvailable = -1
		} else {
			sku.AutoStockAvailable = int64(stock)
		}
		return
	}
	if stock < 0 {
		sku.ManualStockTotal = constants.ManualStockUnlimited
	} else {
		sku.ManualStockTotal = stock
	}
}

// stopMappedProducts 在映射查询失败时让上游商品及规格退出销售目录。
func stopMappedProducts(products []productdomain.Product) {
	for i := range products {
		if products[i].FulfillmentType == constants.FulfillmentTypeUpstream {
			products[i].IsActive = false
			products[i].SKUs = nil
		}
	}
}
