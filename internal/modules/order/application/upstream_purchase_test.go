package application

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dujiao-next/internal/constants"
	mappingcontract "github.com/dujiao-next/internal/modules/catalog/mapping/contract"
	mappingdomain "github.com/dujiao-next/internal/modules/catalog/mapping/domain"
	productdomain "github.com/dujiao-next/internal/modules/catalog/product/domain"
	fulfillmentdomain "github.com/dujiao-next/internal/modules/fulfillment/domain"
	ordercontract "github.com/dujiao-next/internal/modules/order/contract"
	orderdomain "github.com/dujiao-next/internal/modules/order/domain"
	ordergormstore "github.com/dujiao-next/internal/modules/order/infrastructure/gormstore"
)

type purchaseCheckerFunc func(context.Context, []mappingcontract.PurchaseItem) error

func (f purchaseCheckerFunc) CheckUpstreamPurchasable(ctx context.Context, items []mappingcontract.PurchaseItem) error {
	return f(ctx, items)
}

type purchaseEnabledQueue struct{ ordercontract.Queue }

func (purchaseEnabledQueue) Enabled() bool { return true }

func (purchaseEnabledQueue) EnqueueTimeoutCancel(uint, time.Duration) error { return nil }

func upstreamOrderFixture(t *testing.T, name string) wholesaleOrderFixture {
	t.Helper()
	fixture := setupWholesaleOrderFixture(t, name, nil, nil, nil)
	if err := fixture.db.Model(&productdomain.Product{}).Where("id = ?", fixture.product.ID).
		Update("fulfillment_type", constants.FulfillmentTypeUpstream).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.AutoMigrate(&mappingdomain.Mapping{}, &mappingdomain.SKUMapping{}); err != nil {
		t.Fatal(err)
	}
	mapping := mappingdomain.Mapping{LocalProductID: fixture.product.ID, ConnectionID: 10, UpstreamProductID: 100, IsActive: true}
	if err := fixture.db.Create(&mapping).Error; err != nil {
		t.Fatal(err)
	}
	if err := fixture.db.Create(&mappingdomain.SKUMapping{
		ProductMappingID: mapping.ID, LocalSKUID: fixture.sku.ID, UpstreamSKUID: 200, UpstreamIsActive: true, UpstreamStock: 20,
	}).Error; err != nil {
		t.Fatal(err)
	}
	fixture.svc.orderStore = ordergormstore.New(fixture.db, "upstream-order-test")
	return fixture
}

func TestUpstreamOrderPreviewDoesNotQueryProvider(t *testing.T) {
	fixture := upstreamOrderFixture(t, "preview_no_provider")
	calls := 0
	fixture.svc.SetUpstreamPurchaseChecker(purchaseCheckerFunc(func(context.Context, []mappingcontract.PurchaseItem) error {
		calls++
		return mappingcontract.ErrUpstreamProductNotFound
	}))
	_, err := fixture.svc.previewOrder(orderCreateParams{Items: []CreateOrderItem{{ProductID: fixture.product.ID, SKUID: fixture.sku.ID, Quantity: 1}}})
	if err != nil {
		t.Fatalf("local preview rejected: %v", err)
	}
	if calls != 0 {
		t.Fatalf("preview made %d provider checks", calls)
	}
}

func TestCreateUpstreamOrderFailsBeforePersistence(t *testing.T) {
	for _, checkErr := range []error{mappingcontract.ErrUpstreamProductNotFound, mappingcontract.ErrUpstreamStockInsufficient, mappingcontract.ErrUpstreamCheckFailed} {
		t.Run(checkErr.Error(), func(t *testing.T) {
			fixture := upstreamOrderFixture(t, "create_blocked")
			fixture.svc.queueClient = purchaseEnabledQueue{}
			calls := 0
			fixture.svc.SetUpstreamPurchaseChecker(purchaseCheckerFunc(func(_ context.Context, items []mappingcontract.PurchaseItem) error {
				calls++
				if len(items) != 1 || items[0].LocalSKUID != fixture.sku.ID || items[0].Quantity != 2 {
					t.Fatalf("unexpected purchase items: %+v", items)
				}
				return checkErr
			}))
			_, err := fixture.svc.CreateOrder(CreateOrderInput{UserID: 1, Items: []CreateOrderItem{{ProductID: fixture.product.ID, SKUID: fixture.sku.ID, Quantity: 2}}, SkipRiskControl: true})
			if !errors.Is(err, checkErr) || calls != 1 {
				t.Fatalf("create err=%v calls=%d", err, calls)
			}
		})
	}
}

func TestCreateUpstreamOrderRequiresChecker(t *testing.T) {
	fixture := upstreamOrderFixture(t, "create_checker_required")
	fixture.svc.queueClient = purchaseEnabledQueue{}
	_, err := fixture.svc.CreateOrder(CreateOrderInput{UserID: 1, Items: []CreateOrderItem{{ProductID: fixture.product.ID, SKUID: fixture.sku.ID, Quantity: 1}}, SkipRiskControl: true})
	if !errors.Is(err, mappingcontract.ErrUpstreamCheckFailed) {
		t.Fatalf("missing checker err=%v", err)
	}
}

func TestCreateUpstreamOrderRereadsStatusAfterProviderCheck(t *testing.T) {
	fixture := upstreamOrderFixture(t, "create_concurrent_stop")
	fixture.svc.queueClient = purchaseEnabledQueue{}
	fixture.svc.SetUpstreamPurchaseChecker(purchaseCheckerFunc(func(context.Context, []mappingcontract.PurchaseItem) error {
		return fixture.db.Model(&productdomain.Product{}).Where("id = ?", fixture.product.ID).Update("is_active", false).Error
	}))
	_, err := fixture.svc.CreateOrder(CreateOrderInput{UserID: 1, Items: []CreateOrderItem{{ProductID: fixture.product.ID, SKUID: fixture.sku.ID, Quantity: 1}}, SkipRiskControl: true})
	if !errors.Is(err, ErrProductNotAvailable) {
		t.Fatalf("concurrent stop err=%v", err)
	}
}

func TestCreateUpstreamOrderRejectsMappingStopAfterProviderCheck(t *testing.T) {
	fixture := upstreamOrderFixture(t, "create_concurrent_mapping_stop")
	fixture.svc.queueClient = purchaseEnabledQueue{}
	fixture.svc.SetUpstreamPurchaseChecker(purchaseCheckerFunc(func(context.Context, []mappingcontract.PurchaseItem) error {
		return fixture.db.Model(&mappingdomain.SKUMapping{}).Where("local_sku_id = ?", fixture.sku.ID).
			Update("upstream_is_active", false).Error
	}))
	_, err := fixture.svc.CreateOrder(CreateOrderInput{UserID: 1, Items: []CreateOrderItem{{ProductID: fixture.product.ID, SKUID: fixture.sku.ID, Quantity: 1}}, SkipRiskControl: true})
	if !errors.Is(err, mappingcontract.ErrUpstreamProductNotFound) {
		t.Fatalf("concurrent mapping stop err=%v", err)
	}
}

func TestUpstreamOrderPreviewDefaultsToOnlyEffectiveSKU(t *testing.T) {
	fixture := upstreamOrderFixture(t, "preview_only_effective_sku")
	stopped := productdomain.ProductSKU{ProductID: fixture.product.ID, SKUCode: "unavailable", IsActive: true}
	if err := fixture.db.Create(&stopped).Error; err != nil {
		t.Fatal(err)
	}
	preview, err := fixture.svc.previewOrder(orderCreateParams{Items: []CreateOrderItem{{ProductID: fixture.product.ID, Quantity: 1}}})
	if err != nil || len(preview.Items) != 1 || preview.Items[0].SKUID != fixture.sku.ID {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
}

func TestCreateUpstreamOrderWithAvailableMappedSKU(t *testing.T) {
	fixture := upstreamOrderFixture(t, "create_available_mapping")
	if err := fixture.db.AutoMigrate(&orderdomain.Order{}, &orderdomain.OrderItem{}, &fulfillmentdomain.Fulfillment{}); err != nil {
		t.Fatal(err)
	}
	fixture.svc.queueClient = purchaseEnabledQueue{}
	fixture.svc.SetUpstreamPurchaseChecker(purchaseCheckerFunc(func(_ context.Context, items []mappingcontract.PurchaseItem) error {
		if len(items) != 1 || items[0].ProductID != fixture.product.ID || items[0].LocalSKUID != fixture.sku.ID || items[0].Quantity != 2 {
			t.Fatalf("unexpected purchase items: %+v", items)
		}
		return nil
	}))
	order, err := fixture.svc.CreateOrder(CreateOrderInput{
		UserID: 1, Items: []CreateOrderItem{{ProductID: fixture.product.ID, Quantity: 2}}, SkipRiskControl: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if order == nil || order.ID == 0 || order.Status != constants.OrderStatusPendingPayment ||
		order.TotalAmount.StringFixed(2) != "200.00" || len(order.Children) != 1 || len(order.Children[0].Items) != 1 {
		t.Fatalf("unexpected order: %+v", order)
	}
	item := order.Children[0].Items[0]
	if item.SKUID != fixture.sku.ID || item.Quantity != 2 || item.FulfillmentType != constants.FulfillmentTypeUpstream {
		t.Fatalf("unexpected order item: %+v", item)
	}
}
