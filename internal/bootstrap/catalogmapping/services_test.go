package catalogmappingbootstrap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mappingdomain "github.com/dujiao-next/internal/modules/catalog/mapping/domain"

	siteconnectioncontract "github.com/dujiao-next/internal/modules/siteconnection/contract"
	siteconnectiondomain "github.com/dujiao-next/internal/modules/siteconnection/domain"

	productcontract "github.com/dujiao-next/internal/modules/catalog/product/contract"
	productdomain "github.com/dujiao-next/internal/modules/catalog/product/domain"

	categorycontract "github.com/dujiao-next/internal/modules/catalog/category/contract"
	categorydomain "github.com/dujiao-next/internal/modules/catalog/category/domain"

	productgormstore "github.com/dujiao-next/internal/modules/catalog/product/store/gormstore"

	"github.com/dujiao-next/internal/constants"
	categoryapp "github.com/dujiao-next/internal/modules/catalog/category/application"
	categorygormstore "github.com/dujiao-next/internal/modules/catalog/category/infrastructure/gormstore"
	mappingapp "github.com/dujiao-next/internal/modules/catalog/mapping/application"
	mappingcontract "github.com/dujiao-next/internal/modules/catalog/mapping/contract"
	mappinggormstore "github.com/dujiao-next/internal/modules/catalog/mapping/infrastructure/gormstore"
	siteconnectionapp "github.com/dujiao-next/internal/modules/siteconnection/application"
	siteconnectiongormstore "github.com/dujiao-next/internal/modules/siteconnection/infrastructure/gormstore"
	"github.com/dujiao-next/internal/shared/jsonmap"
	"github.com/dujiao-next/internal/shared/jsonslice"
	"github.com/dujiao-next/internal/shared/money"
	"github.com/dujiao-next/internal/upstream"
	"github.com/glebarez/sqlite"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

type noopLocalMediaRecorder struct{}

func (noopLocalMediaRecorder) RecordLocalFile(context.Context, string, string) {}

func newTestMappingService(
	mappingRepo MappingStore,
	skuMappingRepo SKUMappingStore,
	productRepo ProductStore,
	productSKURepo SKUStore,
	categoryRepo categorycontract.Repository,
	connService *siteconnectionapp.Service,
	mediaRecorder mappingcontract.MediaRecorder,
) (*mappingapp.Service, error) {
	return New(Dependencies{
		Mappings:    mappingRepo,
		SKUMappings: skuMappingRepo,
		Products:    productRepo,
		SKUs:        productSKURepo,
		Categories:  categoryRepo,
		Connections: connService,
		Media:       mediaRecorder,
	})
}

func TestNewRejectsNilMediaRecorder(t *testing.T) {
	if _, err := newTestMappingService(nil, nil, nil, nil, nil, nil, nil); !errors.Is(err, mappingcontract.ErrMediaRecorderRequired) {
		t.Fatalf("error = %v, want ErrMediaRecorderRequired", err)
	}
}

type failingSKUMappingRepo struct {
	err error
}

func (r *failingSKUMappingRepo) GetByLocalSKUID(skuID uint) (*mappingdomain.SKUMapping, error) {
	return nil, nil
}

func (r *failingSKUMappingRepo) ListByProductMapping(productMappingID uint) ([]mappingdomain.SKUMapping, error) {
	return nil, nil
}

func (r *failingSKUMappingRepo) ListByProductMappingIDs(productMappingIDs []uint) ([]mappingdomain.SKUMapping, error) {
	return nil, nil
}

func (r *failingSKUMappingRepo) BindTx(tx *gorm.DB) mappingcontract.SKUMappingRepository {
	return r
}

func (r *failingSKUMappingRepo) Create(mapping *mappingdomain.SKUMapping) error {
	return r.err
}

func (r *failingSKUMappingRepo) Update(mapping *mappingdomain.SKUMapping) error {
	return nil
}

func (r *failingSKUMappingRepo) DeleteByProductMapping(productMappingID uint) error {
	return nil
}

func TestImportUpstreamProductRollbackWhenSKUMappingCreateFails(t *testing.T) {
	dsn := "file:product_mapping_import_rollback?mode=memory&cache=shared"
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
	); err != nil {
		t.Fatalf("auto migrate failed: %v", err)
	}

	categoryRepo := categorygormstore.NewCategoryStore(db)
	if err := categoryRepo.Create(&categorydomain.Category{
		ParentID: 0,
		Slug:     "test-category",
		NameJSON: jsonmap.JSON{"zh-CN": "Test Category"},
	}); err != nil {
		t.Fatalf("create category failed: %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/upstream/products/101" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"product": upstream.UpstreamProduct{
				ID:              101,
				Title:           jsonmap.JSON{"zh-CN": "映射测试商品"},
				Description:     jsonmap.JSON{"zh-CN": "描述"},
				Content:         jsonmap.JSON{"zh-CN": "内容"},
				Images:          []string{},
				Tags:            []string{"tag-a"},
				PriceAmount:     "10.00",
				Currency:        "CNY",
				FulfillmentType: constants.FulfillmentTypeAuto,
				IsActive:        true,
				SKUs: []upstream.UpstreamSKU{
					{
						ID:          201,
						SKUCode:     "SKU-A",
						SpecValues:  jsonmap.JSON{"name": "A"},
						PriceAmount: "10.00",
						IsActive:    true,
					},
				},
			},
		})
	}))
	defer server.Close()

	connService := siteconnectionapp.NewService(siteconnectiongormstore.New(db), "test-secret-key", t.TempDir())
	conn, err := connService.Create(siteconnectionapp.CreateInput{
		Name:      "upstream-a",
		BaseURL:   server.URL,
		ApiKey:    "test-key",
		ApiSecret: "test-secret",
		Protocol:  constants.ConnectionProtocolDujiaoNext,
	})
	if err != nil {
		t.Fatalf("create connection failed: %v", err)
	}

	svc, err := newTestMappingService(
		mappinggormstore.NewMappingStore(db),
		&failingSKUMappingRepo{err: errors.New("inject sku mapping failure")},
		productgormstore.NewProductStore(db),
		productgormstore.NewSKUStore(db),
		categoryRepo,
		connService,
		noopLocalMediaRecorder{},
	)
	if err != nil {
		t.Fatalf("create product mapping service: %v", err)
	}

	if _, err := svc.ImportUpstreamProduct(conn.ID, 101, 1, "rollback-slug"); err == nil {
		t.Fatalf("expected import upstream product to fail")
	}

	var productCount int64
	if err := db.Model(&productdomain.Product{}).Count(&productCount).Error; err != nil {
		t.Fatalf("count products failed: %v", err)
	}
	if productCount != 0 {
		t.Fatalf("expected product rollback, got %d products", productCount)
	}

	var skuCount int64
	if err := db.Model(&productdomain.ProductSKU{}).Count(&skuCount).Error; err != nil {
		t.Fatalf("count product skus failed: %v", err)
	}
	if skuCount != 0 {
		t.Fatalf("expected sku rollback, got %d skus", skuCount)
	}

	var mappingCount int64
	if err := db.Model(&mappingdomain.Mapping{}).Count(&mappingCount).Error; err != nil {
		t.Fatalf("count product mappings failed: %v", err)
	}
	if mappingCount != 0 {
		t.Fatalf("expected mapping rollback, got %d mappings", mappingCount)
	}
}

// setupMappingWithUpstreamHandler 准备一份本地映射 + 启动可定制响应的上游 httptest server
func setupMappingWithUpstreamHandler(t *testing.T, dsn string, handler http.HandlerFunc) (*mappingapp.Service, *gorm.DB, *mappingdomain.Mapping, func()) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{NowFunc: func() time.Time { return time.Now().UTC() }})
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

	server := httptest.NewServer(handler)

	categoryRepo := categorygormstore.NewCategoryStore(db)
	if err := categoryRepo.Create(&categorydomain.Category{Slug: "c", NameJSON: jsonmap.JSON{"zh-CN": "C"}}); err != nil {
		t.Fatalf("create category failed: %v", err)
	}

	productRepo := productgormstore.NewProductStore(db)
	product := productdomain.Product{
		CategoryID:      1,
		Slug:            "p",
		TitleJSON:       jsonmap.JSON{"zh-CN": "P"},
		PriceAmount:     money.FromDecimal(decimal.NewFromInt(10)),
		FulfillmentType: constants.FulfillmentTypeUpstream,
		IsActive:        true,
		IsMapped:        true,
	}
	if err := productRepo.Create(&product); err != nil {
		t.Fatalf("create product failed: %v", err)
	}
	skuRepo := productgormstore.NewSKUStore(db)
	sku := productdomain.ProductSKU{ProductID: product.ID, SKUCode: "SKU-A", PriceAmount: money.FromDecimal(decimal.NewFromInt(10)), IsActive: true}
	if err := skuRepo.Create(&sku); err != nil {
		t.Fatalf("create sku failed: %v", err)
	}

	connService := siteconnectionapp.NewService(siteconnectiongormstore.New(db), "test-secret-key", t.TempDir())
	conn, err := connService.Create(siteconnectionapp.CreateInput{
		Name:      "upstream",
		BaseURL:   server.URL,
		ApiKey:    "k",
		ApiSecret: "s",
		Protocol:  constants.ConnectionProtocolDujiaoNext,
	})
	if err != nil {
		t.Fatalf("create connection failed: %v", err)
	}

	mappingRepo := mappinggormstore.NewMappingStore(db)
	skuMappingRepo := mappinggormstore.NewSKUMappingStore(db)
	mapping := &mappingdomain.Mapping{
		ConnectionID:      conn.ID,
		LocalProductID:    product.ID,
		UpstreamProductID: 101,
		IsActive:          true,
		UpstreamStatus:    mappingdomain.UpstreamStatusActive,
	}
	if err := mappingRepo.Create(mapping); err != nil {
		t.Fatalf("create mapping failed: %v", err)
	}
	if err := skuMappingRepo.Create(&mappingdomain.SKUMapping{
		ProductMappingID: mapping.ID,
		LocalSKUID:       sku.ID,
		UpstreamSKUID:    201,
		UpstreamIsActive: true,
		UpstreamStock:    100,
	}); err != nil {
		t.Fatalf("create sku mapping failed: %v", err)
	}

	svc, err := newTestMappingService(mappingRepo, skuMappingRepo, productRepo, skuRepo, categoryRepo, connService, noopLocalMediaRecorder{})
	if err != nil {
		t.Fatalf("create product mapping service: %v", err)
	}
	return svc, db, mapping, server.Close
}

func TestSyncProductMarksDeletedWhenUpstreamSoftDeleted(t *testing.T) {
	svc, db, mapping, cleanup := setupMappingWithUpstreamHandler(t,
		"file:sync_deleted?mode=memory&cache=shared",
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":            false,
				"error_code":    "product_deleted",
				"error_message": "product has been deleted",
			})
		},
	)
	defer cleanup()

	if err := svc.SyncProduct(mapping.ID); err != nil {
		t.Fatalf("SyncProduct returned error: %v", err)
	}

	var got mappingdomain.Mapping
	if err := db.First(&got, mapping.ID).Error; err != nil {
		t.Fatalf("reload mapping failed: %v", err)
	}
	if got.UpstreamStatus != mappingdomain.UpstreamStatusDeleted {
		t.Fatalf("expected upstream_status=deleted, got %q", got.UpstreamStatus)
	}
	if !got.IsActive {
		t.Fatalf("automatic unavailability must retain the synchronization switch")
	}

	var product productdomain.Product
	if err := db.First(&product, mapping.LocalProductID).Error; err != nil {
		t.Fatalf("reload product failed: %v", err)
	}
	if !product.IsActive {
		t.Fatalf("sync must preserve the local product switch")
	}

	var skuMapping mappingdomain.SKUMapping
	if err := db.Where("product_mapping_id = ?", mapping.ID).First(&skuMapping).Error; err != nil {
		t.Fatalf("reload sku mapping failed: %v", err)
	}
	if skuMapping.UpstreamIsActive || skuMapping.UpstreamStock != 0 {
		t.Fatalf("expected sku mapping to be marked unavailable, got is_active=%v stock=%d", skuMapping.UpstreamIsActive, skuMapping.UpstreamStock)
	}
}

func TestSyncProductMarksInactiveWhenUpstreamReturnsInactive(t *testing.T) {
	svc, db, mapping, cleanup := setupMappingWithUpstreamHandler(t,
		"file:sync_inactive?mode=memory&cache=shared",
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"product": upstream.UpstreamProduct{
					ID:       101,
					IsActive: false, // 上游下架
					SKUs: []upstream.UpstreamSKU{
						{ID: 201, SKUCode: "SKU-A", PriceAmount: "10.00", IsActive: false},
					},
				},
			})
		},
	)
	defer cleanup()

	if err := svc.SyncProduct(mapping.ID); err != nil {
		t.Fatalf("SyncProduct returned error: %v", err)
	}

	var got mappingdomain.Mapping
	if err := db.First(&got, mapping.ID).Error; err != nil {
		t.Fatalf("reload mapping failed: %v", err)
	}
	if got.UpstreamStatus != mappingdomain.UpstreamStatusInactive {
		t.Fatalf("expected upstream_status=inactive, got %q", got.UpstreamStatus)
	}
	if !got.IsActive {
		t.Fatalf("expected mapping to remain active for inactive upstream (only deleted should auto-disable)")
	}

	var product productdomain.Product
	if err := db.First(&product, mapping.LocalProductID).Error; err != nil {
		t.Fatalf("reload product failed: %v", err)
	}
	if !product.IsActive {
		t.Fatalf("sync must preserve the local product switch")
	}
}

func TestSyncProductKeepsLocalWholesalePricesWhenUpstreamOmitsWholesalePrices(t *testing.T) {
	svc, db, mapping, cleanup := setupMappingWithUpstreamHandler(t,
		"file:sync_keep_local_wholesale?mode=memory&cache=shared",
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"product": upstream.UpstreamProduct{
					ID:              101,
					Title:           jsonmap.JSON{"zh-CN": "测试"},
					PriceAmount:     "10.00",
					Currency:        "CNY",
					FulfillmentType: constants.FulfillmentTypeAuto,
					IsActive:        true,
					SKUs: []upstream.UpstreamSKU{
						{ID: 201, SKUCode: "SKU-A", PriceAmount: "10.00", IsActive: true, StockQuantity: 100},
					},
				},
			})
		},
	)
	defer cleanup()

	localWholesalePrices := productdomain.WholesalePriceTiers{
		{MinQuantity: 5, UnitPrice: money.FromDecimal(decimal.NewFromInt(80))},
	}
	if err := db.Model(&productdomain.Product{}).
		Where("id = ?", mapping.LocalProductID).
		Update("wholesale_prices", localWholesalePrices).Error; err != nil {
		t.Fatalf("seed local wholesale prices failed: %v", err)
	}

	if err := svc.SyncProduct(mapping.ID); err != nil {
		t.Fatalf("SyncProduct returned error: %v", err)
	}

	var product productdomain.Product
	if err := db.First(&product, mapping.LocalProductID).Error; err != nil {
		t.Fatalf("reload product failed: %v", err)
	}
	if len(product.WholesalePrices) != 1 {
		t.Fatalf("expected local wholesale prices to be kept, got %+v", product.WholesalePrices)
	}
	if product.WholesalePrices[0].MinQuantity != 5 || product.WholesalePrices[0].UnitPrice.String() != "80.00" {
		t.Fatalf("unexpected wholesale tier: %+v", product.WholesalePrices[0])
	}
}

func TestSyncProductRemapsUpstreamWholesaleSKUID(t *testing.T) {
	svc, db, mapping, cleanup := setupMappingWithUpstreamHandler(t,
		"file:sync_remap_wholesale_sku?mode=memory&cache=shared",
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"product": upstream.UpstreamProduct{
					ID:              101,
					Title:           jsonmap.JSON{"zh-CN": "测试"},
					PriceAmount:     "10.00",
					Currency:        "CNY",
					FulfillmentType: constants.FulfillmentTypeAuto,
					IsActive:        true,
					SKUs: []upstream.UpstreamSKU{
						{ID: 201, SKUCode: "SKU-A", PriceAmount: "10.00", IsActive: true, StockQuantity: 100},
					},
					WholesalePrices: productdomain.WholesalePriceTiers{
						{SKUID: 201, MinQuantity: 5, UnitPrice: money.FromDecimal(decimal.NewFromInt(8))},
					},
				},
			})
		},
	)
	defer cleanup()

	var localSKU productdomain.ProductSKU
	if err := db.Where("product_id = ? AND sku_code = ?", mapping.LocalProductID, "SKU-A").First(&localSKU).Error; err != nil {
		t.Fatalf("load local sku failed: %v", err)
	}
	if localSKU.ID == 201 {
		t.Fatalf("test setup invalid: local sku id should differ from upstream id")
	}
	// 批发价只在开启自动同步价格时才会写回本地。
	if err := db.Model(&siteconnectiondomain.Connection{}).Where("id = ?", mapping.ConnectionID).
		Update("auto_sync_price", true).Error; err != nil {
		t.Fatalf("enable auto_sync_price failed: %v", err)
	}

	if err := svc.SyncProduct(mapping.ID); err != nil {
		t.Fatalf("SyncProduct returned error: %v", err)
	}

	var product productdomain.Product
	if err := db.First(&product, mapping.LocalProductID).Error; err != nil {
		t.Fatalf("reload product failed: %v", err)
	}
	if len(product.WholesalePrices) != 1 {
		t.Fatalf("expected one wholesale tier, got %+v", product.WholesalePrices)
	}
	if product.WholesalePrices[0].SKUID != localSKU.ID || product.WholesalePrices[0].SKUCode != localSKU.SKUCode {
		t.Fatalf("expected upstream sku_id remapped to local sku, got %+v local=%+v", product.WholesalePrices[0], localSKU)
	}
}

// listProductsHandler 构造一个 /api/v1/upstream/products 列表响应 handler
func listProductsHandler(items []upstream.UpstreamProduct, includesInactive bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                true,
			"items":             items,
			"total":             len(items),
			"page":              1,
			"page_size":         50,
			"includes_inactive": includesInactive,
		})
	}
}

// 按分类批量导入必须复用列表里已拿到的商品数据，不能逐商品再 GetProduct：
// 上游默认 60 次/分钟，逐个请求会让商品多的站点导入半路被限流。
func TestBatchImportByCategoryReusesListedProducts(t *testing.T) {
	var getProductCalls int32
	svc, _, mapping, cleanup := setupMappingWithUpstreamHandler(t,
		"file:batch_import_reuses_list?mode=memory&cache=shared",
		func(w http.ResponseWriter, r *http.Request) {
			// 列表接口能拿到完整商品，导入不应再走详情接口；这里对详情请求返回 429，
			// 一旦代码回退到逐商品 GetProduct，测试会因导入失败而失败。
			if strings.HasPrefix(r.URL.Path, "/api/v1/upstream/products/") {
				atomic.AddInt32(&getProductCalls, 1)
				w.WriteHeader(http.StatusTooManyRequests)
				_ = json.NewEncoder(w).Encode(map[string]any{"error_code": "rate_limited", "error_message": "too many requests"})
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"items": []upstream.UpstreamProduct{{
					ID:              901,
					Slug:            "batch-listed",
					Title:           jsonmap.JSON{"zh-CN": "列表商品"},
					PriceAmount:     "10.00",
					Currency:        "CNY",
					FulfillmentType: constants.FulfillmentTypeAuto,
					IsActive:        true,
					CategoryID:      1,
					SKUs: []upstream.UpstreamSKU{
						{ID: 902, SKUCode: "SKU-B", PriceAmount: "10.00", IsActive: true},
					},
				}},
				"total":     1,
				"page":      1,
				"page_size": 200,
			})
		},
	)
	defer cleanup()

	result, err := svc.BatchImportByCategory(mapping.ConnectionID, 1, false, 1, "eee85072-ea21-49ef-963b-04b8dd860847")
	if err != nil {
		t.Fatalf("BatchImportByCategory returned error: %v", err)
	}
	if result.Total != 1 || result.SuccessCount != 1 {
		t.Fatalf("expected 1/1 imported, got total=%d success=%d errors=%+v", result.Total, result.SuccessCount, result.Errors)
	}
	if calls := atomic.LoadInt32(&getProductCalls); calls != 0 {
		t.Fatalf("batch import must reuse listed products, got %d GetProduct calls", calls)
	}
}

// 按 ID 批量导入选中够多时走整站扫描：列表里有的商品不再逐个 GetProduct，
// 列表里没有的 ID 回退到 GetProduct，两条路都要导入成功。
func TestBatchImportByIDsScansListAndFallsBackForMissing(t *testing.T) {
	const missingID = 2000
	upstreamItem := func(id uint) upstream.UpstreamProduct {
		return upstream.UpstreamProduct{
			ID:              id,
			Slug:            "scan-" + strconv.Itoa(int(id)),
			Title:           jsonmap.JSON{"zh-CN": "扫描商品"},
			PriceAmount:     "10.00",
			Currency:        "CNY",
			FulfillmentType: constants.FulfillmentTypeAuto,
			IsActive:        true,
			CategoryID:      1,
			SKUs:            []upstream.UpstreamSKU{{ID: id + 10000, SKUCode: "SKU", PriceAmount: "10.00", IsActive: true}},
		}
	}
	listed := make([]upstream.UpstreamProduct, 0, 60)
	for id := uint(1001); id <= 1060; id++ {
		listed = append(listed, upstreamItem(id))
	}

	var getProductCalls int32
	svc, _, mapping, cleanup := setupMappingWithUpstreamHandler(t,
		"file:batch_import_ids_scan?mode=memory&cache=shared",
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasPrefix(r.URL.Path, "/api/v1/upstream/products/") {
				atomic.AddInt32(&getProductCalls, 1)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "product": upstreamItem(missingID)})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "items": listed, "total": len(listed), "page": 1, "page_size": 200,
			})
		},
	)
	defer cleanup()

	ids := make([]uint, 0, 50)
	for id := uint(1001); id <= 1049; id++ {
		ids = append(ids, id)
	}
	ids = append(ids, missingID)

	outcomes, err := svc.BatchImportUpstreamProducts(mapping.ConnectionID, ids, 1, false, "eee85072-ea21-49ef-963b-04b8dd860847")
	if err != nil {
		t.Fatalf("BatchImportUpstreamProducts returned error: %v", err)
	}
	if len(outcomes) != len(ids) {
		t.Fatalf("expected %d outcomes, got %d", len(ids), len(outcomes))
	}
	for _, o := range outcomes {
		if o.Err != nil || o.Mapping == nil {
			t.Fatalf("upstream product %d not imported: %v", o.UpstreamProductID, o.Err)
		}
	}
	if calls := atomic.LoadInt32(&getProductCalls); calls != 1 {
		t.Fatalf("expected GetProduct only for the product missing from the list, got %d calls", calls)
	}
}

func TestSyncConnectionStockMarksDeletedWhenFullSyncMissing(t *testing.T) {
	// 列表缺失必须详情复核；只有详情明确 product_deleted 才记录 deleted。
	svc, db, mapping, cleanup := setupMappingWithUpstreamHandler(t,
		"file:sync_full_missing_deleted?mode=memory&cache=shared",
		func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/products") {
				listProductsHandler([]upstream.UpstreamProduct{}, true)(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": "product_deleted"})
		},
	)
	defer cleanup()

	if err := svc.SyncConnectionStock(mapping.ConnectionID, []mappingdomain.Mapping{*mapping}, 50, 200); err != nil {
		t.Fatalf("syncConnectionStock returned error: %v", err)
	}

	var got mappingdomain.Mapping
	if err := db.First(&got, mapping.ID).Error; err != nil {
		t.Fatalf("reload mapping failed: %v", err)
	}
	if got.UpstreamStatus != mappingdomain.UpstreamStatusDeleted {
		t.Fatalf("expected upstream_status=deleted, got %q", got.UpstreamStatus)
	}
	if !got.IsActive {
		t.Fatalf("automatic unavailability must retain the synchronization switch")
	}

	var product productdomain.Product
	if err := db.First(&product, mapping.LocalProductID).Error; err != nil {
		t.Fatalf("reload product failed: %v", err)
	}
	if !product.IsActive {
		t.Fatalf("sync must preserve the local product switch")
	}
}

func TestSyncConnectionStockKeepsLegacyUpstreamMissing(t *testing.T) {
	// 旧上游列表缺失后详情遇到鉴权异常，不能将其误判为停售。
	svc, db, mapping, cleanup := setupMappingWithUpstreamHandler(t,
		"file:sync_full_missing_legacy?mode=memory&cache=shared",
		func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/products") {
				listProductsHandler([]upstream.UpstreamProduct{}, false)(w, r)
				return
			}
			http.Error(w, "authentication failed", http.StatusUnauthorized)
		},
	)
	defer cleanup()

	if err := svc.SyncConnectionStock(mapping.ConnectionID, []mappingdomain.Mapping{*mapping}, 50, 200); err == nil {
		t.Fatal("detail lookup failure must be included in task failure")
	}

	var got mappingdomain.Mapping
	if err := db.First(&got, mapping.ID).Error; err != nil {
		t.Fatalf("reload mapping failed: %v", err)
	}
	if got.UpstreamStatus != mappingdomain.UpstreamStatusActive {
		t.Fatalf("legacy upstream missing must not change status, got %q", got.UpstreamStatus)
	}
	if !got.IsActive {
		t.Fatalf("legacy upstream missing must not deactivate mapping")
	}

	var product productdomain.Product
	if err := db.First(&product, mapping.LocalProductID).Error; err != nil {
		t.Fatalf("reload product failed: %v", err)
	}
	if !product.IsActive {
		t.Fatalf("legacy upstream missing must not deactivate local product")
	}
}

func TestSyncConnectionStockKeepsMappingWhenFullSyncIncomplete(t *testing.T) {
	// 模拟上游分页返回不完整：page=1 返回 total=10 但只回 1 条（不含我们的 mapping），
	// page=2 异常返回 items=[] —— 当前实现会因 items==0 提前 break，
	// 然后把所有未在列表中的 mapping 错误地标为 deleted。
	// 期望：检测到拉取不完整 → 跳过删除判定，保留原状态。
	var pageCalls int
	handler := func(w http.ResponseWriter, r *http.Request) {
		pageCalls++
		w.Header().Set("Content-Type", "application/json")
		if pageCalls == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"items": []upstream.UpstreamProduct{
					{ID: 999, Title: jsonmap.JSON{"zh-CN": "其他商品"}, PriceAmount: "1.00", IsActive: true, SKUs: []upstream.UpstreamSKU{}},
				},
				"total":             10,
				"page":              1,
				"page_size":         50,
				"includes_inactive": true,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                true,
			"items":             []upstream.UpstreamProduct{},
			"total":             10,
			"page":              pageCalls,
			"page_size":         50,
			"includes_inactive": true,
		})
	}

	svc, db, mapping, cleanup := setupMappingWithUpstreamHandler(t,
		"file:sync_incomplete_no_delete?mode=memory&cache=shared",
		handler,
	)
	defer cleanup()

	if err := svc.SyncConnectionStock(mapping.ConnectionID, []mappingdomain.Mapping{*mapping}, 50, 200); err == nil {
		t.Fatal("incomplete pagination must fail the task")
	}

	var got mappingdomain.Mapping
	if err := db.First(&got, mapping.ID).Error; err != nil {
		t.Fatalf("reload mapping failed: %v", err)
	}
	if got.UpstreamStatus != mappingdomain.UpstreamStatusActive {
		t.Fatalf("incomplete full sync must not mark missing mapping as deleted, got %q", got.UpstreamStatus)
	}
	if !got.IsActive {
		t.Fatalf("incomplete full sync must not deactivate missing mapping")
	}
}

func TestEnsureUpstreamStockChecksRemoteWhenCachedStockSufficient(t *testing.T) {
	// 缓存库存充足仍核验详情，避免旧库存掩盖上游停售。
	var callCount int
	handler := func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "product": upstream.UpstreamProduct{ID: 101, IsActive: true, SKUs: []upstream.UpstreamSKU{{ID: 201, IsActive: true, PriceAmount: "10.00", StockQuantity: 100}}}})
	}
	svc, db, _, cleanup := setupMappingWithUpstreamHandler(t,
		"file:preorder_cache_sufficient?mode=memory&cache=shared",
		handler,
	)
	defer cleanup()

	var sku productdomain.ProductSKU
	if err := db.First(&sku).Error; err != nil {
		t.Fatalf("load sku failed: %v", err)
	}

	if err := svc.EnsureUpstreamStockForOrder(sku.ID, 1); err != nil {
		t.Fatalf("expected nil for sufficient cached stock, got %v", err)
	}
	if callCount != 1 {
		t.Fatalf("expected one detail check despite sufficient cache, got %d", callCount)
	}
}

func TestEnsureUpstreamStockReturnsNilWhenNoMapping(t *testing.T) {
	// 非上游商品（没有 sku_mapping）→ 放行
	handler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}
	svc, db, mapping, cleanup := setupMappingWithUpstreamHandler(t,
		"file:preorder_no_mapping?mode=memory&cache=shared",
		handler,
	)
	defer cleanup()

	if err := db.Model(&productdomain.Product{}).Where("id = ?", mapping.LocalProductID).Update("fulfillment_type", constants.FulfillmentTypeManual).Error; err != nil {
		t.Fatal(err)
	}
	var sku productdomain.ProductSKU
	if err := db.First(&sku).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureUpstreamStockForOrder(sku.ID, 1); err != nil {
		t.Fatalf("expected nil for non-upstream sku, got %v", err)
	}
}

func TestEnsureUpstreamStockRejectsWhenUpstreamReportsZero(t *testing.T) {
	// 缓存=0，实时同步上游返回 stock=0 → 拒绝
	handler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// SyncProduct 走 GetProduct (/api/v1/upstream/products/:id)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"product": upstream.UpstreamProduct{
				ID:              101,
				Title:           jsonmap.JSON{"zh-CN": "测试"},
				PriceAmount:     "10.00",
				Currency:        "CNY",
				FulfillmentType: constants.FulfillmentTypeAuto,
				IsActive:        true,
				SKUs: []upstream.UpstreamSKU{
					{ID: 201, SKUCode: "SKU-A", PriceAmount: "10.00", IsActive: true, StockQuantity: 0},
				},
			},
		})
	}
	svc, db, _, cleanup := setupMappingWithUpstreamHandler(t,
		"file:preorder_rejects_zero?mode=memory&cache=shared",
		handler,
	)
	defer cleanup()

	// 强制把缓存 stock 降到不足
	if err := db.Model(&mappingdomain.SKUMapping{}).Where("upstream_sku_id = ?", 201).
		Update("upstream_stock", 0).Error; err != nil {
		t.Fatalf("reset stock failed: %v", err)
	}

	var sku productdomain.ProductSKU
	if err := db.First(&sku).Error; err != nil {
		t.Fatalf("load sku failed: %v", err)
	}

	err := svc.EnsureUpstreamStockForOrder(sku.ID, 1)
	if !errors.Is(err, mappingcontract.ErrUpstreamStockInsufficient) {
		t.Fatalf("expected ErrUpstreamStockInsufficient, got %v", err)
	}
}

func TestEnsureUpstreamStockRejectsWhenUpstreamDown(t *testing.T) {
	// 上游 500 必须阻断购买，同时保留本地状态。
	handler := func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream down", http.StatusInternalServerError)
	}
	svc, db, _, cleanup := setupMappingWithUpstreamHandler(t,
		"file:preorder_fail_open?mode=memory&cache=shared",
		handler,
	)
	defer cleanup()

	if err := db.Model(&mappingdomain.SKUMapping{}).Where("upstream_sku_id = ?", 201).
		Update("upstream_stock", 0).Error; err != nil {
		t.Fatalf("reset stock failed: %v", err)
	}

	var sku productdomain.ProductSKU
	if err := db.First(&sku).Error; err != nil {
		t.Fatalf("load sku failed: %v", err)
	}

	if err := svc.EnsureUpstreamStockForOrder(sku.ID, 1); !errors.Is(err, mappingcontract.ErrUpstreamCheckFailed) {
		t.Fatalf("expected check failure when upstream is down, got %v", err)
	}
}

func TestSyncProductRestoresStatusWhenUpstreamRecovers(t *testing.T) {
	// 之前已被标 inactive，上游 GetProduct 返回 IsActive=true → UpstreamStatus 应恢复为 active
	svc, db, mapping, cleanup := setupMappingWithUpstreamHandler(t,
		"file:sync_recover_active?mode=memory&cache=shared",
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"product": upstream.UpstreamProduct{
					ID:              101,
					Title:           jsonmap.JSON{"zh-CN": "P"},
					PriceAmount:     "10.00",
					Currency:        "CNY",
					FulfillmentType: constants.FulfillmentTypeAuto,
					IsActive:        true,
					SKUs: []upstream.UpstreamSKU{
						{ID: 201, SKUCode: "SKU-A", PriceAmount: "10.00", IsActive: true, StockQuantity: 50},
					},
				},
			})
		},
	)
	defer cleanup()

	// 先把 mapping 状态改为 inactive 模拟"之前已下架"
	if err := db.Model(&mappingdomain.Mapping{}).Where("id = ?", mapping.ID).
		Update("upstream_status", mappingdomain.UpstreamStatusInactive).Error; err != nil {
		t.Fatalf("preset inactive failed: %v", err)
	}

	if err := svc.SyncProduct(mapping.ID); err != nil {
		t.Fatalf("SyncProduct returned error: %v", err)
	}

	var got mappingdomain.Mapping
	if err := db.First(&got, mapping.ID).Error; err != nil {
		t.Fatalf("reload mapping failed: %v", err)
	}
	if got.UpstreamStatus != mappingdomain.UpstreamStatusActive {
		t.Fatalf("expected upstream_status to recover to active, got %q", got.UpstreamStatus)
	}
}

func TestImportUpstreamProductRejectsInactive(t *testing.T) {
	// 上游 GetProduct 返回 200 + is_active=false → 拒绝导入
	dsn := "file:import_reject_inactive?mode=memory&cache=shared"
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

	categoryRepo := categorygormstore.NewCategoryStore(db)
	if err := categoryRepo.Create(&categorydomain.Category{Slug: "c", NameJSON: jsonmap.JSON{"zh-CN": "C"}}); err != nil {
		t.Fatalf("create category failed: %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"product": upstream.UpstreamProduct{
				ID:          202,
				Title:       jsonmap.JSON{"zh-CN": "已下架商品"},
				PriceAmount: "10.00",
				IsActive:    false,
			},
		})
	}))
	defer server.Close()

	connService := siteconnectionapp.NewService(siteconnectiongormstore.New(db), "test-secret-key", t.TempDir())
	conn, err := connService.Create(siteconnectionapp.CreateInput{
		Name: "u", BaseURL: server.URL, ApiKey: "k", ApiSecret: "s",
		Protocol: constants.ConnectionProtocolDujiaoNext,
	})
	if err != nil {
		t.Fatalf("create connection failed: %v", err)
	}

	svc, err := newTestMappingService(
		mappinggormstore.NewMappingStore(db),
		mappinggormstore.NewSKUMappingStore(db),
		productgormstore.NewProductStore(db),
		productgormstore.NewSKUStore(db),
		categoryRepo,
		connService,
		noopLocalMediaRecorder{},
	)
	if err != nil {
		t.Fatalf("create product mapping service: %v", err)
	}

	_, importErr := svc.ImportUpstreamProduct(conn.ID, 202, 1, "")
	if !errors.Is(importErr, mappingcontract.ErrUpstreamProductNotFound) {
		t.Fatalf("expected ErrUpstreamProductNotFound for inactive upstream product, got %v", importErr)
	}

	var productCount int64
	if err := db.Model(&productdomain.Product{}).Count(&productCount).Error; err != nil {
		t.Fatalf("count products failed: %v", err)
	}
	if productCount != 0 {
		t.Fatalf("expected no local product created when import rejected, got %d", productCount)
	}
}

func TestImportUpstreamProductPrefersUpstreamSlug(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:import_upstream_slug?mode=memory&cache=shared"), &gorm.Config{})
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
	categoryRepo := categorygormstore.NewCategoryStore(db)
	if err := categoryRepo.Create(&categorydomain.Category{Slug: "c", NameJSON: jsonmap.JSON{"zh-CN": "C"}}); err != nil {
		t.Fatalf("create category failed: %v", err)
	}
	// 已软删除的商品仍占用唯一索引，导入必须避开
	if err := db.Exec("INSERT INTO products (category_id, slug, title_json, price_amount, deleted_at) VALUES (1, 'taken', '{}', 0, CURRENT_TIMESTAMP)").Error; err != nil {
		t.Fatalf("seed deleted product failed: %v", err)
	}

	upstreamSlugs := map[string]string{
		"/api/v1/upstream/products/1": "telegram-asia-iq964",
		"/api/v1/upstream/products/2": "taken",
		"/api/v1/upstream/products/3": "Bad Slug!",
		"/api/v1/upstream/products/4": "",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/api/v1/upstream/products/"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"product": upstream.UpstreamProduct{
				ID:          uint(id),
				Slug:        upstreamSlugs[r.URL.Path],
				Title:       jsonmap.JSON{"zh-CN": "P"},
				PriceAmount: "10.00",
				IsActive:    true,
				SKUs:        []upstream.UpstreamSKU{},
			},
		})
	}))
	defer server.Close()

	connService := siteconnectionapp.NewService(siteconnectiongormstore.New(db), "test-secret-key", t.TempDir())
	conn, err := connService.Create(siteconnectionapp.CreateInput{
		Name: "u", BaseURL: server.URL, ApiKey: "k", ApiSecret: "s",
		Protocol: constants.ConnectionProtocolDujiaoNext,
	})
	if err != nil {
		t.Fatalf("create connection failed: %v", err)
	}
	productRepo := productgormstore.NewProductStore(db)
	svc, err := newTestMappingService(
		mappinggormstore.NewMappingStore(db),
		mappinggormstore.NewSKUMappingStore(db),
		productRepo,
		productgormstore.NewSKUStore(db),
		categoryRepo,
		connService,
		noopLocalMediaRecorder{},
	)
	if err != nil {
		t.Fatalf("create product mapping service: %v", err)
	}

	cases := []struct {
		upstreamID uint
		want       string
	}{
		{1, "telegram-asia-iq964"},
		{2, "taken-2"},
		{3, ""}, // 非法 slug → 回退自动生成
		{4, ""}, // 未提供 slug → 回退自动生成
	}
	for _, tc := range cases {
		mapping, err := svc.ImportUpstreamProduct(conn.ID, tc.upstreamID, 1, "")
		if err != nil {
			t.Fatalf("import upstream %d failed: %v", tc.upstreamID, err)
		}
		var product productdomain.Product
		if err := db.First(&product, mapping.LocalProductID).Error; err != nil {
			t.Fatalf("load product failed: %v", err)
		}
		if tc.want != "" && product.Slug != tc.want {
			t.Fatalf("upstream %d: expected slug %q, got %q", tc.upstreamID, tc.want, product.Slug)
		}
		if tc.want == "" && !strings.HasPrefix(product.Slug, "upstream-") {
			t.Fatalf("upstream %d: expected fallback slug, got %q", tc.upstreamID, product.Slug)
		}
	}
}

// concurrentProductEditStore 固定复现：先读取旧快照，再提交管理员修改，最后让映射操作继续保存。
// 管理员更新在 GetByID 完成后执行，兼容 SQLite 单连接，无需 goroutine 或 sleep。
type concurrentProductEditStore struct {
	ProductStore
	snapshot     *productdomain.Product
	quickUpdates []map[string]interface{}
}

func (r *concurrentProductEditStore) GetByID(id string) (*productdomain.Product, error) {
	product, err := r.ProductStore.GetByID(id)
	if err != nil || product == nil || r.snapshot != nil {
		return product, err
	}
	r.snapshot = product
	if err := r.ProductStore.QuickUpdate(id, concurrentLocalProductFields()); err != nil {
		return nil, err
	}
	return product, nil
}

func (r *concurrentProductEditStore) QuickUpdate(id string, fields map[string]interface{}) error {
	r.quickUpdates = append(r.quickUpdates, fields)
	return r.ProductStore.QuickUpdate(id, fields)
}

// BindTx 保留并发写入观察，同时全部操作走事务句柄。
func (r *concurrentProductEditStore) BindTx(tx *gorm.DB) productcontract.Repository {
	return &concurrentProductEditTxStore{Repository: r.ProductStore.BindTx(tx), observer: r}
}

type concurrentProductEditTxStore struct {
	productcontract.Repository
	observer *concurrentProductEditStore
}

func (r *concurrentProductEditTxStore) GetByID(id string) (*productdomain.Product, error) {
	product, err := r.Repository.GetByID(id)
	if err != nil || product == nil || r.observer.snapshot != nil {
		return product, err
	}
	r.observer.snapshot = product
	if err := r.Repository.QuickUpdate(id, concurrentLocalProductFields()); err != nil {
		return nil, err
	}
	return product, nil
}

func (r *concurrentProductEditTxStore) QuickUpdate(id string, fields map[string]interface{}) error {
	r.observer.quickUpdates = append(r.observer.quickUpdates, fields)
	return r.Repository.QuickUpdate(id, fields)
}

func concurrentLocalProductFields() map[string]interface{} {
	return map[string]interface{}{
		"images":             jsonslice.Strings{"/uploads/admin-new.png"},
		"title_json":         jsonmap.JSON{"zh-CN": "admin title"},
		"description_json":   jsonmap.JSON{"zh-CN": "admin description"},
		"content_json":       jsonmap.JSON{"zh-CN": "admin content"},
		"instructions_json":  jsonmap.JSON{"zh-CN": "admin instructions"},
		"tags":               jsonslice.Strings{"admin tag"},
		"sort_order":         37,
		"manual_stock_total": 23,
	}
}

func setupConcurrentProductEdit(t *testing.T, handler http.HandlerFunc) (*mappingapp.Service, *gorm.DB, *mappingdomain.Mapping, *concurrentProductEditStore) {
	t.Helper()
	_, db, mapping, cleanup := setupMappingWithUpstreamHandler(t, filepath.Join(t.TempDir(), "mapping.db"), handler)
	t.Cleanup(cleanup)
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = pool.Close() })
	if err := db.Model(&productdomain.Product{}).Where("id = ?", mapping.LocalProductID).Updates(map[string]interface{}{
		"images": jsonslice.Strings{"/uploads/old.png"}, "description_json": jsonmap.JSON{"zh-CN": "old description"},
		"manual_form_schema_json": jsonmap.JSON{"local": "form"}, "cost_price_amount": "4.00",
	}).Error; err != nil {
		t.Fatal(err)
	}
	productRepo := &concurrentProductEditStore{ProductStore: productgormstore.NewProductStore(db)}
	connService := siteconnectionapp.NewService(siteconnectiongormstore.New(db), "test-secret-key", t.TempDir())
	svc, err := newTestMappingService(
		mappinggormstore.NewMappingStore(db), mappinggormstore.NewSKUMappingStore(db), productRepo,
		productgormstore.NewSKUStore(db), categorygormstore.NewCategoryStore(db), connService, noopLocalMediaRecorder{},
	)
	if err != nil {
		t.Fatal(err)
	}
	return svc, db, mapping, productRepo
}

func assertConcurrentProductEdit(t *testing.T, db *gorm.DB, productID uint, repo *concurrentProductEditStore, wantFields ...string) *productdomain.Product {
	t.Helper()
	if repo.snapshot == nil || !reflect.DeepEqual(repo.snapshot.Images, jsonslice.Strings{"/uploads/old.png"}) || repo.snapshot.DescriptionJSON["zh-CN"] != "old description" {
		t.Fatalf("expected mapping operation to retain the old product snapshot, got %+v", repo.snapshot)
	}
	var product productdomain.Product
	if err := db.First(&product, productID).Error; err != nil {
		t.Fatal(err)
	}
	gotLocal := map[string]interface{}{
		"images": product.Images, "title_json": product.TitleJSON, "description_json": product.DescriptionJSON,
		"content_json": product.ContentJSON, "instructions_json": product.InstructionsJSON, "tags": product.Tags,
		"sort_order": product.SortOrder, "manual_stock_total": product.ManualStockTotal,
	}
	if !reflect.DeepEqual(gotLocal, concurrentLocalProductFields()) {
		t.Errorf("concurrent local edits overwritten: got %+v, want %+v", gotLocal, concurrentLocalProductFields())
	}
	var gotFields []string
	for _, fields := range repo.quickUpdates {
		for field := range fields {
			gotFields = append(gotFields, field)
		}
	}
	slices.Sort(gotFields)
	slices.Sort(wantFields)
	if !reflect.DeepEqual(gotFields, wantFields) {
		t.Errorf("mapping wrote fields %v, want %v", gotFields, wantFields)
	}
	return &product
}

func TestSyncPreservesConcurrentLocalProductEdits(t *testing.T) {
	for _, scheduled := range []bool{false, true} {
		for _, autoPrice := range []bool{false, true} {
			for _, schema := range []struct {
				name string
				form jsonmap.JSON
			}{
				{"omitted", nil}, {"empty", jsonmap.JSON{}}, {"updated", jsonmap.JSON{"upstream": "form"}},
			} {
				t.Run(strconv.FormatBool(scheduled)+"/auto_price="+strconv.FormatBool(autoPrice)+"/form="+schema.name, func(t *testing.T) {
					source := upstream.UpstreamProduct{
						ID: 101, IsActive: true, FulfillmentType: constants.FulfillmentTypeAuto, ManualFormSchema: schema.form,
						SKUs: []upstream.UpstreamSKU{{ID: 201, SKUCode: "SKU-A", PriceAmount: "5.00", IsActive: true, StockQuantity: 20}},
					}
					svc, db, mapping, repo := setupConcurrentProductEdit(t, func(w http.ResponseWriter, r *http.Request) {
						if scheduled {
							listProductsHandler([]upstream.UpstreamProduct{source}, true)(w, r)
							return
						}
						w.Header().Set("Content-Type", "application/json")
						_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "product": source})
					})
					if err := db.Model(&siteconnectiondomain.Connection{}).Where("id = ?", mapping.ConnectionID).Updates(map[string]interface{}{
						"auto_sync_price": autoPrice, "exchange_rate": 2, "price_markup_percent": 40,
					}).Error; err != nil {
						t.Fatal(err)
					}
					var err error
					if scheduled {
						err = svc.SyncConnectionStock(mapping.ConnectionID, []mappingdomain.Mapping{*mapping}, 50, 200)
					} else {
						err = svc.SyncProduct(mapping.ID)
					}
					if err != nil {
						t.Fatal(err)
					}
					// 库存与交付类型变化分别在停售事务、完整同步事务通知下游。
					wantFields := []string{"updated_at", "updated_at"}
					wantForm := jsonmap.JSON{"local": "form"}
					if schema.form != nil {
						wantFields = append(wantFields, "manual_form_schema_json")
						wantForm = schema.form
					}
					wantPrice, wantCost := "10.00", "10.00"
					wantFields = append(wantFields, "cost_price_amount")
					if autoPrice {
						wantFields = append(wantFields, "price_amount")
						wantPrice = "14.00"
					}
					product := assertConcurrentProductEdit(t, db, mapping.LocalProductID, repo, wantFields...)
					if !reflect.DeepEqual(product.ManualFormSchemaJSON, wantForm) {
						t.Errorf("form not synchronized in storage and memory: product=%v snapshot=%v want=%v", product.ManualFormSchemaJSON, repo.snapshot.ManualFormSchemaJSON, wantForm)
					}
					if product.PriceAmount.String() != wantPrice || product.CostPriceAmount.String() != wantCost || !product.IsActive || !product.IsMapped {
						t.Errorf("unexpected synchronized product: %+v", product)
					}
					var gotMapping mappingdomain.Mapping
					if err := db.First(&gotMapping, mapping.ID).Error; err != nil {
						t.Fatal(err)
					}
					if gotMapping.UpstreamStatus != mappingdomain.UpstreamStatusActive || gotMapping.UpstreamFulfillmentType != constants.FulfillmentTypeAuto || gotMapping.LastSyncedAt == nil {
						t.Errorf("mapping not synchronized: %+v", gotMapping)
					}
					var skuMapping mappingdomain.SKUMapping
					if err := db.Where("product_mapping_id = ?", mapping.ID).First(&skuMapping).Error; err != nil {
						t.Fatal(err)
					}
					if skuMapping.UpstreamPrice.String() != "5.00" || skuMapping.UpstreamStock != 20 || !skuMapping.UpstreamIsActive || skuMapping.StockSyncedAt == nil {
						t.Errorf("SKU mapping not synchronized: %+v", skuMapping)
					}
				})
			}
		}
	}
}

func TestSyncUnavailablePreservesConcurrentLocalProductEdits(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		for _, active := range []bool{false, true} {
			t.Run("deleted="+strconv.FormatBool(deleted)+"/active="+strconv.FormatBool(active), func(t *testing.T) {
				svc, db, mapping, repo := setupConcurrentProductEdit(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if deleted {
						w.WriteHeader(http.StatusNotFound)
						_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": false, "error_code": "product_deleted"})
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "product": upstream.UpstreamProduct{ID: 101, IsActive: false}})
				})
				if err := db.Model(&productdomain.Product{}).Where("id = ?", mapping.LocalProductID).Update("is_active", active).Error; err != nil {
					t.Fatal(err)
				}
				if err := svc.SyncProduct(mapping.ID); err != nil {
					t.Fatal(err)
				}
				product := assertConcurrentProductEdit(t, db, mapping.LocalProductID, repo, "updated_at")
				if product.IsActive != active || !product.IsMapped || product.FulfillmentType != constants.FulfillmentTypeUpstream || product.PriceAmount.String() != "10.00" || product.ManualFormSchemaJSON["local"] != "form" {
					t.Errorf("unexpected unavailable product: %+v", product)
				}
				var gotMapping mappingdomain.Mapping
				if err := db.First(&gotMapping, mapping.ID).Error; err != nil {
					t.Fatal(err)
				}
				wantStatus := mappingdomain.UpstreamStatusInactive
				if deleted {
					wantStatus = mappingdomain.UpstreamStatusDeleted
				}
				if gotMapping.UpstreamStatus != wantStatus || !gotMapping.IsActive || gotMapping.LastSyncedAt == nil {
					t.Errorf("unexpected unavailable mapping: %+v", gotMapping)
				}
				var skuMapping mappingdomain.SKUMapping
				if err := db.Where("product_mapping_id = ?", mapping.ID).First(&skuMapping).Error; err != nil {
					t.Fatal(err)
				}
				var sku productdomain.ProductSKU
				if err := db.First(&sku, skuMapping.LocalSKUID).Error; err != nil {
					t.Fatal(err)
				}
				if skuMapping.UpstreamIsActive || skuMapping.UpstreamStock != 0 || skuMapping.StockSyncedAt == nil || !sku.IsActive {
					t.Errorf("SKU not deactivated: mapping=%+v SKU=%+v", skuMapping, sku)
				}
			})
		}
	}
}

func TestReapplyMarkupPreservesConcurrentLocalProductEdits(t *testing.T) {
	for _, sourcePrice := range []string{"5.00", "0.00"} {
		t.Run(sourcePrice, func(t *testing.T) {
			svc, db, mapping, repo := setupConcurrentProductEdit(t, func(w http.ResponseWriter, r *http.Request) {
				t.Error("markup reapply must not call upstream")
				http.Error(w, "unexpected upstream request", http.StatusInternalServerError)
			})
			if err := db.Model(&siteconnectiondomain.Connection{}).Where("id = ?", mapping.ConnectionID).Updates(map[string]interface{}{
				"exchange_rate": 2, "price_markup_percent": 40,
			}).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&mappingdomain.SKUMapping{}).Where("product_mapping_id = ?", mapping.ID).Update("upstream_price", sourcePrice).Error; err != nil {
				t.Fatal(err)
			}
			updated, err := svc.ReapplyMarkup(mapping.ConnectionID)
			if err != nil || updated != 1 {
				t.Fatalf("ReapplyMarkup = (%d, %v), want (1, nil)", updated, err)
			}
			product := assertConcurrentProductEdit(t, db, mapping.LocalProductID, repo, "price_amount", "cost_price_amount")
			wantPrice, wantCost := "14.00", "10.00"
			if sourcePrice == "0.00" {
				wantPrice, wantCost = "0.00", "0.00"
			}
			if product.PriceAmount.String() != wantPrice || product.CostPriceAmount.String() != wantCost || repo.snapshot.PriceAmount.String() != wantPrice || repo.snapshot.CostPriceAmount.String() != wantCost {
				t.Errorf("prices not reapplied in storage and memory: product=%+v snapshot=%+v", product, repo.snapshot)
			}
			if !product.IsActive || !product.IsMapped || product.FulfillmentType != constants.FulfillmentTypeUpstream || product.ManualFormSchemaJSON["local"] != "form" {
				t.Errorf("markup reapply changed unrelated fields: %+v", product)
			}
		})
	}
}

func TestDeleteMappingPreservesConcurrentLocalProductEdits(t *testing.T) {
	for _, fulfillment := range []string{constants.FulfillmentTypeUpstream, constants.FulfillmentTypeManual, constants.FulfillmentTypeAuto} {
		for _, active := range []bool{false, true} {
			t.Run(fulfillment+"/active="+strconv.FormatBool(active), func(t *testing.T) {
				svc, db, mapping, repo := setupConcurrentProductEdit(t, http.NotFound)
				if err := db.Model(&productdomain.Product{}).Where("id = ?", mapping.LocalProductID).Updates(map[string]interface{}{
					"fulfillment_type": fulfillment, "is_active": active,
				}).Error; err != nil {
					t.Fatal(err)
				}
				if err := svc.Delete(mapping.ID); err != nil {
					t.Fatal(err)
				}
				wantFields := []string{"is_mapped"}
				wantFulfillment, wantActive := fulfillment, active
				if fulfillment == constants.FulfillmentTypeUpstream {
					wantFields = append(wantFields, "fulfillment_type", "is_active")
					wantFulfillment, wantActive = constants.FulfillmentTypeManual, false
				}
				product := assertConcurrentProductEdit(t, db, mapping.LocalProductID, repo, wantFields...)
				if product.IsMapped || repo.snapshot.IsMapped || product.FulfillmentType != wantFulfillment || repo.snapshot.FulfillmentType != wantFulfillment || product.IsActive != wantActive || repo.snapshot.IsActive != wantActive {
					t.Errorf("unexpected detached product: product=%+v snapshot=%+v", product, repo.snapshot)
				}
				if product.PriceAmount.String() != "10.00" || product.CostPriceAmount.String() != "4.00" || product.ManualFormSchemaJSON["local"] != "form" {
					t.Errorf("mapping deletion changed unrelated fields: %+v", product)
				}
				if got, err := svc.GetByID(mapping.ID); err != nil || got != nil {
					t.Errorf("mapping not deleted: mapping=%+v error=%v", got, err)
				}
				if got, err := svc.GetSKUMappings(mapping.ID); err != nil || len(got) != 0 {
					t.Errorf("SKU mappings not deleted: mappings=%+v error=%v", got, err)
				}
				var skuCount int64
				if err := db.Model(&productdomain.ProductSKU{}).Where("product_id = ? AND deleted_at IS NULL", mapping.LocalProductID).Count(&skuCount).Error; err != nil || skuCount != 1 {
					t.Errorf("local SKU not preserved: count=%d error=%v", skuCount, err)
				}
			})
		}
	}
}

// 一个映射的第二个规格或商品基准价写入失败时，已经写过的规格价格必须一起回滚。
// 另一个映射继续提交，成功数只能统计完整提交的商品；单写连接同时验证事务绑定。
func TestReapplyMarkupRollsBackFailedProductAndContinuesOtherMappings(t *testing.T) {
	for _, failurePoint := range []string{"second sku", "product base price"} {
		t.Run(failurePoint, func(t *testing.T) {
			svc, db, mapping, cleanup := setupMappingWithUpstreamHandler(t, filepath.Join(t.TempDir(), "markup_rollback.db"), func(w http.ResponseWriter, _ *http.Request) {
				t.Error("local markup reapply must not request upstream")
				w.WriteHeader(http.StatusInternalServerError)
			})
			defer cleanup()
			pool, err := db.DB()
			if err != nil {
				t.Fatal(err)
			}
			pool.SetMaxOpenConns(1)
			defer pool.Close()
			if err := db.Model(&siteconnectiondomain.Connection{}).Where("id = ?", mapping.ConnectionID).Updates(map[string]interface{}{"exchange_rate": 2, "price_markup_percent": 40}).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&productdomain.Product{}).Where("id = ?", mapping.LocalProductID).Updates(map[string]interface{}{"price_amount": "20.00", "cost_price_amount": "8.00"}).Error; err != nil {
				t.Fatal(err)
			}
			var firstMapping mappingdomain.SKUMapping
			if err := db.Where("product_mapping_id = ?", mapping.ID).First(&firstMapping).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&productdomain.ProductSKU{}).Where("id = ?", firstMapping.LocalSKUID).Updates(map[string]interface{}{"price_amount": "20.00", "cost_price_amount": "8.00"}).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&mappingdomain.SKUMapping{}).Where("id = ?", firstMapping.ID).Update("upstream_price", "5.00").Error; err != nil {
				t.Fatal(err)
			}
			second := productdomain.ProductSKU{ProductID: mapping.LocalProductID, SKUCode: "SKU-B", PriceAmount: money.FromDecimal(decimal.NewFromInt(30)), CostPriceAmount: money.FromDecimal(decimal.NewFromInt(12)), IsActive: true}
			if err := db.Create(&second).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Create(&mappingdomain.SKUMapping{ProductMappingID: mapping.ID, LocalSKUID: second.ID, UpstreamSKUID: 202, UpstreamPrice: money.FromDecimal(decimal.NewFromInt(7)), UpstreamIsActive: true}).Error; err != nil {
				t.Fatal(err)
			}
			other := productdomain.Product{CategoryID: 1, Slug: "markup-success", TitleJSON: jsonmap.JSON{"zh-CN": "成功商品"}, PriceAmount: money.FromDecimal(decimal.NewFromInt(50)), CostPriceAmount: money.FromDecimal(decimal.NewFromInt(20)), FulfillmentType: constants.FulfillmentTypeUpstream, IsMapped: true, IsActive: true}
			if err := db.Create(&other).Error; err != nil {
				t.Fatal(err)
			}
			otherSKU := productdomain.ProductSKU{ProductID: other.ID, SKUCode: "SKU-C", PriceAmount: other.PriceAmount, CostPriceAmount: other.CostPriceAmount, IsActive: true}
			if err := db.Create(&otherSKU).Error; err != nil {
				t.Fatal(err)
			}
			otherMapping := mappingdomain.Mapping{ConnectionID: mapping.ConnectionID, LocalProductID: other.ID, UpstreamProductID: 102, IsActive: true, UpstreamStatus: mappingdomain.UpstreamStatusActive}
			if err := db.Create(&otherMapping).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Create(&mappingdomain.SKUMapping{ProductMappingID: otherMapping.ID, LocalSKUID: otherSKU.ID, UpstreamSKUID: 203, UpstreamPrice: money.FromDecimal(decimal.NewFromInt(10)), UpstreamIsActive: true}).Error; err != nil {
				t.Fatal(err)
			}
			failure := errors.New("injected markup write failure")
			written := make(map[uint]bool)
			if err := db.Callback().Update().After("gorm:update").Register("test:fail_reapply_write", func(tx *gorm.DB) {
				if tx.Error != nil || len(tx.Statement.Vars) == 0 {
					return
				}
				// 在 SQL 已执行后注错，确保回滚的确撤销已经发生的写入。
				id := fmt.Sprint(tx.Statement.Vars[len(tx.Statement.Vars)-1])
				if tx.Statement.Table == "product_skus" {
					if id == strconv.FormatUint(uint64(firstMapping.LocalSKUID), 10) {
						written[firstMapping.LocalSKUID] = true
					}
					if id == strconv.FormatUint(uint64(second.ID), 10) {
						written[second.ID] = true
					}
				}
				if failurePoint == "second sku" && tx.Statement.Table == "product_skus" && id == strconv.FormatUint(uint64(second.ID), 10) || failurePoint == "product base price" && tx.Statement.Table == "products" && id == strconv.FormatUint(uint64(mapping.LocalProductID), 10) {
					tx.AddError(failure)
				}
			}); err != nil {
				t.Fatal(err)
			}
			updated, err := svc.ReapplyMarkupLocal(mapping.ConnectionID)
			if updated != 1 || !errors.Is(err, failure) {
				t.Fatalf("reapply = (%d, %v), want one committed product and injected error", updated, err)
			}
			if !written[firstMapping.LocalSKUID] || !written[second.ID] {
				t.Fatalf("fault did not occur after writing both SKU prices: %v", written)
			}
			for _, want := range []struct {
				id          uint
				price, cost string
			}{{firstMapping.LocalSKUID, "20.00", "8.00"}, {second.ID, "30.00", "12.00"}, {otherSKU.ID, "28.00", "20.00"}} {
				var got productdomain.ProductSKU
				if err := db.First(&got, want.id).Error; err != nil {
					t.Fatal(err)
				}
				if got.PriceAmount.String() != want.price || got.CostPriceAmount.String() != want.cost {
					t.Fatalf("SKU %d price/cost = %s/%s, want %s/%s", want.id, got.PriceAmount.String(), got.CostPriceAmount.String(), want.price, want.cost)
				}
			}
			for _, want := range []struct {
				id          uint
				price, cost string
			}{{mapping.LocalProductID, "20.00", "8.00"}, {other.ID, "28.00", "20.00"}} {
				var got productdomain.Product
				if err := db.First(&got, want.id).Error; err != nil {
					t.Fatal(err)
				}
				if got.PriceAmount.String() != want.price || got.CostPriceAmount.String() != want.cost {
					t.Fatalf("product %d price/cost = %s/%s, want %s/%s", want.id, got.PriceAmount.String(), got.CostPriceAmount.String(), want.price, want.cost)
				}
			}
		})
	}
}

func TestBatchImportByCategoryUsesServerFilterWhenSupported(t *testing.T) {
	var categoryCalls int32
	var queryMu sync.Mutex
	var seenCategoryQueries []string
	svc, db, mapping, cleanup := setupMappingWithUpstreamHandler(t,
		"file:batch_import_server_cat_filter?mode=memory&cache=shared",
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/upstream/categories":
				atomic.AddInt32(&categoryCalls, 1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":                      true,
					"product_category_filter": true,
					"categories": []upstream.UpstreamCategory{
						{ID: 9, Slug: "filtered-cat", Name: jsonmap.JSON{"zh-CN": "过滤分类"}},
					},
				})
			case "/api/v1/upstream/products":
				queryMu.Lock()
				seenCategoryQueries = append(seenCategoryQueries, r.URL.Query().Get("category_id"))
				queryMu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":          true,
					"category_id": 9,
					"items": []upstream.UpstreamProduct{{
						ID:              910,
						Slug:            "filtered-cat-item",
						Title:           jsonmap.JSON{"zh-CN": "分类商品"},
						PriceAmount:     "10.00",
						Currency:        "CNY",
						FulfillmentType: constants.FulfillmentTypeAuto,
						IsActive:        true,
						CategoryID:      9,
						SKUs: []upstream.UpstreamSKU{
							{ID: 911, SKUCode: "SKU-F", PriceAmount: "10.00", IsActive: true},
						},
					}},
					"total":     1,
					"page":      1,
					"page_size": 200,
				})
			default:
				http.NotFound(w, r)
			}
		},
	)
	defer cleanup()
	svc.SetCategoryCreator(categoryapp.NewService(categorygormstore.NewCategoryStore(db)))

	result, err := svc.BatchImportByCategory(mapping.ConnectionID, 9, true, 0, reviewBatchID)
	if err != nil {
		t.Fatalf("BatchImportByCategory returned error: %v", err)
	}
	if result.Total != 1 || result.SuccessCount != 1 || result.CategoryID == 0 || result.CategoryName != "过滤分类" {
		t.Fatalf("unexpected batch import result: %+v", result)
	}
	if calls := atomic.LoadInt32(&categoryCalls); calls != 1 {
		t.Fatalf("expected ListCategories to be called once, got %d", calls)
	}
	queryMu.Lock()
	queries := append([]string(nil), seenCategoryQueries...)
	queryMu.Unlock()
	if len(queries) != 1 || queries[0] != "9" {
		t.Fatalf("expected category_id=9 query, got %v", queries)
	}
	var cat categorydomain.Category
	if err := db.First(&cat, result.CategoryID).Error; err != nil {
		t.Fatalf("expected auto-created category %d: %v", result.CategoryID, err)
	}
}

func TestBatchImportByCategoryFallsBackWhenServerFilterUnsupported(t *testing.T) {
	var sawCategoryQuery atomic.Bool
	svc, _, mapping, cleanup := setupMappingWithUpstreamHandler(t,
		"file:batch_import_cat_filter_fallback?mode=memory&cache=shared",
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/upstream/categories":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":                      true,
					"product_category_filter": false,
					"categories": []upstream.UpstreamCategory{
						{ID: 9, Slug: "cat-9", Name: jsonmap.JSON{"zh-CN": "九"}},
						{ID: 10, Slug: "cat-10", Name: jsonmap.JSON{"zh-CN": "十"}},
					},
				})
			case "/api/v1/upstream/products":
				if r.URL.Query().Has("category_id") {
					sawCategoryQuery.Store(true)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok": true,
					"items": []upstream.UpstreamProduct{
						{
							ID:              920,
							Slug:            "cat-9-item",
							Title:           jsonmap.JSON{"zh-CN": "目标商品"},
							PriceAmount:     "10.00",
							Currency:        "CNY",
							FulfillmentType: constants.FulfillmentTypeAuto,
							IsActive:        true,
							CategoryID:      9,
							SKUs:            []upstream.UpstreamSKU{{ID: 921, SKUCode: "SKU-9", PriceAmount: "10.00", IsActive: true}},
						},
						{
							ID:              922,
							Slug:            "cat-10-item",
							Title:           jsonmap.JSON{"zh-CN": "其他商品"},
							PriceAmount:     "10.00",
							Currency:        "CNY",
							FulfillmentType: constants.FulfillmentTypeAuto,
							IsActive:        true,
							CategoryID:      10,
							SKUs:            []upstream.UpstreamSKU{{ID: 923, SKUCode: "SKU-10", PriceAmount: "10.00", IsActive: true}},
						},
					},
					"total":     2,
					"page":      1,
					"page_size": 200,
				})
			default:
				http.NotFound(w, r)
			}
		},
	)
	defer cleanup()

	result, err := svc.BatchImportByCategory(mapping.ConnectionID, 9, false, 1, reviewBatchID)
	if err != nil {
		t.Fatalf("BatchImportByCategory returned error: %v", err)
	}
	if sawCategoryQuery.Load() {
		t.Fatal("did not expect category_id query when ProductCategoryFilter is false")
	}
	if result.Total != 1 || result.SuccessCount != 1 {
		t.Fatalf("expected only category 9 product imported (1/1), got %+v", result)
	}
}

func TestBatchImportByCategoryUncategorizedNeverSendsCategoryQuery(t *testing.T) {
	var sawCategoryQuery atomic.Bool
	svc, _, mapping, cleanup := setupMappingWithUpstreamHandler(t,
		"file:batch_import_uncategorized_no_query?mode=memory&cache=shared",
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/upstream/categories":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":                      true,
					"product_category_filter": true,
					"categories":              []upstream.UpstreamCategory{},
				})
			case "/api/v1/upstream/products":
				if r.URL.Query().Has("category_id") {
					sawCategoryQuery.Store(true)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok": true,
					"items": []upstream.UpstreamProduct{{
						ID:              930,
						Slug:            "uncat-item",
						Title:           jsonmap.JSON{"zh-CN": "未分类商品"},
						PriceAmount:     "10.00",
						Currency:        "CNY",
						FulfillmentType: constants.FulfillmentTypeAuto,
						IsActive:        true,
						CategoryID:      0,
						SKUs:            []upstream.UpstreamSKU{{ID: 931, SKUCode: "SKU-0", PriceAmount: "10.00", IsActive: true}},
					}},
					"total":     1,
					"page":      1,
					"page_size": 200,
				})
			default:
				http.NotFound(w, r)
			}
		},
	)
	defer cleanup()

	result, err := svc.BatchImportByCategory(mapping.ConnectionID, 0, false, 1, reviewBatchID)
	if err != nil {
		t.Fatalf("BatchImportByCategory returned error: %v", err)
	}
	if sawCategoryQuery.Load() {
		t.Fatal("did not expect category_id query when upstreamCategoryID == 0")
	}
	if result.Total != 1 || result.SuccessCount != 1 {
		t.Fatalf("expected 1/1 uncategorized product imported, got %+v", result)
	}
}

func TestBatchImportByCategoryStillFiltersLocallyWhenUpstreamIgnoresFilter(t *testing.T) {
	svc, _, mapping, cleanup := setupMappingWithUpstreamHandler(t,
		"file:batch_import_local_filter_guard?mode=memory&cache=shared",
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/upstream/categories":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":                      true,
					"product_category_filter": true,
					"categories": []upstream.UpstreamCategory{
						{ID: 9, Slug: "cat-9", Name: jsonmap.JSON{"zh-CN": "九"}},
					},
				})
			case "/api/v1/upstream/products":
				// 模拟宣称支持过滤但未回声 category_id 且混杂返回其他分类的商品
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok": true,
					"items": []upstream.UpstreamProduct{
						{
							ID:              940,
							Slug:            "cat-9-match",
							Title:           jsonmap.JSON{"zh-CN": "命中商品"},
							PriceAmount:     "10.00",
							Currency:        "CNY",
							FulfillmentType: constants.FulfillmentTypeAuto,
							IsActive:        true,
							CategoryID:      9,
							SKUs:            []upstream.UpstreamSKU{{ID: 941, SKUCode: "SKU-941", PriceAmount: "10.00", IsActive: true}},
						},
						{
							ID:              942,
							Slug:            "cat-11-noise",
							Title:           jsonmap.JSON{"zh-CN": "越界商品"},
							PriceAmount:     "10.00",
							Currency:        "CNY",
							FulfillmentType: constants.FulfillmentTypeAuto,
							IsActive:        true,
							CategoryID:      11,
							SKUs:            []upstream.UpstreamSKU{{ID: 943, SKUCode: "SKU-943", PriceAmount: "10.00", IsActive: true}},
						},
					},
					"total":     2,
					"page":      1,
					"page_size": 200,
				})
			default:
				http.NotFound(w, r)
			}
		},
	)
	defer cleanup()

	result, err := svc.BatchImportByCategory(mapping.ConnectionID, 9, false, 1, reviewBatchID)
	if err != nil {
		t.Fatalf("BatchImportByCategory returned error: %v", err)
	}
	if result.Total != 1 || result.SuccessCount != 1 {
		t.Fatalf("expected local filter guard to keep only category 9 (1/1), got %+v", result)
	}
}

func TestBatchImportByCategoryFailsFastWhenRequiredCategoryTreeFails(t *testing.T) {
	var productCalls int32
	svc, _, mapping, cleanup := setupMappingWithUpstreamHandler(t,
		"file:batch_import_cat_fail_fast?mode=memory&cache=shared",
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/upstream/categories":
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error_code":"internal_error","error_message":"boom"}`))
			case "/api/v1/upstream/products":
				atomic.AddInt32(&productCalls, 1)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "items": []upstream.UpstreamProduct{}, "total": 0})
			default:
				http.NotFound(w, r)
			}
		},
	)
	defer cleanup()

	if _, err := svc.BatchImportByCategory(mapping.ConnectionID, 9, true, 0, reviewBatchID); err == nil {
		t.Fatal("expected error when autoCreateCategory requires categories and ListCategories fails")
	}
	if calls := atomic.LoadInt32(&productCalls); calls != 0 {
		t.Fatalf("expected fail-fast without scanning upstream products, got %d ListProducts calls", calls)
	}
}

func TestBatchImportCategoryReviewBeforeWrite(t *testing.T) {
	var details atomic.Int32
	svc, _, mapping, _ := setupAvailabilityTest(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/upstream/products":
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "page": page, "page_size": 1, "total": 2, "items": []upstream.UpstreamProduct{batchReviewProduct(uint(101 + page))}})
		case "/api/v1/upstream/products/102":
			details.Add(1)
			writeAvailabilityProduct(w, batchReviewProduct(102))
		case "/api/v1/upstream/products/103":
			details.Add(1)
			p := batchReviewProduct(103)
			p.CategoryID = 10
			writeAvailabilityProduct(w, p)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	first, err := svc.ListCatalog(ctx, mapping.ConnectionID, "", 0, false)
	if err != nil || first.Complete {
		t.Fatalf("first page %v, %v", first, err)
	}
	last, err := svc.ListCatalog(ctx, mapping.ConnectionID, first.Version, 1, false)
	if err != nil || !last.Complete {
		t.Fatalf("second page %v, %v", last, err)
	}
	result, err := svc.BatchImportByCategory(mapping.ConnectionID, 9, false, 1, reviewBatchID, first.Version)
	if !errors.Is(err, mappingapp.ErrCatalogIncomplete) || result != nil || details.Load() != 2 {
		t.Fatalf("result %v, err %v, details %d", result, err, details.Load())
	}
	if ids, err := svc.GetMappedUpstreamIDs(mapping.ConnectionID); err != nil || !slices.Equal(ids, []uint{101}) {
		t.Fatalf("partial write: %v %v", ids, err)
	}
}

func TestBatchImportCategoryRateLimitDoesNotTriggerFullScan(t *testing.T) {
	var categories, lists atomic.Int32
	svc, _, mapping, _ := setupAvailabilityTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/upstream/categories" {
			categories.Add(1)
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		lists.Add(1)
		http.NotFound(w, r)
	})
	_, err := svc.BatchImportByCategory(mapping.ConnectionID, 9, false, 1, reviewBatchID)
	var cooldown *upstream.PreviewCooldown
	if !errors.As(err, &cooldown) || categories.Load() != 1 || lists.Load() != 0 {
		t.Fatalf("rate limit caused extra requests: %v categories=%d lists=%d", err, categories.Load(), lists.Load())
	}
}

func TestBatchImportCategoryFilterRespectsConfirmedOrderAndRejectsScopeDrift(t *testing.T) {
	for _, scenario := range []string{"reordered", "replaced_mapped", "disabled_pending"} {
		t.Run(scenario, func(t *testing.T) {
			var filtered atomic.Int32
			svc, _, mapping, _ := setupAvailabilityTest(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/upstream/categories":
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "categories": []upstream.UpstreamCategory{{ID: 9}}, "product_category_filter": true})
				case "/api/v1/upstream/products":
					if !r.URL.Query().Has("category_id") {
						listProductsHandler([]upstream.UpstreamProduct{batchReviewProduct(102), batchReviewProduct(101), batchReviewProduct(103)}, false)(w, r)
						return
					}
					if r.URL.Query().Get("category_id") != "9" {
						t.Errorf("wrong category %s", r.URL.RawQuery)
					}
					filtered.Add(1)
					products := []upstream.UpstreamProduct{batchReviewProduct(103), batchReviewProduct(102), batchReviewProduct(101)}
					switch scenario {
					case "replaced_mapped":
						products[2] = batchReviewProduct(104)
					case "disabled_pending":
						products[0].IsActive = false
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "items": products, "total": len(products), "category_id": 9})
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					http.NotFound(w, r)
				}
			})
			first, err := svc.ListCatalog(context.Background(), mapping.ConnectionID, "", 0, false)
			if err != nil || !first.Complete {
				t.Fatalf("preview %v, %v", first, err)
			}
			result, err := svc.BatchImportByCategory(mapping.ConnectionID, 9, false, 1, reviewBatchID, first.Version)
			if filtered.Load() != 1 {
				t.Fatalf("filtered requests %d", filtered.Load())
			}
			if scenario == "reordered" {
				if err != nil || result.ExistingCount != 1 || result.CreatedCount != 2 || !slices.Equal(result.MappedIDs, []uint{102, 101, 103}) {
					t.Fatalf("wrong import scope: %+v, err=%v", result, err)
				}
				return
			}
			if !errors.Is(err, mappingapp.ErrCatalogIncomplete) || result != nil {
				t.Fatalf("drift accepted: %v, err=%v", result, err)
			}
			if ids, err := svc.GetMappedUpstreamIDs(mapping.ConnectionID); err != nil || !slices.Equal(ids, []uint{101}) {
				t.Fatalf("partial write: %v %v", ids, err)
			}
		})
	}
}

func TestBatchImportRequiresCompletePricingChainBeforeDownloading(t *testing.T) {
	var downloads atomic.Int32
	svc, db, mapping, _ := setupAvailabilityTest(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/upstream/categories":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "categories": []upstream.UpstreamCategory{{ID: 9, ParentID: 8}}})
		case "/api/v1/upstream/products":
			product := batchReviewProduct(103)
			product.Images = []string{"/uploads/cover.png"}
			listProductsHandler([]upstream.UpstreamProduct{product}, false)(w, r)
		default:
			downloads.Add(1)
			http.NotFound(w, r)
		}
	})
	if err := db.Model(&siteconnectiondomain.Connection{}).Where("id = ?", mapping.ConnectionID).Update("category_markups", jsonmap.JSON{"7": 50}).Error; err != nil {
		t.Fatal(err)
	}
	result, err := svc.BatchImportByCategory(mapping.ConnectionID, 9, false, 1, reviewBatchID)
	if err != nil || result.SuccessCount != 0 || len(result.Errors) != 1 || !errors.Is(result.Errors[0].Cause, mappingcontract.ErrUpstreamCategoryUnavailable) || downloads.Load() != 0 {
		t.Fatalf("unsafe import: %+v err=%v downloads=%d", result, err, downloads.Load())
	}
}

func TestImportDefaultSKUUsesValidConvertedCost(t *testing.T) {
	svc, db, mapping, _ := setupAvailabilityTest(t, func(w http.ResponseWriter, r *http.Request) {
		product := batchReviewProduct(102)
		product.SKUs = []upstream.UpstreamSKU{}
		product.PriceAmount = "5.25"
		if strings.HasSuffix(r.URL.Path, "/103") {
			product.ID = 103
			product.PriceAmount = "-5.25"
		}
		writeAvailabilityProduct(w, product)
	})
	conn := db.Model(&siteconnectiondomain.Connection{}).Where("id = ?", mapping.ConnectionID)
	if err := conn.Update("exchange_rate", 2).Error; err != nil {
		t.Fatal(err)
	}
	imported, err := svc.ImportUpstreamProduct(mapping.ConnectionID, 102, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	var sku productdomain.ProductSKU
	if err := db.Where("product_id = ?", imported.LocalProductID).First(&sku).Error; err != nil || sku.CostPriceAmount.String() != "10.50" {
		t.Fatalf("default cost %s, err=%v", sku.CostPriceAmount.String(), err)
	}
	if _, err := svc.ImportUpstreamProduct(mapping.ConnectionID, 103, 1, ""); !errors.Is(err, upstream.ErrUpstreamInvalidResponse) {
		t.Fatalf("invalid cost accepted: %v", err)
	}
	if err := conn.Update("exchange_rate", 0).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ImportUpstreamProduct(mapping.ConnectionID, 103, 1, ""); !errors.Is(err, siteconnectioncontract.ErrInvalid) {
		t.Fatalf("invalid rate accepted: %v", err)
	}
}
