//go:build integration
// +build integration

package integrationtest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	paymentdomain "github.com/dujiao-next/internal/modules/payment/domain"

	orderdomain "github.com/dujiao-next/internal/modules/order/domain"

	mappingdomain "github.com/dujiao-next/internal/modules/catalog/mapping/domain"
	productcontract "github.com/dujiao-next/internal/modules/catalog/product/contract"
	productdomain "github.com/dujiao-next/internal/modules/catalog/product/domain"
	siteconnectiondomain "github.com/dujiao-next/internal/modules/siteconnection/domain"

	categoryapp "github.com/dujiao-next/internal/modules/catalog/category/application"
	categorydomain "github.com/dujiao-next/internal/modules/catalog/category/domain"
	categorygormstore "github.com/dujiao-next/internal/modules/catalog/category/infrastructure/gormstore"
	productapp "github.com/dujiao-next/internal/modules/catalog/product/application"

	"github.com/dujiao-next/internal/constants"
	productgormstore "github.com/dujiao-next/internal/modules/catalog/product/store/gormstore"
	contentcontract "github.com/dujiao-next/internal/modules/content/contract"
	contentdomain "github.com/dujiao-next/internal/modules/content/domain"
	contentgormstore "github.com/dujiao-next/internal/modules/content/infrastructure/gormstore"
	dashboardgormstore "github.com/dujiao-next/internal/modules/dashboard/infrastructure/gormstore"
	"github.com/dujiao-next/internal/shared/jsonmap"
	"github.com/dujiao-next/internal/shared/money"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/shopspring/decimal"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestPostgresThirdLevelCategoriesAndParentPagination(t *testing.T) {
	db := setupPostgresIntegrationDB(t)
	categories := categorygormstore.NewCategoryStore(db)
	categoryService := categoryapp.NewService(categories)
	var parentID uint
	var chain []*categorydomain.Category
	for _, slug := range []string{"accounts", "facebook", "old-accounts"} {
		category, err := categoryService.Create(categoryapp.UpsertInput{ParentID: parentID, Slug: slug, NameJSON: map[string]interface{}{"zh-CN": slug}})
		if err != nil {
			t.Fatal(err)
		}
		chain = append(chain, category)
		parentID = category.ID
	}
	if _, err := categoryService.Create(categoryapp.UpsertInput{ParentID: parentID, Slug: "fourth", NameJSON: map[string]interface{}{"zh-CN": "第四级"}}); !errors.Is(err, categoryapp.ErrParentInvalid) {
		t.Fatalf("expected fourth category level rejected, got %v", err)
	}
	products := productgormstore.NewProductStore(db)
	for i, category := range chain {
		product := productdomain.Product{CategoryID: category.ID, Slug: category.Slug + "-product", TitleJSON: jsonmap.JSON{"zh-CN": category.Slug}, IsActive: true, SortOrder: i}
		if err := products.Create(&product); err != nil {
			t.Fatal(err)
		}
	}
	service := productapp.NewService(productapp.Options{Products: products, Categories: categories})
	for _, tc := range []struct {
		categoryID uint
		total      int64
		page       int
		slug       string
	}{
		{chain[0].ID, 3, 1, "old-accounts-product"},
		{chain[0].ID, 3, 2, "facebook-product"},
		{chain[1].ID, 2, 2, "facebook-product"},
		{chain[2].ID, 1, 1, "old-accounts-product"},
	} {
		rows, total, err := service.ListPublic(fmt.Sprint(tc.categoryID), "", tc.page, 1)
		if err != nil || total != tc.total || len(rows) != 1 || rows[0].Slug != tc.slug {
			t.Fatalf("category=%d page=%d: rows=%v total=%d err=%v", tc.categoryID, tc.page, rows, total, err)
		}
	}
}

// setupPostgresIntegrationDB 初始化 PostgreSQL 集成测试数据库。
func setupPostgresIntegrationDB(t *testing.T) *gorm.DB {
	t.Helper()

	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("skip postgres integration test: TEST_POSTGRES_DSN is empty")
	}

	// 每个测试都使用独立命名空间，不能清空本地商城正在使用的表。
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test PostgreSQL configuration")
	}
	admin := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = admin.Close() })
	schema := fmt.Sprintf("catalog_integration_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	cfg = cfg.Copy()
	cfg.RuntimeParams["search_path"] = schema
	pool := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = pool.Close() })
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: pool}), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}

	// product_skus 必须建表：商品搜索条件里含有对 product_skus 的 EXISTS 子查询
	if err := db.AutoMigrate(
		&categorydomain.Category{},
		&productdomain.Product{},
		&productdomain.ProductSKU{},
		&siteconnectiondomain.Connection{},
		&mappingdomain.Mapping{},
		&mappingdomain.SKUMapping{},
		&contentdomain.Post{},
		&contentdomain.PostProduct{},
		&contentdomain.Banner{},
		&orderdomain.Order{},
		&orderdomain.OrderItem{},
		&paymentdomain.Payment{},
	); err != nil {
		t.Fatalf("migrate postgres models failed: %v", err)
	}

	return db
}

func TestPostgresLocalizedJSONSearchRepositories(t *testing.T) {
	db := setupPostgresIntegrationDB(t)
	ctx := context.Background()

	category := &categorydomain.Category{
		Slug:     "pg-category",
		NameJSON: jsonmap.JSON{"zh-CN": "Postgres 分类"},
	}
	if err := db.Create(category).Error; err != nil {
		t.Fatalf("create category failed: %v", err)
	}

	productRepo := productgormstore.NewProductStore(db)
	product := &productdomain.Product{
		CategoryID:       category.ID,
		Slug:             "pg-product-rocket",
		TitleJSON:        jsonmap.JSON{"zh-CN": "火箭会员"},
		DescriptionJSON:  jsonmap.JSON{"en-US": "rocket booster package"},
		PriceAmount:      money.FromDecimal(decimal.NewFromInt(99)),
		PurchaseType:     constants.ProductPurchaseMember,
		FulfillmentType:  constants.FulfillmentTypeManual,
		ManualStockTotal: 10,
		IsActive:         true,
	}
	if err := productRepo.Create(product); err != nil {
		t.Fatalf("create product failed: %v", err)
	}

	productRows, productTotal, err := productRepo.List(productcontract.ListFilter{
		Page:   1,
		Search: "火箭",
	})
	if err != nil {
		t.Fatalf("product list search zh-CN failed: %v", err)
	}
	if productTotal != 1 || len(productRows) != 1 {
		t.Fatalf("product list search zh-CN want 1 got total=%d len=%d", productTotal, len(productRows))
	}

	productRows, productTotal, err = productRepo.List(productcontract.ListFilter{
		Page:   1,
		Search: "booster",
	})
	if err != nil {
		t.Fatalf("product list search en-US failed: %v", err)
	}
	if productTotal != 1 || len(productRows) != 1 {
		t.Fatalf("product list search en-US want 1 got total=%d len=%d", productTotal, len(productRows))
	}

	postStore := contentgormstore.NewPostStore(db)
	post := &contentdomain.Post{
		Slug:        "pg-post-release",
		Type:        "notice",
		TitleJSON:   jsonmap.JSON{"en-US": "Release Notes"},
		IsPublished: true,
	}
	if err := postStore.Create(ctx, post); err != nil {
		t.Fatalf("create post failed: %v", err)
	}

	postRows, postTotal, err := postStore.List(ctx, contentcontract.PostQuery{
		Page:   1,
		Search: "Release",
		Order:  contentcontract.PostOrderCreatedDesc,
	})
	if err != nil {
		t.Fatalf("post list search failed: %v", err)
	}
	if postTotal != 1 || len(postRows) != 1 {
		t.Fatalf("post list search want 1 got total=%d len=%d", postTotal, len(postRows))
	}

	bannerStore := contentgormstore.NewBannerStore(db)
	banner := &contentdomain.Banner{
		Name:      "pg-home-banner",
		Position:  "home",
		TitleJSON: jsonmap.JSON{"zh-CN": "春季大促"},
		Image:     "/banner.png",
		LinkType:  "none",
		IsActive:  true,
	}
	if err := bannerStore.Create(ctx, banner); err != nil {
		t.Fatalf("create banner failed: %v", err)
	}

	bannerRows, bannerTotal, err := bannerStore.List(ctx, contentcontract.BannerQuery{
		Page:   1,
		Search: "春季",
	})
	if err != nil {
		t.Fatalf("banner list search failed: %v", err)
	}
	if bannerTotal != 1 || len(bannerRows) != 1 {
		t.Fatalf("banner list search want 1 got total=%d len=%d", bannerTotal, len(bannerRows))
	}
}

func TestPostgresContentGormStoresPreserveQuerySemantics(t *testing.T) {
	db := setupPostgresIntegrationDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	older := now.Add(-2 * time.Hour)
	newer := now.Add(-time.Hour)

	posts := []contentdomain.Post{
		{Slug: "pg-content-older", Type: constants.PostTypeBlog, TitleJSON: jsonmap.JSON{"zh-CN": "模块化指南"}, IsPublished: true, PublishedAt: &older},
		{Slug: "pg-content-newer", Type: constants.PostTypeBlog, TitleJSON: jsonmap.JSON{"zh-CN": "模块化指南新版"}, IsPublished: true, PublishedAt: &newer},
		{Slug: "pg-content-draft", Type: constants.PostTypeBlog, TitleJSON: jsonmap.JSON{"zh-CN": "模块化指南草稿"}, IsPublished: false},
	}
	for index := range posts {
		if err := db.Create(&posts[index]).Error; err != nil {
			t.Fatalf("create postgres content post %q: %v", posts[index].Slug, err)
		}
	}

	postStore := contentgormstore.NewPostStore(db)
	modularPosts, modularTotal, err := postStore.List(ctx, contentcontract.PostQuery{
		Page:          1,
		PageSize:      20,
		Type:          constants.PostTypeBlog,
		Search:        "模块化",
		OnlyPublished: true,
		Order:         contentcontract.PostOrderPublishedDesc,
	})
	if err != nil {
		t.Fatalf("modular postgres post query: %v", err)
	}
	if modularTotal != 2 || len(modularPosts) != 2 {
		t.Fatalf("postgres post query should return two published rows, total=%d rows=%#v", modularTotal, modularPosts)
	}
	if modularPosts[0].Slug != "pg-content-newer" || modularPosts[1].Slug != "pg-content-older" {
		t.Fatalf("postgres post publication order mismatch: %#v", modularPosts)
	}

	rollbackPost := &contentdomain.Post{
		Slug:      "pg-content-rollback",
		Type:      constants.PostTypeBlog,
		TitleJSON: jsonmap.JSON{"zh-CN": "事务回滚"},
	}
	forcedRollback := errors.New("forced content transaction rollback")
	err = postStore.WithinPostWriteTransaction(ctx, func(posts contentcontract.PostStore, relations contentcontract.PostProductRelationStore) error {
		if createErr := posts.Create(ctx, rollbackPost); createErr != nil {
			return createErr
		}
		if relationErr := relations.SetRelatedProductIDs(ctx, rollbackPost.ID, []uint{42}); relationErr != nil {
			return relationErr
		}
		return forcedRollback
	})
	if !errors.Is(err, forcedRollback) {
		t.Fatalf("postgres content transaction should return callback error, got %v", err)
	}
	var rollbackPostCount int64
	if err := db.Model(&contentdomain.Post{}).Where("slug = ?", rollbackPost.Slug).Count(&rollbackPostCount).Error; err != nil {
		t.Fatalf("count rolled back postgres content post: %v", err)
	}
	if rollbackPostCount != 0 {
		t.Fatalf("postgres content transaction should roll back post, count=%d", rollbackPostCount)
	}

	banner := contentdomain.Banner{
		Name:      "pg-content-banner",
		Position:  constants.BannerPositionHomeHero,
		TitleJSON: jsonmap.JSON{"en-US": "Modular launch"},
		Image:     "/pg-content.png",
		LinkType:  constants.BannerLinkTypeNone,
		IsActive:  true,
	}
	if err := db.Create(&banner).Error; err != nil {
		t.Fatalf("create postgres content banner: %v", err)
	}
	bannerStore := contentgormstore.NewBannerStore(db)
	modularBanners, modularBannerTotal, err := bannerStore.List(ctx, contentcontract.BannerQuery{Page: 1, PageSize: 20, Search: "Modular"})
	if err != nil {
		t.Fatalf("modular postgres banner query: %v", err)
	}
	if modularBannerTotal != 1 || len(modularBanners) != 1 || modularBanners[0].ID != banner.ID {
		t.Fatalf("postgres banner localized search mismatch total=%d rows=%#v", modularBannerTotal, modularBanners)
	}

	inactiveBanner := &contentdomain.Banner{
		Name:     "pg-content-inactive-banner",
		Position: constants.BannerPositionHomeHero,
		Image:    "/pg-content-inactive.png",
		LinkType: constants.BannerLinkTypeNone,
		IsActive: false,
	}
	if err := bannerStore.Create(ctx, inactiveBanner); err != nil {
		t.Fatalf("create inactive postgres content banner: %v", err)
	}
	var reloadedInactiveBanner contentdomain.Banner
	if err := db.First(&reloadedInactiveBanner, inactiveBanner.ID).Error; err != nil {
		t.Fatalf("reload inactive postgres content banner: %v", err)
	}
	if inactiveBanner.IsActive || reloadedInactiveBanner.IsActive {
		t.Fatalf("explicit inactive postgres banner should stay inactive, returned=%t stored=%t", inactiveBanner.IsActive, reloadedInactiveBanner.IsActive)
	}
}

// 后台商品列表的上架状态筛选在 PostgreSQL 上需与 SQLite 语义一致：
// IsActive 三态过滤必须与 search（PostgreSQL 走 ILIKE + jsonb ->>）、
// wholesale（PostgreSQL 走 jsonb_array_length）按 AND 正确组合。
func TestPostgresProductListActiveStateFilter(t *testing.T) {
	db := setupPostgresIntegrationDB(t)

	category := &categorydomain.Category{
		Slug:     "pg-active-state-category",
		NameJSON: jsonmap.JSON{"zh-CN": "上架状态分类"},
	}
	if err := db.Create(category).Error; err != nil {
		t.Fatalf("create category failed: %v", err)
	}

	productRepo := productgormstore.NewProductStore(db)

	seed := func(slug string, isActive bool, withWholesale bool) *productdomain.Product {
		product := &productdomain.Product{
			CategoryID:       category.ID,
			Slug:             slug,
			TitleJSON:        jsonmap.JSON{"zh-CN": "上架状态商品"},
			PriceAmount:      money.FromDecimal(decimal.NewFromInt(50)),
			PurchaseType:     constants.ProductPurchaseMember,
			FulfillmentType:  constants.FulfillmentTypeManual,
			ManualStockTotal: 5,
			IsActive:         isActive,
		}
		if withWholesale {
			product.WholesalePrices = productdomain.WholesalePriceTiers{
				{MinQuantity: 5, UnitPrice: money.FromDecimal(decimal.NewFromInt(40))},
			}
		}
		if err := productRepo.Create(product); err != nil {
			t.Fatalf("create postgres product %q failed: %v", slug, err)
		}
		// is_active 带 default:false，需确认下架商品在 PostgreSQL 上确实落库为 false
		var stored productdomain.Product
		if err := db.First(&stored, product.ID).Error; err != nil {
			t.Fatalf("reload postgres product %q failed: %v", slug, err)
		}
		if stored.IsActive != isActive {
			t.Fatalf("postgres product %q stored is_active=%t want %t", slug, stored.IsActive, isActive)
		}
		return product
	}

	active := seed("pg-state-active", true, true)
	inactive := seed("pg-state-inactive", false, true)
	inactiveWithoutWholesale := seed("pg-state-inactive-plain", false, false)

	listSlugs := func(filter productcontract.ListFilter) map[string]bool {
		t.Helper()
		filter.Page = 1
		filter.PageSize = 50
		rows, _, err := productRepo.List(filter)
		if err != nil {
			t.Fatalf("postgres product list failed: %v", err)
		}
		got := make(map[string]bool, len(rows))
		for _, row := range rows {
			got[row.Slug] = true
		}
		return got
	}

	onlyActive := true
	onlyInactive := false
	withWholesale := true

	got := listSlugs(productcontract.ListFilter{IsActive: &onlyActive})
	if !got[active.Slug] || got[inactive.Slug] {
		t.Fatalf("postgres IsActive=true should return only active rows, got %+v", got)
	}

	got = listSlugs(productcontract.ListFilter{IsActive: &onlyInactive})
	if !got[inactive.Slug] || !got[inactiveWithoutWholesale.Slug] || got[active.Slug] {
		t.Fatalf("postgres IsActive=false should return only inactive rows, got %+v", got)
	}

	got = listSlugs(productcontract.ListFilter{IsActive: &onlyInactive, Search: "上架状态"})
	if !got[inactive.Slug] || got[active.Slug] {
		t.Fatalf("postgres IsActive=false + localized search mismatch, got %+v", got)
	}

	got = listSlugs(productcontract.ListFilter{IsActive: &onlyInactive, HasWholesalePrices: &withWholesale})
	if !got[inactive.Slug] || got[inactiveWithoutWholesale.Slug] || got[active.Slug] {
		t.Fatalf("postgres IsActive=false + wholesale mismatch, got %+v", got)
	}

	got = listSlugs(productcontract.ListFilter{IsActive: &onlyInactive, Search: "绝不匹配的关键词"})
	if len(got) != 0 {
		t.Fatalf("postgres IsActive=false + non-matching search should be empty, got %+v", got)
	}
}

func TestPostgresDashboardQueries(t *testing.T) {
	db := setupPostgresIntegrationDB(t)
	repo := dashboardgormstore.New(db)
	now := time.Now().UTC().Truncate(time.Second)

	category := &categorydomain.Category{
		Slug:     "pg-dashboard-category",
		NameJSON: jsonmap.JSON{"zh-CN": "仪表盘分类"},
	}
	if err := db.Create(category).Error; err != nil {
		t.Fatalf("create category failed: %v", err)
	}

	product := &productdomain.Product{
		CategoryID:      category.ID,
		Slug:            "pg-dashboard-product",
		TitleJSON:       jsonmap.JSON{"zh-CN": "仪表盘商品"},
		PriceAmount:     money.FromDecimal(decimal.NewFromInt(120)),
		PurchaseType:    constants.ProductPurchaseMember,
		FulfillmentType: constants.FulfillmentTypeManual,
		IsActive:        true,
	}
	if err := db.Create(product).Error; err != nil {
		t.Fatalf("create product failed: %v", err)
	}

	order := &orderdomain.Order{
		OrderNo:        "PG-ORDER-001",
		UserID:         1,
		Status:         constants.OrderStatusPaid,
		Currency:       "USD",
		OriginalAmount: money.FromDecimal(decimal.NewFromInt(120)),
		DiscountAmount: money.FromDecimal(decimal.Zero),
		TotalAmount:    money.FromDecimal(decimal.NewFromInt(120)),
		CreatedAt:      now,
	}
	if err := db.Create(order).Error; err != nil {
		t.Fatalf("create order failed: %v", err)
	}

	orderItem := &orderdomain.OrderItem{
		OrderID:           order.ID,
		ProductID:         product.ID,
		TitleJSON:         jsonmap.JSON{"zh-CN": "仪表盘商品"},
		UnitPrice:         money.FromDecimal(decimal.NewFromInt(120)),
		Quantity:          2,
		TotalPrice:        money.FromDecimal(decimal.NewFromInt(240)),
		CouponDiscount:    money.FromDecimal(decimal.NewFromInt(20)),
		PromotionDiscount: money.FromDecimal(decimal.NewFromInt(10)),
		FulfillmentType:   constants.FulfillmentTypeManual,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := db.Create(orderItem).Error; err != nil {
		t.Fatalf("create order item failed: %v", err)
	}

	payment := &paymentdomain.Payment{
		OrderID:         order.ID,
		ChannelID:       1,
		ProviderType:    constants.PaymentProviderOfficial,
		ChannelType:     constants.PaymentChannelTypeAlipay,
		InteractionMode: constants.PaymentInteractionRedirect,
		Amount:          money.FromDecimal(decimal.NewFromInt(120)),
		FeeRate:         money.FromDecimal(decimal.Zero),
		FeeAmount:       money.FromDecimal(decimal.Zero),
		Currency:        "USD",
		Status:          constants.PaymentStatusSuccess,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := db.Create(payment).Error; err != nil {
		t.Fatalf("create payment failed: %v", err)
	}

	startAt := now.Add(-time.Hour)
	endAt := now.Add(time.Hour)

	topProducts, err := repo.GetTopProducts(startAt, endAt, 5)
	if err != nil {
		t.Fatalf("get top products failed: %v", err)
	}
	if len(topProducts) != 1 {
		t.Fatalf("top products len want 1 got %d", len(topProducts))
	}
	if topProducts[0].Title != "仪表盘商品" {
		t.Fatalf("top product title want 仪表盘商品 got %s", topProducts[0].Title)
	}

	orderTrends, err := repo.GetOrderTrends(startAt, endAt)
	if err != nil {
		t.Fatalf("get order trends failed: %v", err)
	}
	if len(orderTrends) == 0 {
		t.Fatalf("order trends should not be empty")
	}
	if strings.TrimSpace(orderTrends[0].Day) == "" {
		t.Fatalf("order trend day should not be empty")
	}

	paymentTrends, err := repo.GetPaymentTrends(startAt, endAt)
	if err != nil {
		t.Fatalf("get payment trends failed: %v", err)
	}
	if len(paymentTrends) == 0 {
		t.Fatalf("payment trends should not be empty")
	}
	if strings.TrimSpace(paymentTrends[0].Day) == "" {
		t.Fatalf("payment trend day should not be empty")
	}
}

func TestPostgresProductStorefrontOrder(t *testing.T) {
	db := setupPostgresIntegrationDB(t)
	category := categorydomain.Category{Slug: "pg-storefront", NameJSON: jsonmap.JSON{"zh-CN": "排序"}, IsActive: true}
	if err := db.Create(&category).Error; err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	amount := func(value string) money.Amount { return money.FromDecimal(decimal.RequireFromString(value)) }
	fixtures := []struct {
		slug   string
		price  string
		weight int
		skus   []productdomain.ProductSKU
	}{
		{"pinned", "500", 100, nil},
		{"multi", "1", 10, []productdomain.ProductSKU{
			{SKUCode: "DISPLAY-FIRST", PriceAmount: amount("89.90"), SortOrder: 100, IsActive: true},
			{SKUCode: "MIN", PriceAmount: amount("1"), SortOrder: 10, IsActive: true},
			{SKUCode: "DISABLED", PriceAmount: amount("0.01"), SortOrder: 200, IsActive: true},
			{SKUCode: "DELETED", PriceAmount: amount("0.01"), SortOrder: 300, IsActive: true, DeletedAt: &created},
		}},
		{"decimal", "9.99", 10, nil},
		{"older-ten", "10", 10, nil},
		{"newer-ten", "10", 10, nil},
		{"cheap", "2", 10, nil},
		{"fallback", "15", 10, []productdomain.ProductSKU{{SKUCode: "DISABLED", PriceAmount: amount("0.01"), IsActive: true}}},
		{"hundred", "100", 10, nil},
	}
	for i, fixture := range fixtures {
		product := productdomain.Product{
			CategoryID: category.ID, Slug: fixture.slug, TitleJSON: jsonmap.JSON{"zh-CN": "排序 " + fixture.slug},
			PriceAmount: amount(fixture.price), SortOrder: fixture.weight, IsActive: true,
			CreatedAt: created.Add(time.Duration(i) * time.Minute), SKUs: fixture.skus,
		}
		if err := db.Create(&product).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Model(&productdomain.ProductSKU{}).Where("sku_code = ?", "DISABLED").Update("is_active", false).Error; err != nil {
		t.Fatal(err)
	}
	repo := productgormstore.NewProductStore(db)
	want := []string{"pinned", "cheap", "decimal", "newer-ten", "older-ten", "fallback", "multi", "hundred"}
	for _, pageSize := range []int{3, 20} {
		var got []string
		for page := 1; ; page++ {
			rows, total, err := repo.ListForStorefront(productcontract.ListFilter{OnlyActive: true, WithCategory: true, Page: page, PageSize: pageSize})
			if err != nil || total != int64(len(want)) {
				t.Fatalf("PostgreSQL page %d size %d: total=%d err=%v", page, pageSize, total, err)
			}
			for _, row := range rows {
				got = append(got, row.Slug)
			}
			if len(rows) == 0 {
				break
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("PostgreSQL page size %d: want %v got %v", pageSize, want, got)
		}
	}
	rows, total, err := repo.ListForStorefront(productcontract.ListFilter{OnlyActive: true, Search: "DISPLAY-FIRST", Page: 1, PageSize: 20})
	if err != nil || total != 1 || len(rows) != 1 || rows[0].Slug != "multi" || len(rows[0].SKUs) != 2 || rows[0].SKUs[0].PriceAmount.String() != "89.90" {
		t.Fatalf("PostgreSQL SKU search/display price mismatch: rows=%+v total=%d err=%v", rows, total, err)
	}
	rows, total, err = repo.List(productcontract.ListFilter{OnlyActive: true, Page: 1, PageSize: 20})
	if err != nil || total != int64(len(want)) || len(rows) != len(want) || rows[1].Slug != "hundred" {
		t.Fatalf("PostgreSQL original list must keep newest first after weight: rows=%+v total=%d err=%v", rows, total, err)
	}
}

func TestPostgresProductImportBatch(t *testing.T) {
	db := setupPostgresIntegrationDB(t)
	cat := categorydomain.Category{Slug: "imported", NameJSON: jsonmap.JSON{"en-US": "Imported"}}
	if err := db.Create(&cat).Error; err != nil {
		t.Fatal(err)
	}
	legacy := productdomain.Product{CategoryID: cat.ID, Slug: "manual", TitleJSON: jsonmap.JSON{"en-US": "Manual"}}
	if err := db.Create(&legacy).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropColumn(&productdomain.Product{}, "ImportBatchID"); err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&productdomain.Product{}); err != nil {
		t.Fatal(err)
	}
	var retained int64
	if err := db.Model(&productdomain.Product{}).Where("id = ? AND import_batch_id IS NULL", legacy.ID).Count(&retained).Error; err != nil || retained != 1 {
		t.Fatalf("legacy row: %d, %v", retained, err)
	}
	repo := productgormstore.NewProductStore(db)
	batch := "a2c92653-2701-4485-b95d-d15fadc849a8"
	for _, slug := range []string{"first", "second"} {
		p := productdomain.Product{CategoryID: cat.ID, Slug: slug, TitleJSON: jsonmap.JSON{"en-US": slug}, ImportBatchID: &batch}
		if err := repo.Create(&p); err != nil {
			t.Fatal(err)
		}
		if slug == "second" {
			if err := repo.Delete(fmt.Sprint(p.ID)); err != nil {
				t.Fatal(err)
			}
		}
	}
	summary, err := repo.ResolveImportBatch("latest", []uint{cat.ID})
	if err != nil || summary.ID != batch || summary.CreatedCount != 2 || summary.DeletedCount != 1 {
		t.Fatalf("summary=%+v error=%v", summary, err)
	}
	options, count, err := repo.ListImportBatches(batch[:8], 1, 10)
	if err != nil || count != 1 || len(options) != 1 || options[0].ID != batch || options[0].CreatedAt.IsZero() || options[0].CreatedCount != 2 {
		t.Fatalf("batch options=%+v count=%d error=%v", options, count, err)
	}
	rows, total, err := repo.List(productcontract.ListFilter{ImportBatchID: batch})
	if err != nil || len(rows) != 1 || total != 1 || rows[0].Slug != "first" {
		t.Fatalf("filtered rows=%+v total=%d err=%v", rows, total, err)
	}
}
