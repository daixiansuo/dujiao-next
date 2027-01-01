package gormstore

import (
	"fmt"
	"reflect"
	"strconv"
	"testing"
	"time"

	cardsecretdomain "github.com/dujiao-next/internal/modules/cardsecret/domain"
	mappingdomain "github.com/dujiao-next/internal/modules/catalog/mapping/domain"

	siteconnectiondomain "github.com/dujiao-next/internal/modules/siteconnection/domain"

	productcontract "github.com/dujiao-next/internal/modules/catalog/product/contract"
	productdomain "github.com/dujiao-next/internal/modules/catalog/product/domain"

	categorydomain "github.com/dujiao-next/internal/modules/catalog/category/domain"

	"github.com/dujiao-next/internal/constants"
	"github.com/dujiao-next/internal/shared/jsonmap"
	"github.com/dujiao-next/internal/shared/money"

	"github.com/glebarez/sqlite"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

func setupProductStoreTest(t *testing.T) (*ProductStore, *gorm.DB) {
	t.Helper()
	dsn := fmt.Sprintf("file:product_repository_test_%d?mode=memory&cache=shared", time.Now().UnixNano())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		NowFunc: func() time.Time { return time.Now().UTC() },
	})
	if err != nil {
		t.Fatalf("open sqlite failed: %v", err)
	}
	if err := db.AutoMigrate(
		&categorydomain.Category{},
		&productdomain.Product{},
		&productdomain.ProductSKU{},
		&cardsecretdomain.Secret{},
		&siteconnectiondomain.Connection{},
		&mappingdomain.Mapping{},
		&mappingdomain.SKUMapping{},
	); err != nil {
		t.Fatalf("migrate product/sku/card_secret/mappings failed: %v", err)
	}
	defaultCategory := categorydomain.Category{
		ID:       1,
		Slug:     "default-test-category",
		NameJSON: jsonmap.JSON{"zh-CN": "default"},
		IsActive: true,
	}
	if err := db.Create(&defaultCategory).Error; err != nil {
		t.Fatalf("seed default category failed: %v", err)
	}
	return NewProductStore(db), db
}

func TestUpstreamStockFiltersUseEffectiveSKUs(t *testing.T) {
	for _, state := range []string{"local_off", "sku_off", "mapping_off", "upstream_off", "sku_deleted", "invalid_stock", "available", "unlimited"} {
		t.Run(state, func(t *testing.T) {
			store, db := setupProductStoreTest(t)
			product := createManualProduct(t, store, "effective-stock", 0, 0, 0)
			if err := db.Model(product).Update("fulfillment_type", constants.FulfillmentTypeUpstream).Error; err != nil {
				t.Fatal(err)
			}
			zero := createManualSKU(t, db, product.ID, "ZERO", 0, 0, 0, true)
			other := createManualSKU(t, db, product.ID, "OTHER", 0, 0, 0, state != "local_off")
			connection := siteconnectiondomain.Connection{Name: "fixture", BaseURL: "https://example.test"}
			if err := db.Create(&connection).Error; err != nil {
				t.Fatal(err)
			}
			mapping := mappingdomain.Mapping{LocalProductID: product.ID, ConnectionID: connection.ID, UpstreamProductID: 100, IsActive: true, UpstreamStatus: mappingdomain.UpstreamStatusActive}
			if err := db.Create(&mapping).Error; err != nil {
				t.Fatal(err)
			}
			for _, sku := range []*productdomain.ProductSKU{zero, other} {
				stock := 0
				if sku.ID == other.ID {
					stock = 50
					if state == "unlimited" || state == "local_off" {
						stock = -1
					}
					if state == "invalid_stock" {
						stock = -2
					}
				}
				sm := mappingdomain.SKUMapping{ProductMappingID: mapping.ID, LocalSKUID: sku.ID, UpstreamSKUID: sku.ID + 100, UpstreamIsActive: true, UpstreamStock: stock}
				if err := db.Create(&sm).Error; err != nil {
					t.Fatal(err)
				}
				if sku.ID == other.ID && state == "sku_off" {
					if err := db.Model(&sm).Update("upstream_is_active", false).Error; err != nil {
						t.Fatal(err)
					}
				}
			}
			switch state {
			case "mapping_off":
				if err := db.Model(&mapping).Update("is_active", false).Error; err != nil {
					t.Fatal(err)
				}
			case "upstream_off":
				if err := db.Model(&mapping).Update("upstream_status", mappingdomain.UpstreamStatusInactive).Error; err != nil {
					t.Fatal(err)
				}
			case "sku_deleted":
				if err := db.Model(other).Update("deleted_at", time.Now()).Error; err != nil {
					t.Fatal(err)
				}
			}
			for _, status := range []string{"low", "normal", "unlimited"} {
				_, total, err := store.List(productcontract.ListFilter{StockStatus: status})
				want := int64(0)
				if status == "normal" && state == "available" || status == "unlimited" && state == "unlimited" || status == "low" && state != "available" && state != "unlimited" {
					want = 1
				}
				if err != nil || total != want {
					t.Fatalf("stock filter %s total=%d want=%d err=%v", status, total, want, err)
				}
			}
		})
	}
}

func createManualProduct(t *testing.T, repo *ProductStore, slug string, total int, locked int, sold int) *productdomain.Product {
	t.Helper()
	product := &productdomain.Product{
		CategoryID:        1,
		Slug:              slug,
		TitleJSON:         jsonmap.JSON{"zh-CN": "测试商品"},
		PriceAmount:       money.FromDecimal(decimal.NewFromInt(100)),
		PurchaseType:      constants.ProductPurchaseMember,
		FulfillmentType:   constants.FulfillmentTypeManual,
		ManualStockTotal:  total,
		ManualStockLocked: locked,
		ManualStockSold:   sold,
		IsActive:          true,
	}
	if err := repo.Create(product); err != nil {
		t.Fatalf("create product failed: %v", err)
	}
	return product
}

func createManualSKU(t *testing.T, db *gorm.DB, productID uint, code string, total int, locked int, sold int, isActive bool) *productdomain.ProductSKU {
	t.Helper()
	sku := &productdomain.ProductSKU{
		ProductID:         productID,
		SKUCode:           code,
		PriceAmount:       money.FromDecimal(decimal.NewFromInt(100)),
		ManualStockTotal:  total,
		ManualStockLocked: locked,
		ManualStockSold:   sold,
		IsActive:          true,
		SortOrder:         0,
	}
	if err := db.Create(sku).Error; err != nil {
		t.Fatalf("create sku failed: %v", err)
	}
	if !isActive {
		sku.IsActive = false
		if err := db.Save(sku).Error; err != nil {
			t.Fatalf("update inactive sku failed: %v", err)
		}
	}
	return sku
}

func createAutoProduct(t *testing.T, repo *ProductStore, slug string) *productdomain.Product {
	t.Helper()
	product := &productdomain.Product{
		CategoryID:      1,
		Slug:            slug,
		TitleJSON:       jsonmap.JSON{"zh-CN": "自动发货商品"},
		PriceAmount:     money.FromDecimal(decimal.NewFromInt(100)),
		PurchaseType:    constants.ProductPurchaseMember,
		FulfillmentType: constants.FulfillmentTypeAuto,
		IsActive:        true,
	}
	if err := repo.Create(product); err != nil {
		t.Fatalf("create auto product failed: %v", err)
	}
	return product
}

func createAvailableCardSecrets(t *testing.T, db *gorm.DB, productID uint, count int) {
	t.Helper()
	for i := 0; i < count; i++ {
		secret := &cardsecretdomain.Secret{
			ProductID: productID,
			SKUID:     0,
			Secret:    fmt.Sprintf("AUTO-SECRET-%d-%d", productID, i),
			Status:    cardsecretdomain.StatusAvailable,
		}
		if err := db.Create(secret).Error; err != nil {
			t.Fatalf("create card secret failed: %v", err)
		}
	}
}

func TestManualStockReserveReleaseConsumeLifecycle(t *testing.T) {
	repo, db := setupProductStoreTest(t)
	product := createManualProduct(t, repo, "manual-stock-lifecycle", 10, 0, 0)

	affected, err := repo.ReserveManualStock(product.ID, 3)
	if err != nil {
		t.Fatalf("reserve stock failed: %v", err)
	}
	if affected != 1 {
		t.Fatalf("reserve affected want 1 got %d", affected)
	}

	affected, err = repo.ConsumeManualStock(product.ID, 2)
	if err != nil {
		t.Fatalf("consume stock failed: %v", err)
	}
	if affected != 1 {
		t.Fatalf("consume affected want 1 got %d", affected)
	}

	affected, err = repo.ReleaseManualStock(product.ID, 1)
	if err != nil {
		t.Fatalf("release stock failed: %v", err)
	}
	if affected != 1 {
		t.Fatalf("release affected want 1 got %d", affected)
	}

	var got productdomain.Product
	if err := db.First(&got, product.ID).Error; err != nil {
		t.Fatalf("reload product failed: %v", err)
	}
	if got.ManualStockTotal != 8 {
		t.Fatalf("total want 8 got %d", got.ManualStockTotal)
	}
	if got.ManualStockLocked != 0 {
		t.Fatalf("locked want 0 got %d", got.ManualStockLocked)
	}
	if got.ManualStockSold != 2 {
		t.Fatalf("sold want 2 got %d", got.ManualStockSold)
	}

	affected, err = repo.ReserveManualStock(product.ID, 9)
	if err != nil {
		t.Fatalf("reserve over available failed: %v", err)
	}
	if affected != 0 {
		t.Fatalf("reserve over available affected want 0 got %d", affected)
	}

	affected, err = repo.ReserveManualStock(product.ID, 8)
	if err != nil {
		t.Fatalf("reserve exact available failed: %v", err)
	}
	if affected != 1 {
		t.Fatalf("reserve exact available affected want 1 got %d", affected)
	}
}

func TestManualStockConsumeWithLegacyUnreservedOrder(t *testing.T) {
	repo, db := setupProductStoreTest(t)
	product := createManualProduct(t, repo, "manual-stock-legacy", 5, 0, 1)

	affected, err := repo.ConsumeManualStock(product.ID, 2)
	if err != nil {
		t.Fatalf("consume stock failed: %v", err)
	}
	if affected != 1 {
		t.Fatalf("consume affected want 1 got %d", affected)
	}

	var got productdomain.Product
	if err := db.First(&got, product.ID).Error; err != nil {
		t.Fatalf("reload product failed: %v", err)
	}
	if got.ManualStockTotal != 3 {
		t.Fatalf("total want 3 got %d", got.ManualStockTotal)
	}
	if got.ManualStockLocked != 0 {
		t.Fatalf("locked want 0 got %d", got.ManualStockLocked)
	}
	if got.ManualStockSold != 3 {
		t.Fatalf("sold want 3 got %d", got.ManualStockSold)
	}
}

func TestManualStockUnlimitedDoesNotReserve(t *testing.T) {
	repo, _ := setupProductStoreTest(t)
	product := createManualProduct(t, repo, "manual-stock-unlimited", constants.ManualStockUnlimited, 0, 0)

	affected, err := repo.ReserveManualStock(product.ID, 1)
	if err != nil {
		t.Fatalf("reserve unlimited stock failed: %v", err)
	}
	if affected != 0 {
		t.Fatalf("reserve unlimited affected want 0 got %d", affected)
	}

	affected, err = repo.ConsumeManualStock(product.ID, 1)
	if err != nil {
		t.Fatalf("consume unlimited stock failed: %v", err)
	}
	if affected != 0 {
		t.Fatalf("consume unlimited affected want 0 got %d", affected)
	}
}

func TestProductStoreSoftDeleteHidesProductAndRejectsStockMutations(t *testing.T) {
	repo, db := setupProductStoreTest(t)
	product := createManualProduct(t, repo, "soft-deleted-product", 10, 1, 0)

	if err := repo.Delete(strconv.FormatUint(uint64(product.ID), 10)); err != nil {
		t.Fatalf("soft delete product failed: %v", err)
	}

	var persisted productdomain.Product
	if err := db.Where("id = ?", product.ID).First(&persisted).Error; err != nil {
		t.Fatalf("load persisted soft-deleted product failed: %v", err)
	}
	if persisted.DeletedAt == nil {
		t.Fatal("expected deleted_at to be persisted")
	}

	byID, err := repo.GetByID(strconv.FormatUint(uint64(product.ID), 10))
	if err != nil || byID != nil {
		t.Fatalf("soft-deleted product must be hidden by id, product=%#v err=%v", byID, err)
	}
	adminByID, err := repo.GetAdminByID(strconv.FormatUint(uint64(product.ID), 10))
	if err != nil || adminByID != nil {
		t.Fatalf("soft-deleted product must be hidden from admin lookup, product=%#v err=%v", adminByID, err)
	}
	bySlug, err := repo.GetBySlug(product.Slug, false)
	if err != nil || bySlug != nil {
		t.Fatalf("soft-deleted product must be hidden by slug, product=%#v err=%v", bySlug, err)
	}
	rows, total, err := repo.List(productcontract.ListFilter{})
	if err != nil {
		t.Fatalf("list products failed: %v", err)
	}
	if total != 0 || len(rows) != 0 {
		t.Fatalf("soft-deleted product must be absent from list, total=%d rows=%#v", total, rows)
	}
	// 唯一索引仍约束已删除商品，slug 查重必须把它算进去
	count, err := repo.CountBySlug(product.Slug, nil)
	if err != nil || count != 1 {
		t.Fatalf("soft-deleted product must still occupy its slug, count=%d err=%v", count, err)
	}

	for operation, mutate := range map[string]func() (int64, error){
		"reserve": func() (int64, error) { return repo.ReserveManualStock(product.ID, 1) },
		"release": func() (int64, error) { return repo.ReleaseManualStock(product.ID, 1) },
		"consume": func() (int64, error) { return repo.ConsumeManualStock(product.ID, 1) },
	} {
		affected, err := mutate()
		if err != nil || affected != 0 {
			t.Fatalf("%s must not mutate soft-deleted product, affected=%d err=%v", operation, affected, err)
		}
	}
}

func TestProductStorePreloadsOnlyVisibleSKUs(t *testing.T) {
	repo, db := setupProductStoreTest(t)
	product := createManualProduct(t, repo, "visible-skus-only", 10, 0, 0)
	visible := createManualSKU(t, db, product.ID, "VISIBLE", 1, 0, 0, true)
	deleted := createManualSKU(t, db, product.ID, "DELETED", 1, 0, 0, true)
	deletedAt := time.Now()
	if err := db.Model(&productdomain.ProductSKU{}).Where("id = ?", deleted.ID).Update("deleted_at", deletedAt).Error; err != nil {
		t.Fatalf("soft delete sku fixture failed: %v", err)
	}

	got, err := repo.GetAdminByID(strconv.FormatUint(uint64(product.ID), 10))
	if err != nil {
		t.Fatalf("get product with skus failed: %v", err)
	}
	if got == nil || len(got.SKUs) != 1 || got.SKUs[0].ID != visible.ID {
		t.Fatalf("expected only visible sku %d, got %#v", visible.ID, got)
	}
}

func TestListManualStockStatusUsesActiveSKURemaining(t *testing.T) {
	repo, db := setupProductStoreTest(t)

	lowBySKU := createManualProduct(t, repo, "low-by-sku", 1, 0, 0)
	createManualSKU(t, db, lowBySKU.ID, "LOW", 0, 0, 1, true)

	normalBySKU := createManualProduct(t, repo, "normal-by-sku", 0, 0, 0)
	createManualSKU(t, db, normalBySKU.ID, "NORMAL", 2, 0, 0, true)

	unlimitedBySKU := createManualProduct(t, repo, "unlimited-by-sku", 0, 0, 0)
	createManualSKU(t, db, unlimitedBySKU.ID, "UNLIMITED", constants.ManualStockUnlimited, 0, 0, true)

	lowByFallback := createManualProduct(t, repo, "low-by-fallback", 0, 0, 0)
	createManualSKU(t, db, lowByFallback.ID, "INACTIVE-LOW", 5, 0, 0, false)

	normalByFallback := createManualProduct(t, repo, "normal-by-fallback", 3, 0, 0)
	createManualSKU(t, db, normalByFallback.ID, "INACTIVE-NORMAL", 0, 0, 0, false)

	unlimitedByFallback := createManualProduct(t, repo, "unlimited-by-fallback", constants.ManualStockUnlimited, 0, 0)
	createManualSKU(t, db, unlimitedByFallback.ID, "INACTIVE-UNLIMITED", 0, 0, 0, false)

	checkSlugs := func(status string, expected map[string]bool) {
		products, _, err := repo.List(productcontract.ListFilter{
			Page:              1,
			PageSize:          100,
			StockStatus:       status,
			LowStockThreshold: 5,
		})
		if err != nil {
			t.Fatalf("list products by status=%s failed: %v", status, err)
		}
		got := make(map[string]bool, len(products))
		for _, item := range products {
			got[item.Slug] = true
		}
		for slug, want := range expected {
			if got[slug] != want {
				t.Fatalf("status=%s expect slug=%s present=%v got=%v", status, slug, want, got[slug])
			}
		}
	}

	checkSlugs("low", map[string]bool{
		lowBySKU.Slug:            true,
		lowByFallback.Slug:       true,
		normalBySKU.Slug:         false,
		normalByFallback.Slug:    false,
		unlimitedBySKU.Slug:      false,
		unlimitedByFallback.Slug: false,
	})

	checkSlugs("normal", map[string]bool{
		normalBySKU.Slug:         true,
		normalByFallback.Slug:    true,
		lowBySKU.Slug:            false,
		lowByFallback.Slug:       false,
		unlimitedBySKU.Slug:      false,
		unlimitedByFallback.Slug: false,
	})

	checkSlugs("unlimited", map[string]bool{
		unlimitedBySKU.Slug:      true,
		unlimitedByFallback.Slug: true,
		normalBySKU.Slug:         false,
		normalByFallback.Slug:    false,
		lowBySKU.Slug:            false,
		lowByFallback.Slug:       false,
	})
}

func TestListStockStatusAutoUsesLowStockThreshold(t *testing.T) {
	repo, db := setupProductStoreTest(t)

	createAutoProduct(t, repo, "auto-low-0")
	low3 := createAutoProduct(t, repo, "auto-low-3")
	normal6 := createAutoProduct(t, repo, "auto-normal-6")

	createAvailableCardSecrets(t, db, low3.ID, 3)
	createAvailableCardSecrets(t, db, normal6.ID, 6)

	checkSlugs := func(status string, expected map[string]bool) {
		products, _, err := repo.List(productcontract.ListFilter{
			Page:              1,
			PageSize:          100,
			StockStatus:       status,
			LowStockThreshold: 5,
		})
		if err != nil {
			t.Fatalf("list products by status=%s failed: %v", status, err)
		}

		got := make(map[string]bool, len(products))
		for _, item := range products {
			got[item.Slug] = true
		}

		for slug, want := range expected {
			if got[slug] != want {
				t.Fatalf("status=%s expect slug=%s present=%v got=%v", status, slug, want, got[slug])
			}
		}
	}

	checkSlugs("low", map[string]bool{
		"auto-low-0":    true,
		"auto-low-3":    true,
		"auto-normal-6": false,
	})

	checkSlugs("normal", map[string]bool{
		"auto-low-0":    false,
		"auto-low-3":    false,
		"auto-normal-6": true,
	})
}

func TestProductRepositoryListSortOrderDescending(t *testing.T) {
	repo, _ := setupProductStoreTest(t)

	high := &productdomain.Product{
		CategoryID:  1,
		Slug:        "high-sort-product",
		TitleJSON:   jsonmap.JSON{"zh-CN": "high"},
		PriceAmount: money.FromDecimal(decimal.NewFromInt(100)),
		IsActive:    true,
		SortOrder:   100,
	}
	low := &productdomain.Product{
		CategoryID:  1,
		Slug:        "low-sort-product",
		TitleJSON:   jsonmap.JSON{"zh-CN": "low"},
		PriceAmount: money.FromDecimal(decimal.NewFromInt(100)),
		IsActive:    true,
		SortOrder:   1,
	}
	if err := repo.Create(high); err != nil {
		t.Fatalf("create high sort product failed: %v", err)
	}
	if err := repo.Create(low); err != nil {
		t.Fatalf("create low sort product failed: %v", err)
	}

	rows, total, err := repo.List(productcontract.ListFilter{
		Page:       1,
		PageSize:   20,
		OnlyActive: true,
	})
	if err != nil {
		t.Fatalf("list products failed: %v", err)
	}
	if total != 2 {
		t.Fatalf("expected total=2, got %d", total)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 products, got %d", len(rows))
	}
	if rows[0].Slug != "high-sort-product" || rows[1].Slug != "low-sort-product" {
		t.Fatalf("expected high sort_order first, got %s then %s", rows[0].Slug, rows[1].Slug)
	}
}

func TestProductRepositoryListSupportsNumericIDSearch(t *testing.T) {
	repo, _ := setupProductStoreTest(t)

	target := &productdomain.Product{
		CategoryID:      1,
		Slug:            "numeric-id-search-target",
		TitleJSON:       jsonmap.JSON{"zh-CN": "数字搜索目标"},
		PriceAmount:     money.FromDecimal(decimal.NewFromInt(100)),
		PurchaseType:    constants.ProductPurchaseMember,
		FulfillmentType: constants.FulfillmentTypeAuto,
		IsActive:        true,
	}
	if err := repo.Create(target); err != nil {
		t.Fatalf("create target product failed: %v", err)
	}

	other := &productdomain.Product{
		CategoryID:      1,
		Slug:            "numeric-id-search-other",
		TitleJSON:       jsonmap.JSON{"zh-CN": "另一个商品"},
		PriceAmount:     money.FromDecimal(decimal.NewFromInt(100)),
		PurchaseType:    constants.ProductPurchaseMember,
		FulfillmentType: constants.FulfillmentTypeAuto,
		IsActive:        true,
	}
	if err := repo.Create(other); err != nil {
		t.Fatalf("create other product failed: %v", err)
	}

	rows, total, err := repo.List(productcontract.ListFilter{
		Page:       1,
		PageSize:   20,
		Search:     strconv.FormatUint(uint64(target.ID), 10),
		OnlyActive: true,
	})
	if err != nil {
		t.Fatalf("search by numeric product id failed: %v", err)
	}
	if total == 0 || len(rows) == 0 {
		t.Fatalf("search by numeric product id should return target product")
	}
	if rows[0].ID != target.ID {
		found := false
		for _, row := range rows {
			if row.ID == target.ID {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("search result missing target product id=%d rows=%+v", target.ID, rows)
		}
	}
}

func TestProductRepositoryListFiltersWholesalePrices(t *testing.T) {
	repo, _ := setupProductStoreTest(t)

	withWholesale := &productdomain.Product{
		CategoryID:      1,
		Slug:            "with-wholesale",
		TitleJSON:       jsonmap.JSON{"zh-CN": "有批发价"},
		PriceAmount:     money.FromDecimal(decimal.NewFromInt(100)),
		WholesalePrices: productdomain.WholesalePriceTiers{{MinQuantity: 5, UnitPrice: money.FromDecimal(decimal.NewFromInt(80))}},
		PurchaseType:    constants.ProductPurchaseMember,
		FulfillmentType: constants.FulfillmentTypeAuto,
		IsActive:        true,
	}
	if err := repo.Create(withWholesale); err != nil {
		t.Fatalf("create product with wholesale failed: %v", err)
	}

	withoutWholesale := &productdomain.Product{
		CategoryID:      1,
		Slug:            "without-wholesale",
		TitleJSON:       jsonmap.JSON{"zh-CN": "无批发价"},
		PriceAmount:     money.FromDecimal(decimal.NewFromInt(100)),
		PurchaseType:    constants.ProductPurchaseMember,
		FulfillmentType: constants.FulfillmentTypeAuto,
		IsActive:        true,
	}
	if err := repo.Create(withoutWholesale); err != nil {
		t.Fatalf("create product without wholesale failed: %v", err)
	}

	enabled := true
	rows, _, err := repo.List(productcontract.ListFilter{Page: 1, PageSize: 20, HasWholesalePrices: &enabled})
	if err != nil {
		t.Fatalf("list products with wholesale failed: %v", err)
	}
	if len(rows) != 1 || rows[0].Slug != withWholesale.Slug {
		t.Fatalf("expected only product with wholesale, got %+v", rows)
	}

	disabled := false
	rows, _, err = repo.List(productcontract.ListFilter{Page: 1, PageSize: 20, HasWholesalePrices: &disabled})
	if err != nil {
		t.Fatalf("list products without wholesale failed: %v", err)
	}
	got := make(map[string]bool, len(rows))
	for _, row := range rows {
		got[row.Slug] = true
	}
	if got[withWholesale.Slug] {
		t.Fatalf("product with wholesale should not be returned: %+v", rows)
	}
	if !got[withoutWholesale.Slug] {
		t.Fatalf("product without wholesale missing: %+v", rows)
	}
}

func createActiveStateProduct(t *testing.T, repo *ProductStore, slug string, title string, isActive bool, wholesale bool) *productdomain.Product {
	t.Helper()
	product := &productdomain.Product{
		CategoryID:       1,
		Slug:             slug,
		TitleJSON:        jsonmap.JSON{"zh-CN": title},
		PriceAmount:      money.FromDecimal(decimal.NewFromInt(100)),
		PurchaseType:     constants.ProductPurchaseMember,
		FulfillmentType:  constants.FulfillmentTypeManual,
		ManualStockTotal: 10,
		IsActive:         isActive,
	}
	if wholesale {
		product.WholesalePrices = productdomain.WholesalePriceTiers{{MinQuantity: 5, UnitPrice: money.FromDecimal(decimal.NewFromInt(80))}}
	}
	if err := repo.Create(product); err != nil {
		t.Fatalf("create product %s failed: %v", slug, err)
	}
	return product
}

func listSlugs(t *testing.T, repo *ProductStore, filter productcontract.ListFilter) map[string]bool {
	t.Helper()
	if filter.Page == 0 {
		filter.Page = 1
	}
	if filter.PageSize == 0 {
		filter.PageSize = 50
	}
	rows, _, err := repo.List(filter)
	if err != nil {
		t.Fatalf("list products failed: %v", err)
	}
	got := make(map[string]bool, len(rows))
	for _, row := range rows {
		got[row.Slug] = true
	}
	return got
}

// 上架状态筛选是三态的：nil 不限、true 仅已上架、false 仅已下架。
func TestProductRepositoryListFiltersActiveState(t *testing.T) {
	repo, _ := setupProductStoreTest(t)

	active := createActiveStateProduct(t, repo, "state-active", "上架商品", true, false)
	inactive := createActiveStateProduct(t, repo, "state-inactive", "下架商品", false, false)

	onlyActive := true
	got := listSlugs(t, repo, productcontract.ListFilter{IsActive: &onlyActive})
	if !got[active.Slug] || got[inactive.Slug] {
		t.Fatalf("IsActive=true should return only the active product, got %+v", got)
	}

	onlyInactive := false
	got = listSlugs(t, repo, productcontract.ListFilter{IsActive: &onlyInactive})
	if !got[inactive.Slug] || got[active.Slug] {
		t.Fatalf("IsActive=false should return only the inactive product, got %+v", got)
	}

	got = listSlugs(t, repo, productcontract.ListFilter{})
	if !got[active.Slug] || !got[inactive.Slug] {
		t.Fatalf("IsActive=nil should return both products, got %+v", got)
	}
}

// 上架状态必须与搜索、批发价、库存状态等条件按 AND 组合，不能互相覆盖。
func TestProductRepositoryListCombinesActiveStateWithOtherFilters(t *testing.T) {
	repo, _ := setupProductStoreTest(t)

	activeHit := createActiveStateProduct(t, repo, "combo-active-hit", "组合命中商品", true, true)
	inactiveHit := createActiveStateProduct(t, repo, "combo-inactive-hit", "组合命中商品", false, true)
	inactiveNoWholesale := createActiveStateProduct(t, repo, "combo-inactive-nowholesale", "组合命中商品", false, false)
	unrelated := createActiveStateProduct(t, repo, "other-active", "无关商品", true, true)

	onlyInactive := false
	withWholesale := true

	// 下架 + 有批发价：只剩 inactiveHit
	got := listSlugs(t, repo, productcontract.ListFilter{IsActive: &onlyInactive, HasWholesalePrices: &withWholesale})
	if !got[inactiveHit.Slug] || got[inactiveNoWholesale.Slug] || got[activeHit.Slug] || got[unrelated.Slug] {
		t.Fatalf("inactive+wholesale combination mismatch: %+v", got)
	}

	// 下架 + 搜索：命中两个下架商品，且排除已上架的 activeHit
	got = listSlugs(t, repo, productcontract.ListFilter{IsActive: &onlyInactive, Search: "组合命中"})
	if !got[inactiveHit.Slug] || !got[inactiveNoWholesale.Slug] || got[activeHit.Slug] || got[unrelated.Slug] {
		t.Fatalf("inactive+search combination mismatch: %+v", got)
	}

	// 已上架 + 搜索：只剩 activeHit
	onlyActive := true
	got = listSlugs(t, repo, productcontract.ListFilter{IsActive: &onlyActive, Search: "组合命中"})
	if !got[activeHit.Slug] || len(got) != 1 {
		t.Fatalf("active+search combination mismatch: %+v", got)
	}

	// 下架 + 库存正常：manual 商品剩余 10 > 0，两个下架商品都命中；再叠加批发价收窄到 1 个
	got = listSlugs(t, repo, productcontract.ListFilter{
		IsActive:           &onlyInactive,
		StockStatus:        "normal",
		LowStockThreshold:  5,
		HasWholesalePrices: &withWholesale,
	})
	if !got[inactiveHit.Slug] || len(got) != 1 {
		t.Fatalf("inactive+stock+wholesale combination mismatch: %+v", got)
	}

	// 搜索无命中时，即使上架状态匹配也必须返回空集
	got = listSlugs(t, repo, productcontract.ListFilter{IsActive: &onlyInactive, Search: "不存在的关键词"})
	if len(got) != 0 {
		t.Fatalf("non-matching search should return nothing, got %+v", got)
	}
}

// OnlyActive 是公开侧强制的「必须上架」，不应被 IsActive=false 反向覆盖成空集。
func TestProductRepositoryListOnlyActiveTakesPrecedenceOverIsActive(t *testing.T) {
	repo, _ := setupProductStoreTest(t)

	active := createActiveStateProduct(t, repo, "precedence-active", "上架商品", true, false)
	createActiveStateProduct(t, repo, "precedence-inactive", "下架商品", false, false)

	onlyInactive := false
	got := listSlugs(t, repo, productcontract.ListFilter{OnlyActive: true, IsActive: &onlyInactive})
	if !got[active.Slug] || len(got) != 1 {
		t.Fatalf("OnlyActive should win over IsActive, got %+v", got)
	}
}

// 增量同步的 updated_after 必须能看到 SKU 库存与卡密变化，它们不会改动商品行本身。
func TestProductRepositoryListUpdatedAfterIncludesStockChanges(t *testing.T) {
	repo, db := setupProductStoreTest(t)
	// 生产环境时间戳由 GORM 按 UTC 写入，这里同样用 UTC，避免本地时区行的比较错位。
	old := time.Now().UTC().Add(-2 * time.Hour)
	mk := func(slug string) *productdomain.Product {
		p := createManualProduct(t, repo, slug, 10, 0, 0)
		sku := productdomain.ProductSKU{ProductID: p.ID, SKUCode: "DEFAULT", PriceAmount: money.FromDecimal(decimal.NewFromInt(1)), ManualStockTotal: 10, IsActive: true}
		if err := db.Create(&sku).Error; err != nil {
			t.Fatalf("create sku failed: %v", err)
		}
		db.Model(&productdomain.Product{}).Where("id = ?", p.ID).UpdateColumn("updated_at", old)
		db.Model(&productdomain.ProductSKU{}).Where("product_id = ?", p.ID).UpdateColumn("updated_at", old)
		return p
	}
	skuChanged := mk("updated-after-sku")
	cardChanged := mk("updated-after-card")
	untouched := mk("updated-after-untouched")

	var sku productdomain.ProductSKU
	db.Where("product_id = ?", skuChanged.ID).First(&sku)
	if _, err := NewSKUStore(db).ReserveManualStock(sku.ID, 1); err != nil {
		t.Fatalf("reserve sku stock failed: %v", err)
	}
	secret := cardsecretdomain.Secret{ProductID: cardChanged.ID, SKUID: 1, Secret: "S", Status: cardsecretdomain.StatusAvailable}
	if err := db.Create(&secret).Error; err != nil {
		t.Fatalf("create card secret failed: %v", err)
	}

	after := time.Now().Add(-time.Hour)
	rows, _, err := repo.List(productcontract.ListFilter{Page: 1, PageSize: 20, UpdatedAfter: &after})
	if err != nil {
		t.Fatalf("list failed: %v", err)
	}
	got := map[uint]bool{}
	for _, row := range rows {
		got[row.ID] = true
	}
	if !got[skuChanged.ID] || !got[cardChanged.ID] || got[untouched.ID] {
		t.Fatalf("unexpected incremental rows: sku=%v card=%v untouched=%v", got[skuChanged.ID], got[cardChanged.ID], got[untouched.ID])
	}
}

func TestListForStorefrontSortsByWeightDisplayPriceAndCreationTime(t *testing.T) {
	repo, db := setupProductStoreTest(t)
	created := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	newer := created.Add(time.Hour)
	amount := func(value string) money.Amount {
		return money.FromDecimal(decimal.RequireFromString(value))
	}
	sku := func(code, price string, weight int, active bool, deleted *time.Time) productdomain.ProductSKU {
		return productdomain.ProductSKU{SKUCode: code, PriceAmount: amount(price), SortOrder: weight, IsActive: active, DeletedAt: deleted}
	}
	fixtures := []struct {
		slug    string
		price   string
		weight  int
		created time.Time
		skus    []productdomain.ProductSKU
	}{
		{"multi", "1", 10, created, []productdomain.ProductSKU{sku("first", "89.90", 100, true, nil), sku("minimum", "1", 10, true, nil)}},
		{"hundred", "100", 10, created, nil},
		{"decimal", "9.99", 10, created, nil},
		{"cheap", "2", 10, created, nil},
		{"pinned", "500", 20, created, nil},
		{"older-ten", "10", 10, created, nil},
		{"newer-ten", "10", 10, newer, nil},
		{"tied-ten", "10", 10, newer, nil},
		{"sku-tie", "10", 10, created, []productdomain.ProductSKU{sku("first", "20", 10, true, nil), sku("second", "10", 10, true, nil)}},
		{"fallback", "15", 10, created, []productdomain.ProductSKU{sku("inactive", "0.50", 100, false, nil), sku("deleted", "0.25", 200, true, &created)}},
		{"low-weight", "1", 0, newer, nil},
		{"visible-sku", "1", 10, created, []productdomain.ProductSKU{sku("inactive", "0.50", 100, false, nil), sku("deleted", "0.25", 200, true, &created), sku("visible", "25", 10, true, nil)}},
	}
	for _, fixture := range fixtures {
		product := productdomain.Product{
			CategoryID: 1, Slug: fixture.slug, TitleJSON: jsonmap.JSON{"zh-CN": fixture.slug},
			PriceAmount: amount(fixture.price), SortOrder: fixture.weight, CreatedAt: fixture.created,
			IsActive: true, SKUs: fixture.skus,
		}
		if err := db.Create(&product).Error; err != nil {
			t.Fatalf("seed product %s: %v", fixture.slug, err)
		}
	}

	// SKU 的 GORM 默认值为 true，显式落库停用状态。
	if err := db.Model(&productdomain.ProductSKU{}).Where("sku_code = ?", "inactive").Update("is_active", false).Error; err != nil {
		t.Fatalf("disable fixture SKUs: %v", err)
	}

	want := []string{"pinned", "cheap", "decimal", "tied-ten", "newer-ten", "older-ten", "fallback", "sku-tie", "visible-sku", "multi", "hundred", "low-weight"}
	for _, pageSize := range []int{3, 50} {
		var got []string
		for page := 1; ; page++ {
			rows, total, err := repo.ListForStorefront(productcontract.ListFilter{OnlyActive: true, WithCategory: true, Page: page, PageSize: pageSize})
			if err != nil {
				t.Fatalf("page size %d page %d: %v", pageSize, page, err)
			}
			if total != int64(len(want)) {
				t.Fatalf("total want %d got %d", len(want), total)
			}
			for _, row := range rows {
				got = append(got, row.Slug)
			}
			if len(rows) == 0 {
				break
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("page size %d: order want %v got %v", pageSize, want, got)
		}
	}
}

func TestListRetainsCreationTimeOrderWithoutStorefrontPriceSorting(t *testing.T) {
	repo, db := setupProductStoreTest(t)
	created := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	for i, price := range []int64{2, 100} {
		product := productdomain.Product{
			CategoryID: 1, Slug: fmt.Sprintf("legacy-%d", i), TitleJSON: jsonmap.JSON{"zh-CN": "legacy"},
			PriceAmount: money.FromDecimal(decimal.NewFromInt(price)), CreatedAt: created.Add(time.Duration(i) * time.Hour), IsActive: true,
		}
		if err := db.Create(&product).Error; err != nil {
			t.Fatalf("seed legacy product: %v", err)
		}
	}
	rows, total, err := repo.List(productcontract.ListFilter{OnlyActive: true, Page: 1, PageSize: 20})
	if err != nil || total != 2 || len(rows) != 2 {
		t.Fatalf("legacy list: total=%d rows=%d err=%v", total, len(rows), err)
	}
	if rows[0].Slug != "legacy-1" || rows[1].Slug != "legacy-0" {
		t.Fatalf("legacy list must keep newest first, got %s, %s", rows[0].Slug, rows[1].Slug)
	}
}

func TestListForResellerStorefrontSortsBeforePagination(t *testing.T) {
	repo, db := setupProductStoreTest(t)
	created := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	newer := created.Add(time.Hour)
	amount := func(value string) money.Amount { return money.FromDecimal(decimal.RequireFromString(value)) }
	sku := func(code, price string, weight int, deleted *time.Time) productdomain.ProductSKU {
		return productdomain.ProductSKU{SKUCode: code, PriceAmount: amount(price), SortOrder: weight, IsActive: true, DeletedAt: deleted}
	}
	fixtures := []struct {
		slug    string
		price   string
		weight  int
		created time.Time
		skus    []productdomain.ProductSKU
	}{
		{"multi", "1", 10, created, []productdomain.ProductSKU{sku("first", "89.90", 100, nil), sku("minimum", "1", 10, nil)}},
		{"hundred", "100", 10, created, nil},
		{"decimal", "9.99", 10, created, nil},
		{"cheap", "2", 10, created, nil},
		{"pinned", "500", 20, created, nil},
		{"older-ten", "10", 10, created, nil},
		{"newer-ten", "10", 10, newer, nil},
		{"tied-ten", "10", 10, newer, nil},
		{"sku-tie", "1", 10, created, []productdomain.ProductSKU{sku("first-tied", "20", 10, nil), sku("second-tied", "1", 10, nil)}},
		{"fallback", "15", 10, created, []productdomain.ProductSKU{sku("disabled", "0.50", 100, nil), sku("deleted", "0.25", 200, &created)}},
		{"low-weight", "1", 0, newer, nil},
		{"visible-sku", "1", 10, created, []productdomain.ProductSKU{sku("disabled", "0.50", 100, nil), sku("deleted", "0.25", 200, &created), sku("visible", "25", 10, nil)}},
		{"hidden", "0.01", 30, newer, nil},
	}
	var hiddenID uint
	for _, fixture := range fixtures {
		product := productdomain.Product{
			CategoryID: 1, Slug: fixture.slug, TitleJSON: jsonmap.JSON{"zh-CN": fixture.slug},
			PriceAmount: amount(fixture.price), SortOrder: fixture.weight, CreatedAt: fixture.created,
			IsActive: true, SKUs: fixture.skus,
		}
		if err := db.Create(&product).Error; err != nil {
			t.Fatal(err)
		}
		if fixture.slug == "hidden" {
			hiddenID = product.ID
		}
	}
	if err := db.Model(&productdomain.ProductSKU{}).Where("sku_code = ?", "disabled").Update("is_active", false).Error; err != nil {
		t.Fatal(err)
	}
	want := []string{"pinned", "cheap", "decimal", "tied-ten", "newer-ten", "older-ten", "fallback", "sku-tie", "visible-sku", "multi", "hundred", "low-weight"}
	for _, pageSize := range []int{3, 20} {
		var got []string
		for page := 1; page <= (len(want)+pageSize-1)/pageSize+1; page++ {
			rows, total, err := repo.ListForResellerStorefront(productcontract.ListFilter{
				OnlyActive: true, WithCategory: true, CategoryID: "1", ExcludeProductIDs: []uint{hiddenID}, Page: page, PageSize: pageSize,
			})
			if err != nil || total != int64(len(want)) {
				t.Fatalf("page=%d size=%d total=%d err=%v", page, pageSize, total, err)
			}
			for _, row := range rows {
				got = append(got, row.Slug)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("page size %d: want %v, got %v", pageSize, want, got)
		}
	}
	rows, total, err := repo.ListForResellerStorefront(productcontract.ListFilter{OnlyActive: true, Search: "minimum", Page: 1, PageSize: 3})
	if err != nil || total != 1 || len(rows) != 1 || rows[0].Slug != "multi" {
		t.Fatalf("SKU search: total=%d rows=%+v err=%v", total, rows, err)
	}
}

// 下游游标可能带本地时区偏移（如 +08:00），而本库时间戳按 UTC 写入。
// SQLite 按文本比较时间，游标必须先归一到 UTC，否则同一时刻的变化会被判成"更旧"而漏掉。
func TestProductRepositoryListUpdatedAfterNormalizesCursorTimezone(t *testing.T) {
	repo, db := setupProductStoreTest(t)
	product := createManualProduct(t, repo, "updated-after-cursor-tz", 10, 0, 0)

	updatedAt := time.Now().UTC().Truncate(time.Second)
	if err := db.Model(&productdomain.Product{}).Where("id = ?", product.ID).
		UpdateColumn("updated_at", updatedAt).Error; err != nil {
		t.Fatalf("set updated_at failed: %v", err)
	}

	// 模拟下游在 +08 时区记录、以 RFC3339 回传的游标：绝对时间比变化早 1 分钟。
	cursorStr := updatedAt.Add(-time.Minute).In(time.FixedZone("CST", 8*60*60)).Format(time.RFC3339)
	cursor, err := time.Parse(time.RFC3339, cursorStr)
	if err != nil {
		t.Fatalf("parse cursor failed: %v", err)
	}

	rows, _, err := repo.List(productcontract.ListFilter{Page: 1, PageSize: 20, UpdatedAfter: &cursor})
	if err != nil {
		t.Fatalf("list failed: %v", err)
	}
	for _, row := range rows {
		if row.ID == product.ID {
			return
		}
	}
	t.Fatalf("product updated after a non-UTC cursor must be included, cursor=%q rows=%d", cursorStr, len(rows))
}

func TestProductUpdateCannotRevertConcurrentCover(t *testing.T) {
	repo, _ := setupProductStoreTest(t)
	item := createManualProduct(t, repo, "cover-edit", 10, 0, 0)
	id := fmt.Sprint(item.ID)
	stale, err := repo.GetByID(id)
	if err != nil {
		t.Fatal(err)
	}
	updated := *stale
	updated.Images = []string{"/uploads/new.png"}
	updated.IsActive = false
	updated.SortOrder = 0
	if err := repo.Update(&updated); err != nil {
		t.Fatal(err)
	}
	if err := repo.Update(stale); err != productcontract.ErrProductChanged {
		t.Fatalf("expected stale edit rejection, got %v", err)
	}
	got, err := repo.GetByID(id)
	if err != nil || len(got.Images) != 1 || got.Images[0] != "/uploads/new.png" || got.IsActive || got.SortOrder != 0 {
		t.Fatalf("concurrent edit lost: %+v %v", got, err)
	}
}
