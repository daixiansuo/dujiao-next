package application

import (
	productdomain "github.com/dujiao-next/internal/modules/catalog/product/domain"
	settingsapp "github.com/dujiao-next/internal/modules/settings/application"

	"github.com/dujiao-next/internal/constants"
)

func resolveSiteCurrency(settingService *settingsapp.Service) string {
	if settingService == nil {
		return constants.SiteCurrencyDefault
	}
	currency, err := settingService.GetSiteCurrency(constants.SiteCurrencyDefault)
	if err != nil {
		return constants.SiteCurrencyDefault
	}
	return currency
}

// ResolvePaymentExpireMinutes 解析订单与支付共同使用的付款超时时间。
func ResolvePaymentExpireMinutes(settingService *settingsapp.Service, defaultMinutes int) int {
	if defaultMinutes <= 0 {
		defaultMinutes = 15
	}
	if settingService == nil {
		return defaultMinutes
	}
	minutes, err := settingService.GetOrderPaymentExpireMinutes(defaultMinutes)
	if err != nil || minutes <= 0 {
		return defaultMinutes
	}
	return minutes
}

func (s *OrderService) resolveProductOrderSKU(product *productdomain.Product, rawSKUID uint) (*productdomain.ProductSKU, error) {
	if product == nil || product.ID == 0 {
		return nil, ErrProductNotAvailable
	}
	if s.productSKURepo == nil {
		return nil, ErrProductSKUInvalid
	}
	if rawSKUID > 0 {
		sku, err := s.productSKURepo.GetByID(rawSKUID)
		if err != nil {
			return nil, err
		}
		if sku == nil || sku.ProductID != product.ID || !sku.IsActive {
			return nil, ErrProductSKUInvalid
		}
		return sku, nil
	}

	var activeSKUs []productdomain.ProductSKU
	if product.FulfillmentType == constants.FulfillmentTypeUpstream {
		// 省略规格 ID 时，按公开目录的有效规格选择，避免把上游停售规格计入默认选择。
		effective, err := s.productRepo.GetBySlug(product.Slug, true)
		if err != nil {
			return nil, err
		}
		if effective == nil || effective.ID != product.ID {
			return nil, ErrProductNotAvailable
		}
		activeSKUs = effective.SKUs
	} else {
		skus, err := s.productSKURepo.ListByProduct(product.ID, true)
		if err != nil {
			return nil, err
		}
		activeSKUs = skus
	}
	if len(activeSKUs) == 1 {
		return &activeSKUs[0], nil
	}
	if len(activeSKUs) == 0 {
		return nil, ErrProductSKUInvalid
	}
	return nil, ErrProductSKURequired
}
