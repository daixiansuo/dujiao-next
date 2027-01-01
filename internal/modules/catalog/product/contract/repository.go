package productcontract

import (
	"time"

	productdomain "github.com/dujiao-next/internal/modules/catalog/product/domain"
)

// ListFilter 描述 Catalog 商品列表的持久化筛选条件。
//
// IsActive 与 OnlyActive 都是上架状态条件，分工不同：OnlyActive 是公开侧强制的
// 「必须上架」开关；IsActive 是后台可选的三态筛选，nil 不限、true 仅已上架、false 仅已下架。
type ListFilter struct {
	ProductID          uint
	ImportBatchID      string
	Page               int
	PageSize           int
	CategoryID         string
	CategoryIDs        []uint
	ExcludeProductIDs  []uint
	Search             string
	FulfillmentType    string
	StockStatus        string
	HasWholesalePrices *bool
	LowStockThreshold  int
	OnlyActive         bool
	IsActive           *bool
	WithCategory       bool
	UpdatedAfter       *time.Time
}

// ImportBatchSummary counts original members, including products subsequently soft deleted.
type ImportBatchSummary struct {
	ID           string `json:"id"`
	CreatedCount int64  `json:"created_count"`
	DeletedCount int64  `json:"deleted_count"`
}

type ImportBatchOption struct {
	ID           string    `json:"id"`
	CreatedAt    time.Time `json:"created_at"`
	CreatedCount int64     `json:"created_count"`
}

// Repository 定义商品领域需要的持久化能力；事务适配保留在 GORM Store。
type Repository interface {
	ListImportBatches(prefix string, page, pageSize int) ([]ImportBatchOption, int64, error)
	ResolveImportBatch(batchID string, categoryIDs []uint) (ImportBatchSummary, error)
	List(filter ListFilter) ([]productdomain.Product, int64, error)
	GetBySlug(slug string, onlyActive bool) (*productdomain.Product, error)
	GetByID(id string) (*productdomain.Product, error)
	GetAdminByID(id string) (*productdomain.Product, error)
	ListByIDs(ids []uint) ([]productdomain.Product, error)
	Create(item *productdomain.Product) error
	Update(item *productdomain.Product) error
	Delete(id string) error
	CountBySlug(slug string, excludeID *string) (int64, error)
	ReserveManualStock(productID uint, quantity int) (int64, error)
	ReleaseManualStock(productID uint, quantity int) (int64, error)
	ConsumeManualStock(productID uint, quantity int) (int64, error)
	QuickUpdate(id string, fields map[string]interface{}) error
}

// SKURepository 定义商品 SKU 领域需要的持久化能力。
type SKURepository interface {
	ListByProduct(productID uint, onlyActive bool) ([]productdomain.ProductSKU, error)
	GetByID(id uint) (*productdomain.ProductSKU, error)
	GetByProductAndCode(productID uint, skuCode string) (*productdomain.ProductSKU, error)
	ListByIDs(ids []uint) ([]productdomain.ProductSKU, error)
	Create(item *productdomain.ProductSKU) error
	CreateBatch(items []productdomain.ProductSKU) error
	Update(item *productdomain.ProductSKU) error
	Delete(id uint) error
	DeleteByProduct(productID uint) error
	PurgeSoftDeletedByProductAndCode(productID uint, skuCode string) error
	ReserveManualStock(skuID uint, quantity int) (int64, error)
	ReleaseManualStock(skuID uint, quantity int) (int64, error)
	ConsumeManualStock(skuID uint, quantity int) (int64, error)
}

// SKUSyncFields 标记本次同步确实变化的字段，避免从旧快照回写未参与同步的售价或规格。
type SKUSyncFields struct {
	Specification bool
	Cost          bool
	Price         bool
}
