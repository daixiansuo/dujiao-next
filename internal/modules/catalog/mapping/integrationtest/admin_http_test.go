package integrationtest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	mappingdomain "github.com/dujiao-next/internal/modules/catalog/mapping/domain"

	siteconnectiondomain "github.com/dujiao-next/internal/modules/siteconnection/domain"

	productdomain "github.com/dujiao-next/internal/modules/catalog/product/domain"

	categoryapp "github.com/dujiao-next/internal/modules/catalog/category/application"
	categorydomain "github.com/dujiao-next/internal/modules/catalog/category/domain"

	"github.com/dujiao-next/internal/constants"
	"github.com/dujiao-next/internal/i18n"
	categorygormstore "github.com/dujiao-next/internal/modules/catalog/category/infrastructure/gormstore"
	mappingapp "github.com/dujiao-next/internal/modules/catalog/mapping/application"
	mappingcontract "github.com/dujiao-next/internal/modules/catalog/mapping/contract"
	mappinggormstore "github.com/dujiao-next/internal/modules/catalog/mapping/infrastructure/gormstore"
	mappinghttp "github.com/dujiao-next/internal/modules/catalog/mapping/transport/http"
	productgormstore "github.com/dujiao-next/internal/modules/catalog/product/store/gormstore"
	"github.com/dujiao-next/internal/shared/jsonmap"
	"github.com/dujiao-next/internal/upstream"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

type adminNoopLocalMediaRecorder struct{}

func (adminNoopLocalMediaRecorder) RecordLocalFile(context.Context, string, string) {}

type mappingConnectionProvider struct {
	db      *gorm.DB
	adapter upstream.Adapter
}

func (p *mappingConnectionProvider) GetByID(id uint) (*siteconnectiondomain.Connection, error) {
	var conn siteconnectiondomain.Connection
	if err := p.db.First(&conn, id).Error; err != nil {
		return nil, err
	}
	return &conn, nil
}

func (p *mappingConnectionProvider) GetAdapter(conn *siteconnectiondomain.Connection) (upstream.Adapter, error) {
	return p.adapter, nil
}

type mappingImportUoW struct {
	products    *productgormstore.ProductStore
	skus        *productgormstore.SKUStore
	mappings    *mappinggormstore.MappingStore
	skuMappings *mappinggormstore.SKUMappingStore
}

func (unit *mappingImportUoW) WithinTransaction(fn func(mappingcontract.ImportRepositories) error) error {
	if fn == nil {
		return nil
	}
	return unit.products.Transaction(func(tx *gorm.DB) error {
		return fn(mappingcontract.ImportRepositories{
			Products:    unit.products.BindTx(tx),
			SKUs:        unit.skus.BindTx(tx),
			Mappings:    unit.mappings.WithTx(tx),
			SKUMappings: unit.skuMappings.WithTx(tx),
		})
	})
}

func setupAdminHandlerTest(t *testing.T, upstreamHandler http.HandlerFunc) (*mappinghttp.AdminHandler, *gorm.DB, uint, func()) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	dsn := fmt.Sprintf("file:admin_product_mapping_handler_test_%d?mode=memory&cache=shared", time.Now().UnixNano())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite failed: %v", err)
	}
	if err := db.AutoMigrate(
		&categorydomain.Category{},
		&productdomain.Product{},
		&productdomain.ProductSKU{},
		&siteconnectiondomain.Connection{},
		&mappingdomain.Mapping{},
		&mappingdomain.SKUMapping{},
	); err != nil {
		t.Fatalf("auto migrate failed: %v", err)
	}

	server := httptest.NewServer(upstreamHandler)
	categoryRepo := categorygormstore.NewCategoryStore(db)
	categoryService := categoryapp.NewService(categoryRepo)

	conn := siteconnectiondomain.Connection{
		Name:      "upstream",
		BaseURL:   server.URL,
		ApiKey:    "test-key",
		ApiSecret: "test-secret",
		Protocol:  constants.ConnectionProtocolDujiaoNext,
		Status:    constants.ConnectionStatusActive,
	}
	if err := db.Create(&conn).Error; err != nil {
		t.Fatalf("create connection failed: %v", err)
	}

	adapter, err := upstream.NewAdapter(&conn, t.TempDir())
	if err != nil {
		t.Fatalf("create upstream adapter failed: %v", err)
	}

	productStore := productgormstore.NewProductStore(db)
	skuStore := productgormstore.NewSKUStore(db)
	mappingStore := mappinggormstore.NewMappingStore(db)
	skuMappingStore := mappinggormstore.NewSKUMappingStore(db)

	mappingService, err := mappingapp.NewService(mappingapp.Options{
		Mappings:    mappingStore,
		SKUMappings: skuMappingStore,
		Products:    productStore,
		SKUs:        skuStore,
		Categories:  categoryRepo,
		Connections: &mappingConnectionProvider{db: db, adapter: adapter},
		Media:       adminNoopLocalMediaRecorder{},
		Transactions: &mappingImportUoW{
			products:    productStore,
			skus:        skuStore,
			mappings:    mappingStore,
			skuMappings: skuMappingStore,
		},
	})
	if err != nil {
		t.Fatalf("create product mapping service: %v", err)
	}
	mappingService.SetCategoryCreator(categoryService)

	h := mappinghttp.NewAdminHandler(mappingService)
	return h, db, conn.ID, server.Close
}

func TestGetMappingsIncludesAllCategoryLevelsBeforePagination(t *testing.T) {
	h, db, connID, cleanup := setupAdminHandlerTest(t, http.NotFound)
	defer cleanup()
	root := categorydomain.Category{Slug: "root", NameJSON: jsonmap.JSON{"zh-CN": "一级"}}
	if err := db.Create(&root).Error; err != nil {
		t.Fatal(err)
	}
	child := categorydomain.Category{Slug: "child", ParentID: root.ID, NameJSON: jsonmap.JSON{"zh-CN": "二级"}}
	if err := db.Create(&child).Error; err != nil {
		t.Fatal(err)
	}
	leaf := categorydomain.Category{Slug: "leaf", ParentID: child.ID, NameJSON: jsonmap.JSON{"zh-CN": "三级"}}
	if err := db.Create(&leaf).Error; err != nil {
		t.Fatal(err)
	}
	other := categorydomain.Category{Slug: "other", NameJSON: jsonmap.JSON{"zh-CN": "其他"}}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	for i, categoryID := range []uint{root.ID, child.ID, leaf.ID, leaf.ID, other.ID} {
		product := productdomain.Product{CategoryID: categoryID, Slug: fmt.Sprintf("mapped-%d", i), TitleJSON: jsonmap.JSON{"zh-CN": "测试"}}
		if err := db.Create(&product).Error; err != nil {
			t.Fatal(err)
		}
		mapping := mappingdomain.Mapping{ConnectionID: connID, LocalProductID: product.ID, UpstreamProductID: uint(100 + i)}
		if err := db.Create(&mapping).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		categoryID     uint
		page, wantRows int
		wantTotal      int64
	}{
		{root.ID, 1, 2, 4}, {root.ID, 2, 2, 4}, {child.ID, 1, 2, 3}, {child.ID, 2, 1, 3}, {leaf.ID, 1, 2, 2},
	} {
		request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/admin/product-mappings?category_id=%d&page=%d&page_size=2", tc.categoryID, tc.page), nil)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = request
		h.GetProductMappings(c)
		var payload struct {
			Data       []mappingdomain.Mapping `json:"data"`
			Pagination struct {
				Total int64 `json:"total"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusOK || len(payload.Data) != tc.wantRows || payload.Pagination.Total != tc.wantTotal {
			t.Fatalf("category %d page %d: status=%d rows=%d total=%d, body=%s", tc.categoryID, tc.page, w.Code, len(payload.Data), payload.Pagination.Total, w.Body.String())
		}
		for _, mapping := range payload.Data {
			if mapping.Product == nil || mapping.Product.CategoryID == other.ID {
				t.Fatalf("unrelated product in category result: %+v", mapping)
			}
		}
	}
}

func TestBatchImportUpstreamProductsAutoCreatesCategory(t *testing.T) {
	h, db, connID, cleanup := setupAdminHandlerTest(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/upstream/categories":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"categories": []upstream.UpstreamCategory{
					{ID: 7, Slug: "upstream-accounts", Name: jsonmap.JSON{"zh-CN": "账号"}},
					{ID: 8, ParentID: 7, Slug: "upstream-media", Name: jsonmap.JSON{"zh-CN": "媒体"}},
					{ID: 9, ParentID: 8, Slug: "upstream-streaming", Name: jsonmap.JSON{"zh-CN": "流媒体"}},
				},
			})
		case "/api/v1/upstream/products/101":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"product": upstream.UpstreamProduct{
					ID:              101,
					CategoryID:      9,
					Title:           jsonmap.JSON{"zh-CN": "上游商品"},
					Description:     jsonmap.JSON{"zh-CN": "描述"},
					Content:         jsonmap.JSON{"zh-CN": "内容"},
					Images:          []string{},
					Tags:            []string{},
					PriceAmount:     "10.00",
					Currency:        "CNY",
					FulfillmentType: constants.FulfillmentTypeAuto,
					IsActive:        true,
					SKUs: []upstream.UpstreamSKU{
						{ID: 201, SKUCode: "SKU-A", SpecValues: jsonmap.JSON{"name": "A"}, PriceAmount: "10.00", IsActive: true},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	})
	defer cleanup()

	body := fmt.Sprintf(`{"import_batch_id":"c2e5a5b5-baf2-4003-bb7d-160a16b82ec2","connection_id":%d,"upstream_product_ids":[101],"auto_create_category":true}`, connID)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/product-mappings/batch-import", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req

	h.BatchImportUpstreamProducts(c)

	if w.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d body=%s", w.Code, w.Body.String())
	}

	var imported productdomain.Product
	if err := db.First(&imported).Error; err != nil {
		t.Fatalf("load imported product failed: %v", err)
	}
	if imported.CategoryID == 0 {
		t.Fatalf("expected imported product to be assigned to auto-created category")
	}

	var category categorydomain.Category
	if err := db.First(&category, imported.CategoryID).Error; err != nil {
		t.Fatalf("load auto-created category failed: %v", err)
	}
	if category.Slug != "upstream-streaming" {
		t.Fatalf("expected auto-created category slug upstream-streaming, got %q", category.Slug)
	}
	var parent, root categorydomain.Category
	if err := db.First(&parent, category.ParentID).Error; err != nil || parent.Slug != "upstream-media" {
		t.Fatalf("third-level category parent not preserved: %+v, %v", parent, err)
	}
	if err := db.First(&root, parent.ParentID).Error; err != nil || root.Slug != "upstream-accounts" || root.ParentID != 0 {
		t.Fatalf("third-level category root not preserved: %+v, %v", root, err)
	}

	// 导入的对接商品默认不参与返利，不能悄悄跟随全站比例。
	if imported.ImportBatchID == nil || *imported.ImportBatchID != "c2e5a5b5-baf2-4003-bb7d-160a16b82ec2" {
		t.Fatalf("import batch missing: %v", imported.ImportBatchID)
	}
	if imported.AffiliateRatePercent == nil || !imported.AffiliateRatePercent.IsZero() {
		t.Fatalf("expected imported product affiliate rate 0, got %+v", imported.AffiliateRatePercent)
	}
}

func TestBatchImportUpstreamProductsAutoCategoryRejectsUpstreamProductWithoutCategory(t *testing.T) {
	h, db, connID, cleanup := setupAdminHandlerTest(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/upstream/categories":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":         true,
				"categories": []upstream.UpstreamCategory{},
			})
		case "/api/v1/upstream/products/101":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"product": upstream.UpstreamProduct{
					ID:              101,
					CategoryID:      0,
					Title:           jsonmap.JSON{"zh-CN": "无分类上游商品"},
					PriceAmount:     "10.00",
					Currency:        "CNY",
					FulfillmentType: constants.FulfillmentTypeAuto,
					IsActive:        true,
					SKUs: []upstream.UpstreamSKU{
						{ID: 201, SKUCode: "SKU-A", SpecValues: jsonmap.JSON{"name": "A"}, PriceAmount: "10.00", IsActive: true},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	})
	defer cleanup()

	body := fmt.Sprintf(`{"connection_id":%d,"upstream_product_ids":[101],"auto_create_category":true}`, connID)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/product-mappings/batch-import", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req

	h.BatchImportUpstreamProducts(c)

	if w.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d body=%s", w.Code, w.Body.String())
	}

	var resp struct {
		Data struct {
			SuccessCount int `json:"success_count"`
			Results      []struct {
				UpstreamProductID uint   `json:"upstream_product_id"`
				Success           bool   `json:"success"`
				Error             string `json:"error"`
			} `json:"results"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response failed: %v body=%s", err, w.Body.String())
	}
	if resp.Data.SuccessCount != 0 || len(resp.Data.Results) != 1 || resp.Data.Results[0].Success {
		t.Fatalf("expected the category-less product to fail, got %+v", resp.Data)
	}
	if resp.Data.Results[0].Error != mappingcontract.ErrUpstreamProductNoCategory.Error() {
		t.Fatalf("unexpected error message %q", resp.Data.Results[0].Error)
	}

	var productCount, mappingCount int64
	if err := db.Model(&productdomain.Product{}).Count(&productCount).Error; err != nil {
		t.Fatalf("count products failed: %v", err)
	}
	if err := db.Model(&mappingdomain.Mapping{}).Count(&mappingCount).Error; err != nil {
		t.Fatalf("count mappings failed: %v", err)
	}
	if productCount != 0 || mappingCount != 0 {
		t.Fatalf("expected nothing imported, got products=%d mappings=%d", productCount, mappingCount)
	}
}

func TestBatchImportUpstreamProductsRestoresSoftDeletedAutoCategory(t *testing.T) {
	h, db, connID, cleanup := setupAdminHandlerTest(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/upstream/categories":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"categories": []upstream.UpstreamCategory{
					{ID: 9, Slug: "upstream-streaming", Name: jsonmap.JSON{"zh-CN": "流媒体"}},
				},
			})
		case "/api/v1/upstream/products/101":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"product": upstream.UpstreamProduct{
					ID:              101,
					CategoryID:      9,
					Title:           jsonmap.JSON{"zh-CN": "上游商品"},
					PriceAmount:     "10.00",
					Currency:        "CNY",
					FulfillmentType: constants.FulfillmentTypeAuto,
					IsActive:        true,
					SKUs: []upstream.UpstreamSKU{
						{ID: 201, SKUCode: "SKU-A", SpecValues: jsonmap.JSON{"name": "A"}, PriceAmount: "10.00", IsActive: true},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	})
	defer cleanup()

	deletedCategory := categorydomain.Category{
		Slug:     "upstream-streaming",
		NameJSON: jsonmap.JSON{"zh-CN": "已删除分类"},
		IsActive: true,
	}
	if err := db.Create(&deletedCategory).Error; err != nil {
		t.Fatalf("create soft-delete target category failed: %v", err)
	}
	if err := categorygormstore.NewCategoryStore(db).Delete(fmt.Sprintf("%d", deletedCategory.ID)); err != nil {
		t.Fatalf("soft delete category failed: %v", err)
	}

	body := fmt.Sprintf(`{"connection_id":%d,"upstream_product_ids":[101],"auto_create_category":true}`, connID)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/product-mappings/batch-import", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req

	h.BatchImportUpstreamProducts(c)

	if w.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d body=%s", w.Code, w.Body.String())
	}

	var imported productdomain.Product
	if err := db.First(&imported).Error; err != nil {
		t.Fatalf("load imported product failed: %v", err)
	}
	if imported.CategoryID != deletedCategory.ID {
		t.Fatalf("expected imported product category %d, got %d", deletedCategory.ID, imported.CategoryID)
	}

	var restored categorydomain.Category
	if err := db.First(&restored, deletedCategory.ID).Error; err != nil {
		t.Fatalf("expected category to be restored, got %v", err)
	}
	if restored.NameJSON["zh-CN"] != "流媒体" {
		t.Fatalf("expected restored category name to be refreshed, got %+v", restored.NameJSON)
	}
}

func TestBatchImportByCategoryUncategorizedGroup(t *testing.T) {
	newHandler := func(t *testing.T) (*mappinghttp.AdminHandler, *gorm.DB, uint, func()) {
		return setupAdminHandlerTest(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/upstream/categories":
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "categories": []upstream.UpstreamCategory{}})
			case "/api/v1/upstream/products":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":       true,
					"items":    []upstream.UpstreamProduct{{ID: 101, CategoryID: 0, Title: jsonmap.JSON{"zh-CN": "无分类"}, PriceAmount: "10.00", IsActive: true, SKUs: []upstream.UpstreamSKU{}}},
					"total":    1,
					"page":     1,
					"per_page": 50,
				})
			case "/api/v1/upstream/products/101":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok": true,
					"product": upstream.UpstreamProduct{
						ID: 101, CategoryID: 0, Title: jsonmap.JSON{"zh-CN": "无分类"},
						PriceAmount: "10.00", Currency: "CNY", FulfillmentType: constants.FulfillmentTypeAuto, IsActive: true,
						SKUs: []upstream.UpstreamSKU{{ID: 201, SKUCode: "SKU-A", SpecValues: jsonmap.JSON{"name": "A"}, PriceAmount: "10.00", IsActive: true}},
					},
				})
			default:
				http.NotFound(w, r)
			}
		})
	}
	call := func(h *mappinghttp.AdminHandler, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/product-mappings/batch-import-by-category", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = req
		h.BatchImportByCategory(c)
		return w
	}

	t.Run("auto create without local category is rejected", func(t *testing.T) {
		h, db, connID, cleanup := newHandler(t)
		defer cleanup()
		w := call(h, fmt.Sprintf(`{"connection_id":%d,"upstream_category_id":0,"auto_create_category":true}`, connID))
		// 业务错误码在响应体 status_code 里，HTTP 状态码仍是 200
		var resp struct {
			StatusCode int `json:"status_code"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response failed: %v body=%s", err, w.Body.String())
		}
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected status_code 400, got %d body=%s", resp.StatusCode, w.Body.String())
		}
		var n int64
		db.Model(&productdomain.Product{}).Count(&n)
		if n != 0 {
			t.Fatalf("expected nothing imported, got %d products", n)
		}
	})

	t.Run("local category imports uncategorized products", func(t *testing.T) {
		h, db, connID, cleanup := newHandler(t)
		defer cleanup()
		local := categorydomain.Category{Slug: "local", NameJSON: jsonmap.JSON{"zh-CN": "本地"}, IsActive: true}
		if err := db.Create(&local).Error; err != nil {
			t.Fatalf("create category failed: %v", err)
		}
		w := call(h, fmt.Sprintf(`{"connection_id":%d,"upstream_category_id":0,"local_category_id":%d}`, connID, local.ID))
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", w.Code, w.Body.String())
		}
		var p productdomain.Product
		if err := db.First(&p).Error; err != nil {
			t.Fatalf("load product failed: %v", err)
		}
		if p.CategoryID != local.ID {
			t.Fatalf("expected category %d, got %d", local.ID, p.CategoryID)
		}
		if p.ImportBatchID == nil {
			t.Fatal("legacy import did not generate a batch")
		}
		repeated := call(h, fmt.Sprintf(`{"connection_id":%d,"upstream_category_id":0,"local_category_id":%d}`, connID, local.ID))
		var retry struct {
			Data struct {
				Created  int    `json:"created_count"`
				Existing int    `json:"existing_count"`
				ID       string `json:"import_batch_id"`
			}
		}
		if err := json.Unmarshal(repeated.Body.Bytes(), &retry); err != nil {
			t.Fatal(err)
		}
		if retry.Data.Created != 0 || retry.Data.Existing != 1 || retry.Data.ID == *p.ImportBatchID {
			t.Fatalf("duplicate import: %s", repeated.Body)
		}

	})
}

func TestBatchImportUsesCategoryMarkupWithParentInheritance(t *testing.T) {
	h, db, connID, cleanup := setupAdminHandlerTest(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/upstream/categories":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"categories": []upstream.UpstreamCategory{
					{ID: 9, Slug: "parent", Name: jsonmap.JSON{"zh-CN": "父"}},
					{ID: 10, ParentID: 9, Slug: "child", Name: jsonmap.JSON{"zh-CN": "子"}},
				},
			})
		case "/api/v1/upstream/products/101":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"product": upstream.UpstreamProduct{
					ID: 101, CategoryID: 10, Title: jsonmap.JSON{"zh-CN": "商品"},
					PriceAmount: "10.00", Currency: "CNY", FulfillmentType: constants.FulfillmentTypeAuto, IsActive: true,
					SKUs: []upstream.UpstreamSKU{{ID: 201, SKUCode: "SKU-A", SpecValues: jsonmap.JSON{"name": "A"}, PriceAmount: "10.00", IsActive: true}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	})
	defer cleanup()

	// 连接默认加价 10%，父分类 9 单独设置 50%；商品在子分类 10 下，应继承父分类的 50%。
	if err := db.Model(&siteconnectiondomain.Connection{}).Where("id = ?", connID).Updates(map[string]interface{}{
		"price_markup_percent": 10,
		"category_markups":     jsonmap.JSON{"9": float64(50)},
	}).Error; err != nil {
		t.Fatalf("update connection failed: %v", err)
	}

	body := fmt.Sprintf(`{"connection_id":%d,"upstream_product_ids":[101],"auto_create_category":true}`, connID)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/product-mappings/batch-import", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req
	h.BatchImportUpstreamProducts(c)
	if w.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d body=%s", w.Code, w.Body.String())
	}

	var sku productdomain.ProductSKU
	if err := db.First(&sku).Error; err != nil {
		t.Fatalf("load sku failed: %v", err)
	}
	if !sku.PriceAmount.Decimal.Equal(decimal.RequireFromString("15")) {
		t.Fatalf("expected inherited 50%% markup => 15.00, got %s", sku.PriceAmount.Decimal.String())
	}
	var mapping mappingdomain.Mapping
	if err := db.First(&mapping).Error; err != nil {
		t.Fatalf("load mapping failed: %v", err)
	}
	if mapping.UpstreamCategoryID != 10 {
		t.Fatalf("expected mapping upstream category 10, got %d", mapping.UpstreamCategoryID)
	}
}

// 显式 0 必须约束为未分类，不能和旧客户端未传字段混淆。
func TestBatchImportExpectedCategorySkipsUnavailable(t *testing.T) {
	h, db, connectionID, cleanup := setupAdminHandlerTest(t, func(w http.ResponseWriter, r *http.Request) {
		p := upstream.UpstreamProduct{ID: 101, CategoryID: 9, IsActive: true, SKUs: []upstream.UpstreamSKU{}}
		switch r.URL.Path {
		case "/api/v1/upstream/products/101":
		case "/api/v1/upstream/products/102":
			p.ID, p.IsActive = 102, false
		case "/api/v1/upstream/products/103":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": "product_deleted"})
			return
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "product": p})
	})
	defer cleanup()
	for i, locale := range []string{"zh-CN", "zh-TW", "en-US"} {
		body := fmt.Sprintf(`{"connection_id":%d,"upstream_product_ids":[101,102,103],"expected_upstream_category_id":%d,"category_id":1}`, connectionID, i)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/product-mappings/batch-import", strings.NewReader(body))
		c.Request.Header.Set("X-Lang", locale)
		h.BatchImportUpstreamProducts(c)
		var resp struct {
			Data struct {
				Results []mappinghttp.BatchImportUpstreamProductResult `json:"results"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Code != http.StatusOK || len(resp.Data.Results) != 3 {
			t.Fatalf("response=%s err=%v", w.Body.String(), err)
		}
		for j, item := range resp.Data.Results {
			key := "error.upstream_product_unavailable"
			if j == 0 {
				key = "error.upstream_category_changed"
			}
			if item.Success || item.AlreadyExists || item.Error != i18n.T(locale, key) || item.Error == key {
				t.Fatalf("locale=%s result=%+v", locale, item)
			}
		}
	}
	var count int64
	if err := db.Model(&mappingdomain.Mapping{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("mappings=%d err=%v", count, err)
	}
}
