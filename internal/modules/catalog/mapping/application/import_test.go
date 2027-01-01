package application

import (
	"context"
	"errors"
	"github.com/dujiao-next/internal/constants"
	siteconnectiondomain "github.com/dujiao-next/internal/modules/siteconnection/domain"
	"sync"
	"testing"
	"time"

	mappingcontract "github.com/dujiao-next/internal/modules/catalog/mapping/contract"
	mappingdomain "github.com/dujiao-next/internal/modules/catalog/mapping/domain"
	productdomain "github.com/dujiao-next/internal/modules/catalog/product/domain"
	settingsintegration "github.com/dujiao-next/internal/modules/settings/schema/integration"

	"github.com/dujiao-next/internal/shared/money"
	"github.com/dujiao-next/internal/upstream"

	"github.com/shopspring/decimal"
)

func TestConvertUpstreamWholesalePricesRemapsUpstreamSKUScope(t *testing.T) {
	tiers := convertUpstreamWholesalePrices(productdomain.WholesalePriceTiers{
		{SKUID: 201, MinQuantity: 5, UnitPrice: money.FromDecimal(decimal.NewFromInt(80))},
	}, decimal.NewFromInt(1), decimal.Zero, decimal.Zero, "percent", "none", buildUpstreamWholesaleSKUIndex(
		[]productdomain.ProductSKU{{ID: 11, SKUCode: "SKU-A"}},
		[]upstream.UpstreamSKU{{ID: 201, SKUCode: "SKU-A"}},
		nil,
	))

	if len(tiers) != 1 {
		t.Fatalf("expected 1 tier, got %d", len(tiers))
	}
	if tiers[0].SKUID != 11 || tiers[0].SKUCode != "SKU-A" {
		t.Fatalf("expected upstream SKU scope to be remapped, got %+v", tiers[0])
	}
}

func TestConvertUpstreamWholesalePricesDropsUnmappedUpstreamSKUID(t *testing.T) {
	tiers := convertUpstreamWholesalePrices(productdomain.WholesalePriceTiers{
		{SKUID: 201, MinQuantity: 5, UnitPrice: money.FromDecimal(decimal.NewFromInt(80))},
	}, decimal.NewFromInt(1), decimal.Zero, decimal.Zero, "percent", "none")

	if len(tiers) != 0 {
		t.Fatalf("expected unmapped upstream sku_id tier to be dropped, got %+v", tiers)
	}
}

// pagedProductsAdapter 只实现 ListProducts：前 total 条商品按页返回，ignorePage 模拟上游忽略 page 参数，
// clampPageSize 模拟旧上游把 page_size 压到自己的上限（并在响应里回声）。
type pagedProductsAdapter struct {
	upstream.Adapter
	total         int
	ignorePage    bool
	clampPageSize int
	calls         int
	categoryIDs   []uint
}

func (a *pagedProductsAdapter) ListProducts(_ context.Context, opts upstream.ListProductsOpts) (*upstream.ProductListResult, error) {
	a.calls++
	a.categoryIDs = append(a.categoryIDs, opts.CategoryID)
	page := opts.Page
	if a.ignorePage {
		page = 1
	}
	pageSize := opts.PageSize
	if a.clampPageSize > 0 && pageSize > a.clampPageSize {
		pageSize = a.clampPageSize
	}
	var items []upstream.UpstreamProduct
	for id := (page-1)*pageSize + 1; id <= a.total && len(items) < pageSize; id++ {
		catID := uint(id % 3)
		if opts.CategoryID != 0 {
			catID = opts.CategoryID
		}
		items = append(items, upstream.UpstreamProduct{ID: uint(id), CategoryID: catID})
	}
	if a.ignorePage {
		return &upstream.ProductListResult{Total: 1 << 30, Items: items, CategoryID: opts.CategoryID, Page: page, PageSize: pageSize}, nil
	}
	return &upstream.ProductListResult{Total: a.total, Items: items, CategoryID: opts.CategoryID, Page: page, PageSize: pageSize}, nil
}

func TestListAllUpstreamProductsWalksEveryPage(t *testing.T) {
	adapter := &pagedProductsAdapter{total: 120}
	products, err := listAllUpstreamProducts(context.Background(), adapter, 200)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(products) != 120 || adapter.calls != 1 {
		t.Fatalf("expected 120 products in 1 call, got %d in %d", len(products), adapter.calls)
	}
}

type scanPageSettingsProvider struct {
	pageSize int
	err      error
}

func (p scanPageSettingsProvider) GetUpstreamSyncConfig(string) (settingsintegration.UpstreamSyncConfig, error) {
	cfg := settingsintegration.DefaultUpstreamSyncConfig()
	cfg.SyncPageSize = p.pageSize
	return cfg, p.err
}

func (p scanPageSettingsProvider) GetUpstreamSyncInterval(string) (time.Duration, error) {
	return 5 * time.Minute, p.err
}

func TestUpstreamScanPageSizeUsesExistingSettingsAndDefault(t *testing.T) {
	for _, test := range []struct {
		name    string
		service *Service
		want    int
	}{
		{"no service", nil, 50},
		{"no settings", &Service{}, 50},
		{"configured", &Service{settings: scanPageSettingsProvider{pageSize: 30}}, 30},
		{"invalid configured size", &Service{settings: scanPageSettingsProvider{pageSize: 0}}, 50},
		{"settings unavailable", &Service{settings: scanPageSettingsProvider{pageSize: 200, err: errors.New("settings unavailable")}}, 50},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := test.service.upstreamScanPageSize(); got != test.want {
				t.Fatalf("page size = %d, want %d", got, test.want)
			}
		})
	}
}

func TestListUpstreamProductsByCategoryPassesCategoryIDAcrossPages(t *testing.T) {
	adapter := &pagedProductsAdapter{total: 120, clampPageSize: 50}
	products, _, err := scanImportProducts(adapter, 200, 0, 9, func(p upstream.UpstreamProduct) bool { return true })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(products) != 120 || adapter.calls != 3 {
		t.Fatalf("expected 120 products in 3 calls, got %d in %d", len(products), adapter.calls)
	}
	for i, catID := range adapter.categoryIDs {
		if catID != 9 {
			t.Fatalf("page %d call expected CategoryID=9, got %d", i+1, catID)
		}
	}
}

// 旧上游会把 page_size 压到 50：不能把"返回条数 < 请求条数"当成最后一页，
// 否则商品多的站点只能拉到第一页。
func TestListAllUpstreamProductsHonorsClampedPageSize(t *testing.T) {
	adapter := &pagedProductsAdapter{total: 120, clampPageSize: 50}
	products, err := listAllUpstreamProducts(context.Background(), adapter, 200)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(products) != 120 || adapter.calls != 3 {
		t.Fatalf("expected 120 products in 3 calls, got %d in %d", len(products), adapter.calls)
	}
}

// endlessProductsAdapter 每页都返回全新的商品，total 永远追不上，用于验证翻页上限兜底。
type endlessProductsAdapter struct {
	upstream.Adapter
	calls int
}

func (a *endlessProductsAdapter) ListProducts(_ context.Context, opts upstream.ListProductsOpts) (*upstream.ProductListResult, error) {
	a.calls++
	size := opts.PageSize
	if size <= 0 {
		size = 50
	}
	items := make([]upstream.UpstreamProduct, 0, size)
	for i := 0; i < size; i++ {
		items = append(items, upstream.UpstreamProduct{ID: uint((a.calls-1)*size + i + 1)})
	}
	return &upstream.ProductListResult{Total: 1 << 30, Items: items, Page: opts.Page, PageSize: size}, nil
}

func TestListAllUpstreamProductsStopsAtPageLimit(t *testing.T) {
	adapter := &endlessProductsAdapter{}
	if _, err := listAllUpstreamProducts(context.Background(), adapter, 200); err == nil {
		t.Fatal("expected error when upstream pagination never reaches total")
	}
	if adapter.calls != maxUpstreamProductPages {
		t.Fatalf("expected %d calls, got %d", maxUpstreamProductPages, adapter.calls)
	}
}

// 某一页没有带来任何新商品（上游或其缓存重复返回同一批数据）时应立即结束，
// 不必跑满页数上限。
func TestListAllUpstreamProductsStopsWhenPageAddsNothing(t *testing.T) {
	adapter := &pagedProductsAdapter{total: 1 << 30, ignorePage: true}
	products, err := listAllUpstreamProducts(context.Background(), adapter, 200)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(products) != 200 || adapter.calls != 2 {
		t.Fatalf("expected %d products in 2 calls, got %d in %d", 200, len(products), adapter.calls)
	}
}

// updateRecordingMappings 只实现回填用到的写入方法，用于验证写入了哪些映射。
// 回填走的是单列更新（UpdateUpstreamCategoryID），不是整行 Update。
type updateRecordingMappings struct {
	mappingcontract.MappingRepository
	updated map[uint]uint
}

func (r *updateRecordingMappings) UpdateUpstreamCategoryID(id uint, upstreamCategoryID uint) error {
	r.updated[id] = upstreamCategoryID
	return nil
}

func TestBackfillUpstreamCategoryIDsFillsOnlyMissing(t *testing.T) {
	repo := &updateRecordingMappings{updated: map[uint]uint{}}
	svc := &Service{mappings: repo}
	adapter := &pagedProductsAdapter{total: 5}
	// 商品 ID → 分类 ID = id%3：1→1, 2→2, 3→0, 4→1
	mappings := []mappingdomain.Mapping{
		{ID: 1, UpstreamProductID: 1},
		{ID: 2, UpstreamProductID: 2, UpstreamCategoryID: 99}, // 已有分类，不能被覆盖
		{ID: 3, UpstreamProductID: 3},                         // 上游未分类，保持 0
		{ID: 4, UpstreamProductID: 4},
	}

	svc.backfillUpstreamCategoryIDs(context.Background(), adapter, 1, mappings)

	if mappings[0].UpstreamCategoryID != 1 || mappings[1].UpstreamCategoryID != 99 ||
		mappings[2].UpstreamCategoryID != 0 || mappings[3].UpstreamCategoryID != 1 {
		t.Fatalf("unexpected backfill result: %+v", mappings)
	}
	if len(repo.updated) != 2 || repo.updated[1] != 1 || repo.updated[4] != 1 {
		t.Fatalf("expected only mappings 1 and 4 persisted, got %v", repo.updated)
	}

	// 全部都有分类时不应再请求上游
	adapter.calls = 0
	svc.backfillUpstreamCategoryIDs(context.Background(), adapter, 1, []mappingdomain.Mapping{{ID: 9, UpstreamCategoryID: 5}})
	if adapter.calls != 0 {
		t.Fatalf("expected no upstream request when nothing to backfill, got %d", adapter.calls)
	}
}

func TestConvertWholesaleFixedAmountPrices(t *testing.T) {
	tiers := productdomain.WholesalePriceTiers{
		{MinQuantity: 5, UnitPrice: money.FromDecimal(decimal.NewFromInt(4))},
		{MinQuantity: 10, UnitPrice: money.FromDecimal(decimal.NewFromInt(3))},
		{SKUID: 201, MinQuantity: 5, UnitPrice: money.FromDecimal(decimal.NewFromInt(2))},
	}
	got := convertUpstreamWholesalePrices(tiers, decimal.NewFromInt(2), decimal.NewFromInt(40), decimal.NewFromInt(3), "fixed_amount", "none", buildUpstreamWholesaleSKUIndex(
		[]productdomain.ProductSKU{{ID: 11, SKUCode: "SKU-A"}}, []upstream.UpstreamSKU{{ID: 201, SKUCode: "SKU-A"}}, nil,
	))
	if len(got) != 3 {
		t.Fatalf("tiers: %+v", got)
	}
	want := map[uint]map[int]string{0: {5: "11.00", 10: "9.00"}, 11: {5: "7.00"}}
	for _, tier := range got {
		if tier.UnitPrice.String() != want[tier.SKUID][tier.MinQuantity] {
			t.Fatalf("unexpected tier: %+v", tier)
		}
	}
}

func TestConvertWholesaleRetainsExistingValidationAfterFixedRounding(t *testing.T) {
	// Existing validation rejects tiers collapsed by rounding; do not invent new tiers.
	got := convertUpstreamWholesalePrices(productdomain.WholesalePriceTiers{
		{MinQuantity: 5, UnitPrice: money.FromDecimal(decimal.RequireFromString("4.02"))},
		{MinQuantity: 10, UnitPrice: money.FromDecimal(decimal.RequireFromString("4.01"))},
	}, decimal.NewFromInt(1), decimal.Zero, decimal.NewFromInt(3), "fixed_amount", "ceil_int")
	if len(got) != 0 {
		t.Fatalf("expected invalid rounded tiers to be rejected, got %+v", got)
	}
}

func TestConvertWholesaleRetainsExistingValidationAfterPercentRounding(t *testing.T) {
	for _, mode := range []string{"", constants.ConnectionPriceMarkupPercent} {
		got := convertUpstreamWholesalePrices(productdomain.WholesalePriceTiers{
			{MinQuantity: 5, UnitPrice: money.FromDecimal(decimal.RequireFromString("4.02"))},
			{MinQuantity: 10, UnitPrice: money.FromDecimal(decimal.RequireFromString("4.01"))},
		}, decimal.NewFromInt(1), decimal.NewFromInt(30), decimal.NewFromInt(5), mode, "ceil_int")
		if len(got) != 0 {
			t.Fatalf("mode %q: expected rounded equal tiers to remain invalid, got %+v", mode, got)
		}
	}
}

type catalogProvider struct{ adapter upstream.Adapter }

func (p catalogProvider) GetByID(id uint) (*siteconnectiondomain.Connection, error) {
	return &siteconnectiondomain.Connection{ID: id}, nil
}
func (p catalogProvider) GetAdapter(*siteconnectiondomain.Connection) (upstream.Adapter, error) {
	return p.adapter, nil
}

func TestCatalogSharesPagesAndCounts(t *testing.T) {
	a := &pagedProductsAdapter{total: 13, clampPageSize: 5}
	s := &Service{connections: catalogProvider{a}}
	ctx := context.Background()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			page, err := s.ListCatalog(ctx, 1, "", 0, false)
			if err != nil || len(page.Items) != 5 || page.Complete {
				t.Errorf("first page: %+v %v", page, err)
			}
		})
	}
	wg.Wait()
	if a.calls != 1 {
		t.Fatalf("first page fetched %d times", a.calls)
	}
	first, _ := s.ListCatalog(ctx, 1, "", 0, false)
	if _, _, err := s.categoryTargets(&siteconnectiondomain.Connection{ID: 1}, a, 1, first.Version, false); !errors.Is(err, ErrCatalogIncomplete) {
		t.Fatal("partial catalog accepted")
	}
	counts, n, err := s.ListUpstreamCategoryCounts(ctx, 1)
	if err != nil || n != 13 || counts[1] != 5 || a.calls != 3 {
		t.Fatalf("counts=%v n=%d calls=%d err=%v", counts, n, a.calls, err)
	}
	delta, _ := s.ListCatalog(ctx, 1, first.Version, 5, false)
	if !delta.Complete || len(delta.Items) != 8 || a.calls != 3 {
		t.Fatal("did not reuse cached delta")
	}
	next, _ := s.ListCatalog(ctx, 1, "", 0, true)
	stale, _ := s.ListCatalog(ctx, 1, first.Version, 5, false)
	if next.Version == first.Version || !stale.Incomplete || a.calls != 4 {
		t.Fatal("refresh did not invalidate old cursor")
	}
	s.catalogs.entries[1].expires = time.Now().Add(-time.Second)
	expired, _ := s.ListCatalog(ctx, 1, next.Version, 5, false)
	if !expired.Incomplete {
		t.Fatal("expired cursor accepted")
	}
}

type catalogPageFunc struct {
	upstream.Adapter
	list func(upstream.ListProductsOpts) (*upstream.ProductListResult, error)
}

func (a catalogPageFunc) ListCategories(context.Context) (*upstream.CategoryListResult, error) {
	return &upstream.CategoryListResult{Supported: false}, nil
}

func (a catalogPageFunc) ListProducts(_ context.Context, opts upstream.ListProductsOpts) (*upstream.ProductListResult, error) {
	return a.list(opts)
}

func TestCatalogTimeoutKeepsCursorForRetry(t *testing.T) {
	calls := 0
	a := catalogPageFunc{list: func(o upstream.ListProductsOpts) (*upstream.ProductListResult, error) {
		calls++
		if calls == 2 {
			return nil, context.DeadlineExceeded
		}
		return &upstream.ProductListResult{Total: 2, Items: []upstream.UpstreamProduct{{ID: uint(o.Page)}}}, nil
	}}
	s := &Service{connections: catalogProvider{a}}
	ctx := context.Background()
	first, err := s.ListCatalog(ctx, 1, "", 0, false)
	if err != nil || len(first.Items) != 1 {
		t.Fatalf("first page: %+v %v", first, err)
	}
	wait, err := s.ListCatalog(ctx, 1, first.Version, 1, false)
	if err != nil || wait.RetryReason != "timeout" || wait.RetryAfter <= 0 || wait.Version != first.Version || len(wait.Items) != 0 || wait.Total != 2 || wait.Incomplete || wait.Complete {
		t.Fatalf("timeout: %+v %v", wait, err)
	}
	last, err := s.ListCatalog(ctx, 1, first.Version, 1, false)
	if err != nil || !last.Complete || len(last.Items) != 1 || last.Items[0].ID != 2 || calls != 3 {
		t.Fatalf("retry: %+v %v calls=%d", last, err, calls)
	}
}

func TestCatalogRejectsInconsistentPagination(t *testing.T) {
	for name, last := range map[string]upstream.ProductListResult{
		"empty": {Total: 2}, "repeated": {Total: 2, Items: []upstream.UpstreamProduct{{ID: 1}}}, "changed": {Total: 3, Items: []upstream.UpstreamProduct{{ID: 2}}},
	} {
		t.Run(name, func(t *testing.T) {
			a := catalogPageFunc{list: func(o upstream.ListProductsOpts) (*upstream.ProductListResult, error) {
				if o.Page == 1 {
					return &upstream.ProductListResult{Total: 2, Items: []upstream.UpstreamProduct{{ID: 1}}}, nil
				}
				return &last, nil
			}}
			s := &Service{connections: catalogProvider{a}}
			_, _, err := s.ListUpstreamCategoryCounts(context.Background(), 1)
			if !errors.Is(err, ErrCatalogIncomplete) {
				t.Fatalf("partial count accepted: %v", err)
			}
			if _, _, err = s.categoryTargets(&siteconnectiondomain.Connection{ID: 1}, a, 1, "", false); !errors.Is(err, ErrCatalogIncomplete) {
				t.Fatal("legacy import accepted a partial scan")
			}
		})
	}
}

// 预览逐页推进时，变动版本即使去重后凑齐最新总数，也不能变成完整分类。
func TestCatalogPreviewDriftKeepsBrowsingWithoutAuthorizingImport(t *testing.T) {
	for _, tc := range []struct {
		name             string
		initial, current int
		second           uint
		reason           string
	}{
		{"added", 4, 6, 3, "total_changed"}, {"removed", 8, 6, 3, "total_changed"}, {"overlap", 6, 6, 2, "duplicate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			a := catalogPageFunc{list: func(o upstream.ListProductsOpts) (*upstream.ProductListResult, error) {
				calls++
				total := tc.current
				id := uint(5)
				switch o.Page {
				case 1:
					total = tc.initial
					id = 1
				case 2:
					id = tc.second
				case 3:
				default:
					t.Fatalf("unexpected page %d", o.Page)
				}
				return &upstream.ProductListResult{Page: o.Page, PageSize: 2, Total: total, Items: []upstream.UpstreamProduct{{ID: id}, {ID: id + 1}}}, nil
			}}
			s := &Service{connections: catalogProvider{a}}
			ctx := context.Background()
			first, err := s.ListCatalog(ctx, 1, "", 0, false)
			if err != nil || first.Page != 1 || len(first.Items) != 2 {
				t.Fatalf("first=%+v err=%v", first, err)
			}
			mid, err := s.ListCatalog(ctx, 1, first.Version, 2, false)
			if err != nil || !mid.Changed || mid.Incomplete || mid.Complete || mid.Total != tc.current || mid.Reason != tc.reason || mid.Items[0].ID != 3 {
				t.Fatalf("mid=%+v err=%v", mid, err)
			}
			last, err := s.ListCatalog(ctx, 1, first.Version, 2+len(mid.Items), false)
			if err != nil || last.Complete || !last.Incomplete || !last.Changed || last.Page != 3 || len(last.Items) != 2 {
				t.Fatalf("last=%+v err=%v", last, err)
			}
			if _, _, err := s.categoryTargets(&siteconnectiondomain.Connection{ID: 1}, a, 1, first.Version, false); !errors.Is(err, ErrCatalogIncomplete) {
				t.Fatal("changed catalog used for category import")
			}
			if _, _, err := s.ListUpstreamCategoryCounts(ctx, 1); !errors.Is(err, ErrCatalogIncomplete) || calls != 3 {
				t.Fatalf("changed catalog counted: %v, calls=%d", err, calls)
			}
		})
	}
}

func TestCatalogPreviewPageSizeIsIndependent(t *testing.T) {
	for _, configured := range []int{10, 100, 200} {
		a := catalogPageFunc{list: func(o upstream.ListProductsOpts) (*upstream.ProductListResult, error) {
			if o.PageSize != 50 {
				t.Fatalf("configured=%d preview=%d", configured, o.PageSize)
			}
			return &upstream.ProductListResult{Total: 0}, nil
		}}
		s := &Service{connections: catalogProvider{a}, settings: scanPageSettingsProvider{pageSize: configured}}
		page, err := s.ListCatalog(context.Background(), 1, "", 0, false)
		if err != nil || !page.Complete || s.upstreamScanPageSize() != configured {
			t.Fatalf("page=%+v err=%v", page, err)
		}
	}
}

func TestCatalogPreviewStopsOnBrokenPagination(t *testing.T) {
	for reason, result := range map[string]upstream.ProductListResult{
		"invalid_page": {Total: 3, Page: 1}, "page_size_changed": {Total: 3, PageSize: 20}, "repeated_page": {Total: 3, Items: []upstream.UpstreamProduct{{ID: 1}}}, "empty_page": {Total: 3}, "invalid_response": {Total: 3, Items: []upstream.UpstreamProduct{{ID: 0}}},
	} {
		t.Run(reason, func(t *testing.T) {
			a := catalogPageFunc{list: func(o upstream.ListProductsOpts) (*upstream.ProductListResult, error) { return &result, nil }}
			scan := catalogScan{preview: true, size: 10, total: 3, page: 1, seen: map[uint]bool{1: true}}
			_, err := scan.next(context.Background(), a)
			if err != nil || !scan.invalid || scan.complete || scan.reason != reason {
				t.Fatalf("scan=%+v err=%v", scan, err)
			}
		})
	}
	scan := catalogScan{preview: true, size: 1, total: 2000, page: maxUpstreamProductPages - 1, seen: map[uint]bool{}}
	if _, err := scan.next(context.Background(), &endlessProductsAdapter{}); err != nil || scan.reason != "max_pages" || !scan.invalid {
		t.Fatalf("scan=%+v err=%v", scan, err)
	}
}

type catalogCategoryAdapter struct{ upstream.Adapter }

func (catalogCategoryAdapter) ListCategories(ctx context.Context) (*upstream.CategoryListResult, error) {
	if ctx.Err() == nil {
		return nil, errors.New("missing parent cancellation")
	}
	return nil, ctx.Err()
}

func TestCatalogCategoriesHonorRequestCancellation(t *testing.T) {
	s := &Service{connections: catalogProvider{catalogCategoryAdapter{}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := s.ListUpstreamCategories(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("category request ignored cancellation: %v", err)
	}
}

func TestCatalogIsolatedByConnectionAndCredentials(t *testing.T) {
	var cache catalogCache
	first := siteconnectiondomain.Connection{ID: 1, BaseURL: "https://example.test", ApiKey: "key-a", ApiSecret: "secret-a"}
	other := first
	other.ID = 2
	a, b := cache.entry(&first), cache.entry(&other)
	a.items = []CatalogItem{{ID: 42, CategoryID: 9}}
	b.items = []CatalogItem{{ID: 42, CategoryID: 11}}
	if a == b || cache.entry(&first).items[0].CategoryID != 9 {
		t.Fatal("connections with identical products shared catalog state")
	}
	first.ApiSecret = "secret-b"
	if next := cache.entry(&first); next == a || len(next.items) != 0 || cache.entry(&other) != b {
		t.Fatal("credential rotation did not invalidate only its own catalog")
	}
}

func TestCategoryScanRestartsUnfilteredOnceOnLaterMismatch(t *testing.T) {
	for _, reason := range []string{"missing_echo", "other_category", "wrong_echo"} {
		t.Run(reason, func(t *testing.T) {
			calls := 0
			adapter := catalogPageFunc{list: func(o upstream.ListProductsOpts) (*upstream.ProductListResult, error) {
				calls++
				r := &upstream.ProductListResult{Page: o.Page, PageSize: 1, Total: 2, CategoryID: o.CategoryID, Items: []upstream.UpstreamProduct{{ID: uint(o.Page), CategoryID: 9}}}
				if o.CategoryID == 0 {
					if calls != o.Page+2 {
						t.Fatalf("fallback did not restart at page 1: %+v", o)
					}
					r.Items[0].ID += 10
					if o.Page == 2 {
						r.Items[0].CategoryID = 8
					}
				} else if o.Page == 2 {
					switch reason {
					case "missing_echo":
						r.CategoryID = 0
					case "other_category":
						r.Items[0].CategoryID = 8
					case "wrong_echo":
						r.CategoryID = 8
					}
				}
				return r, nil
			}}
			got, ids, err := scanImportProducts(adapter, 50, 0, 9, func(p upstream.UpstreamProduct) bool { return p.CategoryID == 9 })
			if err != nil || calls != 4 || len(got) != 1 || len(ids) != 1 || ids[0] != 11 || got[11].ID != 11 {
				t.Fatalf("mixed scopes: %v %v %v calls %d", got, ids, err, calls)
			}
		})
	}
}

func TestCatalogScanRejectsFilteredOrDriftingStockSnapshot(t *testing.T) {
	for _, reason := range []string{"category_mismatch", "scope_changed", "page_size_changed", "duplicate"} {
		t.Run(reason, func(t *testing.T) {
			scan := catalogScan{size: 2, includeInactive: true}
			adapter := catalogPageFunc{list: func(o upstream.ListProductsOpts) (*upstream.ProductListResult, error) {
				if !o.IncludeInactive || o.CategoryID != 0 {
					t.Fatalf("wrong stock scan options %+v", o)
				}
				r := &upstream.ProductListResult{Total: 3, IncludesInactive: true, PageSize: 2, Page: o.Page, Items: []upstream.UpstreamProduct{{ID: 1}, {ID: 2}}}
				if o.Page == 2 {
					r.Items = []upstream.UpstreamProduct{{ID: 3}}
					switch reason {
					case "category_mismatch":
						r.CategoryID = 9
					case "scope_changed":
						r.IncludesInactive = false
					case "page_size_changed":
						r.PageSize = 1
					case "duplicate":
						r.Items = append(r.Items, upstream.UpstreamProduct{ID: 2})
					}
				}
				return r, nil
			}}
			for range 2 {
				if _, err := scan.next(context.Background(), adapter); err != nil {
					t.Fatal(err)
				}
			}
			if scan.complete || !scan.invalid || scan.reason != reason {
				t.Fatalf("bad stock snapshot accepted: %+v", scan)
			}
		})
	}
}
