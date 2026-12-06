package catalogmappingbootstrap

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/dujiao-next/internal/constants"
	cardsecretdomain "github.com/dujiao-next/internal/modules/cardsecret/domain"
	mappingcontract "github.com/dujiao-next/internal/modules/catalog/mapping/contract"
	mappingdomain "github.com/dujiao-next/internal/modules/catalog/mapping/domain"
	productcontract "github.com/dujiao-next/internal/modules/catalog/product/contract"
	productdomain "github.com/dujiao-next/internal/modules/catalog/product/domain"
	productgormstore "github.com/dujiao-next/internal/modules/catalog/product/store/gormstore"
	siteconnectiondomain "github.com/dujiao-next/internal/modules/siteconnection/domain"
	"github.com/dujiao-next/internal/shared/jsonmap"
	"github.com/dujiao-next/internal/shared/money"
	"github.com/dujiao-next/internal/upstream"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

func TestAvailabilityRecoveryRollsBackWithPricing(t *testing.T) {
	for _, scheduled := range []bool{false, true} {
		for _, failureStage := range []string{"sku_price", "metadata", "wholesale"} {
			t.Run(testSyncName(scheduled)+"/"+failureStage, func(t *testing.T) {
				source := availabilityProduct(50)
				source.CategoryID = 9
				source.SKUs[0].PriceAmount = "25.00"
				source.WholesalePrices = productdomain.WholesalePriceTiers{{SKUID: 201, MinQuantity: 5, UnitPrice: money.FromDecimal(decimal.NewFromInt(22))}}
				svc, db, mapping, skuID := setupAvailabilityTest(t, func(w http.ResponseWriter, r *http.Request) {
					if scheduled {
						listProductsHandler([]upstream.UpstreamProduct{source}, true)(w, r)
					} else {
						writeAvailabilityProduct(w, source)
					}
				})
				if err := db.Model(&siteconnectiondomain.Connection{}).Where("id = ?", mapping.ConnectionID).Update("auto_sync_price", true).Error; err != nil {
					t.Fatal(err)
				}
				if err := svc.ReportUpstreamUnavailable(context.Background(), mapping.LocalProductID, skuID, "product_unavailable"); err != nil {
					t.Fatal(err)
				}
				injected := errors.New("injected recovery write failure")
				if err := db.Callback().Update().Before("gorm:update").Register("test:recovery_failure", func(tx *gorm.DB) {
					fields, _ := tx.Statement.Dest.(map[string]interface{})
					_, metadata := fields["upstream_fulfillment_type"]
					_, wholesale := fields["wholesale_prices"]
					if failureStage == "sku_price" && tx.Statement.Table == "product_skus" || failureStage == "metadata" && metadata || failureStage == "wholesale" && wholesale {
						tx.AddError(injected)
					}
				}); err != nil {
					t.Fatal(err)
				}
				sync := func() error {
					if scheduled {
						return svc.SyncConnectionStock(mapping.ConnectionID, []mappingdomain.Mapping{*mapping}, 50, 10)
					}
					return svc.SyncProduct(mapping.ID)
				}
				if err := sync(); !errors.Is(err, injected) {
					t.Fatalf("sync error = %v, want injected failure", err)
				}
				got := loadAvailabilityState(t, db, mapping.ID, skuID)
				if got.mapping.UpstreamStatus != mappingdomain.UpstreamStatusInactive || got.stock.UpstreamIsActive || got.sku.PriceAmount.String() != "10.00" || !got.product.IsActive || !got.sku.IsActive {
					t.Fatalf("failed pricing must preserve stop and operator switches: %+v", got)
				}
				purchases := []mappingcontract.PurchaseItem{{ProductID: mapping.LocalProductID, LocalSKUID: skuID, Quantity: 1}}
				store := productgormstore.NewProductStore(db)
				if err := store.CheckCachedUpstreamPurchasable(purchases, false); !errors.Is(err, mappingcontract.ErrUpstreamProductNotFound) {
					t.Fatalf("purchase after failed recovery = %v", err)
				}
				if err := db.Callback().Update().Remove("test:recovery_failure"); err != nil {
					t.Fatal(err)
				}
				if err := sync(); err != nil {
					t.Fatal(err)
				}
				got = loadAvailabilityState(t, db, mapping.ID, skuID)
				if err := store.CheckCachedUpstreamPurchasable(purchases, false); err != nil {
					t.Fatal(err)
				}
				if got.sku.PriceAmount.String() != "25.00" || got.sku.CostPriceAmount.String() != "25.00" || len(got.product.WholesalePrices) != 1 || got.product.WholesalePrices[0].UnitPrice.String() != "22.00" {
					t.Fatalf("recovery must commit all prices: %+v", got)
				}
			})
		}
	}
}

func testSyncName(scheduled bool) string {
	if scheduled {
		return "scheduled"
	}
	return "manual"
}

func TestFailedRecoveryStillPersistsSiblingStop(t *testing.T) {
	source := availabilityProduct(50)
	source.SKUs[0].PriceAmount = "25.00"
	source.SKUs = append(source.SKUs, upstream.UpstreamSKU{ID: 202, PriceAmount: "10.00", IsActive: false})
	svc, db, mapping, skuID := setupAvailabilityTest(t, func(w http.ResponseWriter, r *http.Request) { writeAvailabilityProduct(w, source) })
	if err := db.Model(&siteconnectiondomain.Connection{}).Where("id = ?", mapping.ConnectionID).Update("auto_sync_price", true).Error; err != nil {
		t.Fatal(err)
	}
	sibling := productdomain.ProductSKU{ProductID: mapping.LocalProductID, SKUCode: "SIBLING", IsActive: true}
	if err := db.Create(&sibling).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&mappingdomain.SKUMapping{ProductMappingID: mapping.ID, LocalSKUID: sibling.ID, UpstreamSKUID: 202, UpstreamIsActive: true, UpstreamStock: 10}).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.ReportUpstreamUnavailable(context.Background(), mapping.LocalProductID, skuID, "sku_unavailable"); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("price write failed")
	if err := db.Callback().Update().Before("gorm:update").Register("test:fail_sku_price", func(tx *gorm.DB) {
		if tx.Statement.Table == "product_skus" {
			tx.AddError(injected)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncProduct(mapping.ID); !errors.Is(err, injected) {
		t.Fatalf("sync error=%v", err)
	}
	for _, id := range []uint{skuID, sibling.ID} {
		got := loadAvailabilityState(t, db, mapping.ID, id)
		if got.stock.UpstreamIsActive || got.stock.UpstreamStock != 0 || !got.sku.IsActive {
			t.Fatalf("failed recovery must preserve both old and newly observed stops: %+v", got)
		}
	}
}

func TestPurchaseCheckDoesNotRestoreSiblingWithoutPriceSync(t *testing.T) {
	source := availabilityProduct(50)
	source.SKUs = append(source.SKUs, upstream.UpstreamSKU{ID: 202, PriceAmount: "25.00", IsActive: true, StockQuantity: 50})
	svc, db, mapping, skuID := setupAvailabilityTest(t, func(w http.ResponseWriter, r *http.Request) { writeAvailabilityProduct(w, source) })
	sibling := productdomain.ProductSKU{ProductID: mapping.LocalProductID, SKUCode: "SIBLING", IsActive: true}
	if err := db.Create(&sibling).Error; err != nil {
		t.Fatal(err)
	}
	sm := mappingdomain.SKUMapping{ProductMappingID: mapping.ID, LocalSKUID: sibling.ID, UpstreamSKUID: 202, UpstreamIsActive: true, UpstreamStock: 10}
	if err := db.Create(&sm).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.ReportUpstreamUnavailable(context.Background(), mapping.LocalProductID, sibling.ID, "sku_unavailable"); err != nil {
		t.Fatal(err)
	}
	if err := svc.CheckUpstreamPurchasable(context.Background(), []mappingcontract.PurchaseItem{{ProductID: mapping.LocalProductID, LocalSKUID: skuID, Quantity: 1}}); err != nil {
		t.Fatal(err)
	}
	got := loadAvailabilityState(t, db, mapping.ID, sibling.ID)
	if got.stock.UpstreamIsActive || got.stock.UpstreamStock != 0 {
		t.Fatalf("purchase check restored another SKU before its prices were synchronized: %+v", got)
	}
}

func TestRecoveryRequiresReadyAutomaticPricing(t *testing.T) {
	for _, scenario := range []string{"invalid_price", "category_unavailable", "manual_price"} {
		t.Run(scenario, func(t *testing.T) {
			source := availabilityProduct(50)
			source.CategoryID = 2
			if scenario == "invalid_price" {
				source.SKUs[0].PriceAmount = "invalid"
			}
			svc, db, mapping, skuID := setupAvailabilityTest(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/upstream/categories" {
					http.NotFound(w, r)
					return
				}
				writeAvailabilityProduct(w, source)
			})
			fields := map[string]interface{}{"auto_sync_price": scenario != "manual_price"}
			if scenario != "invalid_price" {
				fields["category_markups"] = jsonmap.JSON{"1": 50}
			}
			if err := db.Model(&siteconnectiondomain.Connection{}).Where("id = ?", mapping.ConnectionID).Updates(fields).Error; err != nil {
				t.Fatal(err)
			}
			if err := svc.ReportUpstreamUnavailable(context.Background(), mapping.LocalProductID, skuID, "sku_unavailable"); err != nil {
				t.Fatal(err)
			}
			err := svc.SyncProduct(mapping.ID)
			got := loadAvailabilityState(t, db, mapping.ID, skuID)
			if scenario == "manual_price" {
				if err != nil || !got.stock.UpstreamIsActive || got.sku.PriceAmount.String() != "10.00" {
					t.Fatalf("manual prices should permit recovery without repricing: state=%+v err=%v", got, err)
				}
			} else if !errors.Is(err, mappingcontract.ErrUpstreamCheckFailed) || got.stock.UpstreamIsActive || got.stock.UpstreamStock != 0 {
				t.Fatalf("automatic pricing not ready, state=%+v err=%v", got, err)
			}
		})
	}
}

func TestUnchangedAvailabilitySyncDoesNotEmitIncrementalProducts(t *testing.T) {
	for _, autoPrice := range []bool{false, true} {
		name := "manual_price"
		if autoPrice {
			name = "auto_price"
		}
		t.Run(name, func(t *testing.T) {
			source := availabilityProduct(50)
			source.ManualFormSchema = jsonmap.JSON{"fields": []interface{}{map[string]interface{}{"name": "account"}}}
			source.SKUs[0].SpecValues = jsonmap.JSON{"version": "one", "count": 1}
			source.WholesalePrices = productdomain.WholesalePriceTiers{{SKUID: 201, MinQuantity: 5, UnitPrice: money.FromDecimal(decimal.NewFromInt(8))}}
			svc, db, mapping, skuID := setupAvailabilityTest(t, func(w http.ResponseWriter, r *http.Request) { writeAvailabilityProduct(w, source) })
			if err := db.AutoMigrate(&cardsecretdomain.Secret{}); err != nil {
				t.Fatal(err)
			}
			if err := db.Model(&siteconnectiondomain.Connection{}).Where("id = ?", mapping.ConnectionID).Update("auto_sync_price", autoPrice).Error; err != nil {
				t.Fatal(err)
			}
			if err := svc.SyncProduct(mapping.ID); err != nil {
				t.Fatal(err)
			}
			before := loadAvailabilityState(t, db, mapping.ID, skuID)
			watermark := time.Now()
			if err := svc.SyncProduct(mapping.ID); err != nil {
				t.Fatal(err)
			}
			after := loadAvailabilityState(t, db, mapping.ID, skuID)
			store := productgormstore.NewProductStore(db)
			_, total, err := store.List(productcontract.ListFilter{UpdatedAfter: &watermark})
			if err != nil || total != 0 || !before.product.UpdatedAt.Equal(after.product.UpdatedAt) || !before.sku.UpdatedAt.Equal(after.sku.UpdatedAt) {
				t.Fatalf("unchanged sync emitted product: total=%d err=%v before=%+v after=%+v", total, err, before, after)
			}
			if !after.mapping.LastSyncedAt.After(*before.mapping.LastSyncedAt) || !after.stock.StockSyncedAt.After(*before.stock.StockSyncedAt) {
				t.Fatal("unchanged sync must still advance observation timestamps")
			}
			for _, change := range []string{"stock", "spec", "price", "form", "wholesale", "fulfillment", "category"} {
				watermark = time.Now()
				switch change {
				case "stock":
					source.SKUs[0].StockQuantity++
				case "spec":
					source.SKUs[0].SpecValues["version"] = "two"
				case "price":
					source.SKUs[0].PriceAmount = "20.00"
				case "form":
					source.ManualFormSchema["version"] = "two"
				case "wholesale":
					source.WholesalePrices[0].UnitPrice = money.FromDecimal(decimal.NewFromInt(7))
				case "fulfillment":
					source.FulfillmentType = constants.FulfillmentTypeAuto
				case "category":
					source.CategoryID = 9
				}
				if err := svc.SyncProduct(mapping.ID); err != nil {
					t.Fatal(err)
				}
				_, total, err = store.List(productcontract.ListFilter{UpdatedAfter: &watermark})
				want := int64(1)
				if change == "price" && !autoPrice {
					want = 0
				}
				if err != nil || total != want {
					t.Fatalf("%s change total=%d, want=%d err=%v", change, total, want, err)
				}
			}
			// 数据库将空值读作空对象，上游省略规格值时也不能形成永久脏写。
			source.SKUs[0].SpecValues = nil
			if err := svc.SyncProduct(mapping.ID); err != nil {
				t.Fatal(err)
			}
			watermark = time.Now()
			if err := svc.SyncProduct(mapping.ID); err != nil {
				t.Fatal(err)
			}
			_, total, err = store.List(productcontract.ListFilter{UpdatedAfter: &watermark})
			if err != nil || total != 0 {
				t.Fatalf("unchanged empty specs total=%d err=%v", total, err)
			}
		})
	}
}
