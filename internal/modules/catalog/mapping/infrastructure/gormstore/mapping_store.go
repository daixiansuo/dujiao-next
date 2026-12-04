package gormstore

import (
	"errors"
	"fmt"
	"time"

	mappingcontract "github.com/dujiao-next/internal/modules/catalog/mapping/contract"
	mappingdomain "github.com/dujiao-next/internal/modules/catalog/mapping/domain"
	"github.com/dujiao-next/internal/persistence/gormutil"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// MappingStore 是 Catalog 上游映射端口的 GORM 实现。
type MappingStore struct {
	db *gorm.DB
}

var _ mappingcontract.MappingRepository = (*MappingStore)(nil)

func NewMappingStore(db *gorm.DB) *MappingStore {
	return &MappingStore{db: db}
}

// WithTx 绑定事务
func (r *MappingStore) WithTx(tx *gorm.DB) *MappingStore {
	if tx == nil {
		return r
	}
	return NewMappingStore(tx)
}

// BindTx 将事务内 store 暴露为导入用例所需的窄写入端口。
func (r *MappingStore) BindTx(tx *gorm.DB) mappingcontract.MappingRepository {
	return r.WithTx(tx)
}

func (r *MappingStore) GetByID(id uint) (*mappingdomain.Mapping, error) {
	var m mappingdomain.Mapping
	if err := r.db.Where("product_mappings.deleted_at IS NULL").Preload("Connection", "deleted_at IS NULL").Preload("Product", "deleted_at IS NULL").First(&m, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &m, nil
}

func (r *MappingStore) GetByLocalProductID(productID uint) (*mappingdomain.Mapping, error) {
	var m mappingdomain.Mapping
	if err := r.db.Where("deleted_at IS NULL AND local_product_id = ?", productID).First(&m).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &m, nil
}

func (r *MappingStore) GetByConnectionAndUpstreamID(connectionID, upstreamProductID uint) (*mappingdomain.Mapping, error) {
	var m mappingdomain.Mapping
	if err := r.db.Where("deleted_at IS NULL AND connection_id = ? AND upstream_product_id = ?", connectionID, upstreamProductID).First(&m).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &m, nil
}

// CheckImportAvailable serializes the final membership check against competing imports.
// PostgreSQL locks the connection row; SQLite uses its single transaction writer.
func (r *MappingStore) CheckImportAvailable(connectionID, upstreamProductID uint) error {
	var row struct{ ID uint }
	if err := r.db.Table("site_connections").Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id = ? AND deleted_at IS NULL", connectionID).Take(&row).Error; err != nil {
		return err
	}
	existing, err := r.GetByConnectionAndUpstreamID(connectionID, upstreamProductID)
	if err != nil {
		return err
	}
	if existing != nil {
		return mappingcontract.ErrMappingAlreadyExists
	}
	return nil
}

func (r *MappingStore) Create(mapping *mappingdomain.Mapping) error {
	return r.db.Create(mapping).Error
}

// SetEnabled 只修改映射开关，并将实际变化通知下游的增量同步。
func (r *MappingStore) SetEnabled(id uint, enabled bool) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		mapping, err := r.WithTx(tx).GetByIDForUpdate(id)
		if err != nil {
			return err
		}
		if mapping == nil {
			return mappingcontract.ErrMappingNotFound
		}
		if mapping.IsActive == enabled {
			return nil
		}
		if err := tx.Model(&mappingdomain.Mapping{}).Where("id = ?", id).Update("is_active", enabled).Error; err != nil {
			return err
		}
		return tx.Table("products").Where("id = ? AND deleted_at IS NULL", mapping.LocalProductID).
			UpdateColumn("updated_at", time.Now()).Error
	})
}

// UpdateUpstreamCategoryID 只写 upstream_category_id 一列，供回填旧映射使用。
func (r *MappingStore) UpdateUpstreamCategoryID(id uint, upstreamCategoryID uint) error {
	return r.db.Model(&mappingdomain.Mapping{}).
		Where("id = ? AND deleted_at IS NULL", id).
		UpdateColumn("upstream_category_id", upstreamCategoryID).Error
}

func (r *MappingStore) Delete(id uint) error {
	return r.db.Model(&mappingdomain.Mapping{}).
		Where("id = ? AND deleted_at IS NULL", id).
		Update("deleted_at", time.Now()).Error
}

// DeleteByLocalProduct 删除指定本地商品的所有映射及其 SKU 映射
func (r *MappingStore) DeleteByLocalProduct(productID uint) error {
	// 先删除关联的 SKU 映射
	if err := r.db.Where("product_mapping_id IN (?)",
		r.db.Model(&mappingdomain.Mapping{}).Select("id").Where("deleted_at IS NULL AND local_product_id = ?", productID),
	).Where("deleted_at IS NULL").Model(&mappingdomain.SKUMapping{}).Update("deleted_at", time.Now()).Error; err != nil {
		return err
	}
	return r.db.Model(&mappingdomain.Mapping{}).
		Where("deleted_at IS NULL AND local_product_id = ?", productID).
		Update("deleted_at", time.Now()).Error
}

func (r *MappingStore) List(filter mappingcontract.ListFilter) ([]mappingdomain.Mapping, int64, error) {
	var mappings []mappingdomain.Mapping
	var total int64

	q := r.db.Model(&mappingdomain.Mapping{}).Where("product_mappings.deleted_at IS NULL")
	if filter.ProductID > 0 {
		q = q.Where("product_mappings.local_product_id = ?", filter.ProductID)
	}
	if filter.ImportBatchID != "" {
		q = q.Where("product_mappings.local_product_id IN (SELECT id FROM products WHERE deleted_at IS NULL AND import_batch_id = ?)", filter.ImportBatchID)
	}
	if filter.ConnectionID > 0 {
		q = q.Where("connection_id = ?", filter.ConnectionID)
	}
	if len(filter.CategoryIDs) > 0 {
		q = q.Where(
			"product_mappings.local_product_id IN (SELECT id FROM products WHERE deleted_at IS NULL AND category_id IN ?)",
			filter.CategoryIDs,
		)
	} else if filter.CategoryID > 0 {
		q = q.Where(
			"product_mappings.local_product_id IN (SELECT id FROM products WHERE deleted_at IS NULL AND category_id = ?)",
			filter.CategoryID,
		)
	}
	if filter.UpstreamStatus != "" {
		q = q.Where("upstream_status = ?", filter.UpstreamStatus)
	}
	if filter.ProductStatus == "active" {
		q = q.Where("product_mappings.is_active = ?", true)
	} else if filter.ProductStatus == "inactive" {
		q = q.Where("product_mappings.is_active = ?", false)
	}
	if filter.Search != "" {
		like := "%" + filter.Search + "%"
		condition, argCount := gormutil.BuildLocalizedLikeCondition(r.db, nil, []string{"title_json"})
		q = q.Where(
			"product_mappings.local_product_id IN (SELECT id FROM products WHERE deleted_at IS NULL AND ("+condition+"))",
			gormutil.RepeatLikeArgs(like, argCount)...,
		)
	}

	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	q = q.
		Preload("Connection", "deleted_at IS NULL").
		Preload("Product", "deleted_at IS NULL").
		Preload("Product.SKUs", "deleted_at IS NULL").
		Order("created_at DESC")
	if filter.Page > 0 && filter.PageSize > 0 {
		q = q.Offset((filter.Page - 1) * filter.PageSize).Limit(filter.PageSize)
	}

	if err := q.Find(&mappings).Error; err != nil {
		return nil, 0, err
	}

	return mappings, total, nil
}

func (r *MappingStore) ListActiveByConnection(connectionID uint) ([]mappingdomain.Mapping, error) {
	var mappings []mappingdomain.Mapping
	if err := r.db.Where("deleted_at IS NULL AND connection_id = ? AND is_active = ?", connectionID, true).Find(&mappings).Error; err != nil {
		return nil, err
	}
	return mappings, nil
}

func (r *MappingStore) ListAllActive() ([]mappingdomain.Mapping, error) {
	var mappings []mappingdomain.Mapping
	if err := r.db.Where("deleted_at IS NULL AND is_active = ?", true).Preload("Connection", "deleted_at IS NULL").Find(&mappings).Error; err != nil {
		return nil, err
	}
	return mappings, nil
}

func (r *MappingStore) ListByLocalProductIDs(productIDs []uint) ([]mappingdomain.Mapping, error) {
	if len(productIDs) == 0 {
		return nil, nil
	}
	var mappings []mappingdomain.Mapping
	if err := r.db.Where("deleted_at IS NULL AND local_product_id IN ?", productIDs).Find(&mappings).Error; err != nil {
		return nil, err
	}
	return mappings, nil
}

func (r *MappingStore) ListUpstreamIDsByConnection(connectionID uint) ([]uint, error) {
	var ids []uint
	if err := r.db.Model(&mappingdomain.Mapping{}).
		Where("deleted_at IS NULL AND connection_id = ?", connectionID).
		Pluck("upstream_product_id", &ids).Error; err != nil {
		return nil, err
	}
	return ids, nil
}

// UpdateSyncState 保留同步开关，旧快照不能覆盖较新的同步或采购拒绝结果。
func (r *MappingStore) UpdateSyncState(id uint, status string, at time.Time) error {
	result := r.db.Model(&mappingdomain.Mapping{}).
		Where("id = ? AND deleted_at IS NULL AND (last_synced_at IS NULL OR last_synced_at <= ?)", id, at).
		Updates(map[string]interface{}{"upstream_status": status, "last_synced_at": at})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return fmt.Errorf("mapping %d has newer state or no longer exists", id)
	}
	return nil
}

// UpdateSyncMetadata 仅更新上游元信息，避免旧快照覆盖并发停售与映射开关。
func (r *MappingStore) UpdateSyncMetadata(id uint, categoryID uint, fulfillment string) error {
	return r.db.Model(&mappingdomain.Mapping{}).
		Where("id = ? AND deleted_at IS NULL", id).
		Updates(map[string]interface{}{
			"upstream_category_id":      categoryID,
			"upstream_fulfillment_type": fulfillment,
		}).Error
}

// GetByIDForUpdate 在事务内先锁映射，保持与同步、停售相同的锁顺序。
// 不预加载关联，SQLite 由单写事务串行，PostgreSQL 使用行锁。
func (r *MappingStore) GetByIDForUpdate(id uint) (*mappingdomain.Mapping, error) {
	var mapping mappingdomain.Mapping
	err := r.db.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id = ? AND deleted_at IS NULL", id).First(&mapping).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &mapping, err
}
