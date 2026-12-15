package analytics

// Store 为两个分析视图提供只读查询。
type Store interface {
	CustomerStore
	RiskStore
}

type Service struct{ store Store }

func NewService(store Store) *Service { return &Service{store: store} }
