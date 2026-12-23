package manifest

import (
	"context"
	"fmt"
	"strings"

	"minio-downloader/internal/model"
	"minio-downloader/internal/sqlite"
)

// Service 管理 SQLite 数据集清单快照（支持 1:N 复用到多个下载批次）。
type Service struct {
	store *sqlite.Store
}

// NewService 创建数据集清单服务。
func NewService(store *sqlite.Store) *Service {
	return &Service{store: store}
}

// List 分页查询已保存的数据集清单快照。
func (s *Service) List(ctx context.Context, page, pageSize int, keyword string) (model.PageResult[model.ManifestSummary], error) {
	return s.store.ListManifests(ctx, page, pageSize, keyword)
}

// Detail 获取清单详情与 task_group 分布汇总。
func (s *Service) Detail(ctx context.Context, manifestID string) (model.ManifestDetail, error) {
	return s.store.GetManifestDetail(ctx, manifestID)
}

// ListItems 分页查询清单内明细记录。
func (s *Service) ListItems(ctx context.Context, manifestID, taskGroup, keyword string, page, pageSize int) (model.PageResult[model.ManifestItem], error) {
	return s.store.ListManifestItems(ctx, manifestID, taskGroup, keyword, page, pageSize)
}

// GetGroupPlanStats 按 task_group 聚合查询清单分组汇总（供快速分盘预演与批量建批次使用）。
func (s *Service) GetGroupPlanStats(ctx context.Context, manifestID string) ([]model.ManifestGroupPlanStat, error) {
	return s.store.GetManifestGroupPlanStats(ctx, manifestID)
}

// GetGroupItemsLite 按需加载单个需拆分组的轻量 (id, expected_size) 列表。
func (s *Service) GetGroupItemsLite(ctx context.Context, manifestID, taskGroup string) ([]model.ManifestItemLite, error) {
	return s.store.GetManifestGroupItemsLite(ctx, manifestID, taskGroup)
}

// GetAllItems 获取清单全量明细（供兼容路径与测试使用）。
func (s *Service) GetAllItems(ctx context.Context, manifestID string) ([]model.ManifestItem, error) {
	return s.store.GetAllManifestItems(ctx, manifestID)
}

// Update 更新清单名称和备注。
func (s *Service) Update(ctx context.Context, manifestID string, req model.UpdateManifestRequest) (model.ManifestSummary, error) {
	if strings.TrimSpace(req.Name) == "" {
		return model.ManifestSummary{}, fmt.Errorf("清单名称不能为空")
	}
	return s.store.UpdateManifest(ctx, manifestID, req)
}

// Delete 删除指定清单（若存在运行中下载批次则拒绝）。
func (s *Service) Delete(ctx context.Context, manifestID string) error {
	return s.store.DeleteManifest(ctx, manifestID)
}
