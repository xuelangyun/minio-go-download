package disk

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"minio-downloader/internal/model"
	"minio-downloader/internal/sqlite"
)

// Manager 跨平台磁盘探测、身份绑定、健康检查、实时 IO 采样与顺序写测速管理器。
type Manager struct {
	store *sqlite.Store
	ioMon *IOMonitor
}

// NewManager 创建跨平台磁盘管理器。
func NewManager(store *sqlite.Store) *Manager {
	return &Manager{
		store: store,
		ioMon: NewIOMonitor(),
	}
}

// ScanVolumes 扫描当前 OS 挂载卷，读取 .minio_dl_disk.json 并自动重绑漂移的盘符/挂载点。
func (m *Manager) ScanVolumes(ctx context.Context) ([]model.DetectedVolume, error) {
	vols, err := DetectOSVolumes()
	if err != nil {
		return nil, err
	}
	registered, err := m.store.ListRegisteredDisks(ctx)
	if err != nil {
		return nil, err
	}
	regMap := make(map[string]model.RegisteredDisk, len(registered))
	for _, d := range registered {
		regMap[d.DiskUUID] = d
	}

	for i := range vols {
		v := &vols[i]
		if v.IsSystemDisk || v.IsReadOnly {
			continue
		}
		id, err := ReadIdentityFile(v.MountPoint)
		if err != nil || id == nil {
			continue
		}
		v.Identity = id
		if reg, ok := regMap[id.DiskUUID]; ok {
			v.RegisteredUUID = reg.DiskUUID
			// 检测到盘符或挂载点发生漂移，自动重绑到最新挂载点
			if !strings.EqualFold(filepath.Clean(reg.MountPoint), filepath.Clean(v.MountPoint)) {
				if uErr := m.store.UpdateDiskMountPoint(ctx, reg.DiskUUID, v.MountPoint); uErr == nil {
					v.AutoRebound = true
				}
			}
		}
	}
	return vols, nil
}

// ListRegisteredDisks 列出已注册 SSD 台账并附带实时在线状态、身份校验与可用空间水位。
func (m *Manager) ListRegisteredDisks(ctx context.Context) ([]model.RegisteredDiskView, error) {
	// 先做一次自动盘符重绑扫描（出错不影响展示台账）
	_, _ = m.ScanVolumes(ctx)

	disks, err := m.store.ListRegisteredDisks(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]model.RegisteredDiskView, 0, len(disks))
	for _, d := range disks {
		out = append(out, m.inspectRegisteredDisk(d))
	}
	return out, nil
}

// GetRegisteredDiskView 获取单块已注册磁盘的实时在线视图。
func (m *Manager) GetRegisteredDiskView(ctx context.Context, diskUUID string) (model.RegisteredDiskView, bool, error) {
	d, ok, err := m.store.GetRegisteredDisk(ctx, diskUUID)
	if err != nil || !ok {
		return model.RegisteredDiskView{}, ok, err
	}
	return m.inspectRegisteredDisk(d), true, nil
}

// LocateDiskByUUID 遍历所有 OS 挂载点查找指定 disk_uuid（用于掉盘等待重连状态机每秒探测）。
func (m *Manager) LocateDiskByUUID(ctx context.Context, diskUUID string) (mountPoint string, dataRoot string, found bool) {
	reg, ok, err := m.store.GetRegisteredDisk(ctx, diskUUID)
	if err != nil || !ok {
		return "", "", false
	}

	// 1. 先尝试原挂载点（兼容手动注册的目录路径）
	if id, err := ReadIdentityFile(reg.MountPoint); err == nil && id != nil && id.DiskUUID == diskUUID {
		if _, sErr := GetDiskSpace(reg.MountPoint); sErr == nil {
			return reg.MountPoint, BuildDataRoot(reg.MountPoint, reg.DataSubdir), true
		}
	}

	// 2. 遍历 OS 全部挂载卷匹配身份文件（自动解决 Windows 重插盘符变化）
	vols, err := DetectOSVolumes()
	if err != nil {
		return "", "", false
	}
	for _, v := range vols {
		if v.IsSystemDisk || v.IsReadOnly {
			continue
		}
		id, err := ReadIdentityFile(v.MountPoint)
		if err == nil && id != nil && id.DiskUUID == diskUUID {
			_ = m.store.UpdateDiskMountPoint(ctx, diskUUID, v.MountPoint)
			return v.MountPoint, BuildDataRoot(v.MountPoint, reg.DataSubdir), true
		}
	}
	return "", "", false
}

// RegisterDisk 注册挂载盘或手动目录，并在目标根目录原子写入 .minio_dl_disk.json。
func (m *Manager) RegisterDisk(ctx context.Context, req model.RegisterDiskRequest) (model.RegisteredDiskView, error) {
	mp := strings.TrimSpace(req.MountPoint)
	if mp == "" {
		return model.RegisteredDiskView{}, fmt.Errorf("挂载点或目录路径不能为空")
	}
	if isSys, reason := IsProtectedSystemPath(mp); isSys {
		return model.RegisteredDiskView{}, fmt.Errorf("拒绝注册受保护系统路径: %s", reason)
	}
	if st, err := os.Stat(ToOSSafePath(mp)); err != nil {
		return model.RegisteredDiskView{}, fmt.Errorf("目标路径不可访问(%s): %w", mp, err)
	} else if !st.IsDir() {
		return model.RegisteredDiskView{}, fmt.Errorf("目标路径不是目录: %s", mp)
	}

	label := strings.TrimSpace(req.Label)
	if label == "" {
		label = filepath.Base(mp)
		if label == "" || label == "." || label == `\` || label == "/" {
			label = mp
		}
	}
	dataSubdir := SanitizePathSegment(req.DataSubdir, 64)
	if dataSubdir == "" {
		dataSubdir = "minio_data"
	}
	reserveBytes := req.ReserveBytes
	if reserveBytes < 0 {
		reserveBytes = 5 * 1024 * 1024 * 1024
	}
	maxConc := req.MaxConcurrency
	if maxConc < 1 {
		if DetectMediaType(mp) == MediaTypeHDD {
			maxConc = 1
		} else {
			maxConc = 4
		}
	} else if maxConc > 16 {
		maxConc = 16
	}

	// 检查是否已存在 .minio_dl_disk.json 防误覆盖
	existingID, err := ReadIdentityFile(mp)
	if err != nil {
		return model.RegisteredDiskView{}, err
	}

	diskUUID := ""
	createdAt := time.Now().Format(time.RFC3339)
	if existingID != nil {
		if _, existsInDB, _ := m.store.GetRegisteredDisk(ctx, existingID.DiskUUID); existsInDB && !req.ForceOverwriteIdentity {
			// 复用已有 UUID 更新台账
			diskUUID = existingID.DiskUUID
			if existingID.CreatedAt != "" {
				createdAt = existingID.CreatedAt
			}
		} else if !req.ForceOverwriteIdentity {
			// 盘上已有其他 UUID 且未确认覆盖，提示用户
			diskUUID = existingID.DiskUUID
			if existingID.CreatedAt != "" {
				createdAt = existingID.CreatedAt
			}
		}
	}
	if diskUUID == "" {
		diskUUID = uuid.NewString()
	}

	identity := model.DiskIdentityFile{
		DiskUUID:     diskUUID,
		Label:        label,
		DataSubdir:   dataSubdir,
		CreatedAt:    createdAt,
		AppSignature: AppSignature,
	}
	if err := WriteIdentityFile(mp, identity); err != nil {
		return model.RegisteredDiskView{}, err
	}

	dataRoot := BuildDataRoot(mp, dataSubdir)
	if err := os.MkdirAll(ToOSSafePath(dataRoot), 0o755); err != nil {
		return model.RegisteredDiskView{}, fmt.Errorf("创建盘内数据目录失败(%s): %w", dataRoot, err)
	}

	diskRec := model.RegisteredDisk{
		DiskUUID:       diskUUID,
		Label:          label,
		MountPoint:     mp,
		DataSubdir:     dataSubdir,
		ReserveBytes:   reserveBytes,
		MaxConcurrency: maxConc,
		Enabled:        req.Enabled,
		CreatedAt:      createdAt,
	}
	if err := m.store.UpsertRegisteredDisk(ctx, diskRec); err != nil {
		return model.RegisteredDiskView{}, err
	}
	return m.inspectRegisteredDisk(diskRec), nil
}

// UpdateDisk 更新磁盘备注、数据子目录、预留空间、并发流数及启用状态。
func (m *Manager) UpdateDisk(ctx context.Context, diskUUID string, req model.UpdateDiskRequest) (model.RegisteredDiskView, error) {
	cur, ok, err := m.store.GetRegisteredDisk(ctx, diskUUID)
	if err != nil {
		return model.RegisteredDiskView{}, err
	}
	if !ok {
		return model.RegisteredDiskView{}, fmt.Errorf("磁盘不存在: %s", diskUUID)
	}

	if lbl := strings.TrimSpace(req.Label); lbl != "" {
		cur.Label = lbl
	}
	if sub := SanitizePathSegment(req.DataSubdir, 64); sub != "" {
		cur.DataSubdir = sub
	}
	if req.ReserveBytes >= 0 {
		cur.ReserveBytes = req.ReserveBytes
	}
	if req.MaxConcurrency >= 1 && req.MaxConcurrency <= 16 {
		cur.MaxConcurrency = req.MaxConcurrency
	}
	cur.Enabled = req.Enabled

	if err := m.store.UpsertRegisteredDisk(ctx, cur); err != nil {
		return model.RegisteredDiskView{}, err
	}

	// 若磁盘当前在线，同步更新根目录身份文件的 label/data_subdir
	if _, sErr := GetDiskSpace(cur.MountPoint); sErr == nil {
		_ = WriteIdentityFile(cur.MountPoint, model.DiskIdentityFile{
			DiskUUID:     cur.DiskUUID,
			Label:        cur.Label,
			DataSubdir:   cur.DataSubdir,
			CreatedAt:    cur.CreatedAt,
			AppSignature: AppSignature,
		})
	}
	return m.inspectRegisteredDisk(cur), nil
}

// DeleteDisk 从 SQLite 台账中删除磁盘记录（不触碰盘内数据）。
func (m *Manager) DeleteDisk(ctx context.Context, diskUUID string) error {
	return m.store.DeleteRegisteredDisk(ctx, diskUUID)
}

// BuildDataRoot 组装盘内数据根目录 <mount_point>/<data_subdir>。
func BuildDataRoot(mountPoint, dataSubdir string) string {
	sub := SanitizePathSegment(dataSubdir, 64)
	if sub == "" {
		sub = "minio_data"
	}
	return filepath.Join(mountPoint, sub)
}

func (m *Manager) inspectRegisteredDisk(d model.RegisteredDisk) model.RegisteredDiskView {
	view := model.RegisteredDiskView{
		RegisteredDisk: d,
		DataRoot:       BuildDataRoot(d.MountPoint, d.DataSubdir),
	}
	if isSys, reason := IsProtectedSystemPath(d.MountPoint); isSys {
		view.IsSystemDisk = true
		view.OfflineReason = reason
		return view
	}
	space, err := GetDiskSpace(d.MountPoint)
	if err != nil {
		view.Online = false
		view.OfflineReason = fmt.Sprintf("挂载点离线或不可访问: %v", err)
		return view
	}
	view.TotalBytes = space.TotalBytes
	view.FreeBytes = space.FreeBytes
	view.MediaType = DetectMediaType(d.MountPoint)
	if m.ioMon != nil {
		view.IO = m.ioMon.Sample("diskmgr:"+d.DiskUUID, d.MountPoint, time.Now())
	}
	usable := space.FreeBytes - d.ReserveBytes
	if usable < 0 {
		usable = 0
	}
	view.UsableBytes = usable

	id, err := ReadIdentityFile(d.MountPoint)
	if err != nil || id == nil {
		view.Online = false
		view.IdentityValid = false
		view.OfflineReason = "缺少 .minio_dl_disk.json 身份文件"
		return view
	}
	if id.DiskUUID != d.DiskUUID {
		view.Online = false
		view.IdentityValid = false
		view.OfflineReason = fmt.Sprintf("盘根身份 UUID 不匹配(期望 %s，实际 %s)", d.DiskUUID, id.DiskUUID)
		return view
	}
	view.IdentityValid = true
	view.Online = true
	return view
}
