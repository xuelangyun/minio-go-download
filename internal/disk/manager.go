package disk

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"minio-downloader/internal/model"
	"minio-downloader/internal/sqlite"
)

// cachedWriteTuning 按挂载点路径与 st_dev 设备号缓存自动调优结果，避免 2 秒轮询重复系统调用。
type cachedWriteTuning struct {
	devID  uint64
	result model.DiskWriteTuning
}

// Manager 跨平台磁盘探测、身份绑定、健康检查、实时 IO 采样与顺序写测速管理器。
type Manager struct {
	store *sqlite.Store
	ioMon *IOMonitor

	hookMu         sync.RWMutex
	onLabelSynced  func(diskUUID, newLabel string)
	tuningProvider func() model.DownloadTuningConfig

	tuneMu     sync.RWMutex
	tunedCache map[string]cachedWriteTuning
}

// NewManager 创建跨平台磁盘管理器。
func NewManager(store *sqlite.Store) *Manager {
	return &Manager{
		store:      store,
		ioMon:      NewIOMonitor(),
		tunedCache: make(map[string]cachedWriteTuning),
	}
}

// SetTuningProvider 注册全局下载调优配置读取函数，用于新盘注册时动态匹配最优默认并发。
func (m *Manager) SetTuningProvider(fn func() model.DownloadTuningConfig) {
	m.hookMu.Lock()
	m.tuningProvider = fn
	m.hookMu.Unlock()
}

func (m *Manager) currentTuning() model.DownloadTuningConfig {
	m.hookMu.RLock()
	fn := m.tuningProvider
	m.hookMu.RUnlock()
	if fn != nil {
		return fn()
	}
	return model.DownloadTuningConfig{
		DefaultDiskConcurrency: 4,
		SerialWriteMode:        model.SerialWriteModeAuto,
	}
}

// OptimizeMountWriteParams 立即执行指定挂载点的挂载参数与块层队列调优并刷新内存缓存。
func (m *Manager) OptimizeMountWriteParams(mountPoint string) model.DiskWriteTuning {
	cleanMP := filepath.Clean(strings.TrimSpace(mountPoint))
	wt := OptimizeDiskWriteParams(cleanMP)
	devID, _ := GetMountDeviceID(cleanMP)
	m.tuneMu.Lock()
	if m.tunedCache == nil {
		m.tunedCache = make(map[string]cachedWriteTuning)
	}
	m.tunedCache[cleanMP] = cachedWriteTuning{
		devID:  devID,
		result: wt,
	}
	m.tuneMu.Unlock()
	if wt.Applied {
		log.Printf("磁盘写入参数自动优化 [%s]: dev=%s media=%s bus=%s fs=%s opts=%s applied=%v",
			cleanMP, wt.DeviceName, wt.MediaType, wt.BusType, wt.FileSystem, wt.MountOpts, wt.AppliedList)
	}
	return wt
}

// EnsureMountWriteOptimized 按 (挂载点, st_dev) 幂等确保目标盘已完成写入参数自动调优，命中缓存零重复开销。
func (m *Manager) EnsureMountWriteOptimized(mountPoint string) model.DiskWriteTuning {
	cleanMP := filepath.Clean(strings.TrimSpace(mountPoint))
	if cleanMP == "" {
		return model.DiskWriteTuning{}
	}
	devID, _ := GetMountDeviceID(cleanMP)
	m.tuneMu.RLock()
	cached, ok := m.tunedCache[cleanMP]
	m.tuneMu.RUnlock()
	if ok && cached.devID == devID {
		return cached.result
	}
	return m.OptimizeMountWriteParams(cleanMP)
}

func (m *Manager) lookupCachedWriteTuning(mountPoint string) *model.DiskWriteTuning {
	cleanMP := filepath.Clean(strings.TrimSpace(mountPoint))
	devID, _ := GetMountDeviceID(cleanMP)
	m.tuneMu.RLock()
	cached, ok := m.tunedCache[cleanMP]
	m.tuneMu.RUnlock()
	if !ok || cached.devID != devID {
		return nil
	}
	cp := cached.result
	if len(cached.result.AppliedList) > 0 {
		cp.AppliedList = append([]string(nil), cached.result.AppliedList...)
	}
	return &cp
}

// OptimizeOnlineDisks 在服务启动时扫描全部已注册且启用的在线磁盘，幂等补齐最优写入参数。
func (m *Manager) OptimizeOnlineDisks(ctx context.Context) {
	disks, err := m.store.ListRegisteredDisks(ctx)
	if err != nil {
		return
	}
	for _, d := range disks {
		if !d.Enabled {
			continue
		}
		if isSys, _ := IsProtectedSystemPath(d.MountPoint); isSys {
			continue
		}
		if _, sErr := GetDiskSpace(d.MountPoint); sErr != nil {
			continue
		}
		m.EnsureMountWriteOptimized(d.MountPoint)
	}
}

// SetOnLabelSynced 注册磁盘备注名自动同步回调，用于实时热更新运行中下载批次的显示名称。
func (m *Manager) SetOnLabelSynced(fn func(diskUUID, newLabel string)) {
	m.hookMu.Lock()
	m.onLabelSynced = fn
	m.hookMu.Unlock()
}

func (m *Manager) notifyLabelSynced(diskUUID, newLabel string) {
	m.hookMu.RLock()
	fn := m.onLabelSynced
	m.hookMu.RUnlock()
	if fn != nil {
		fn(diskUUID, newLabel)
	}
}

// ScanVolumes 扫描当前 OS 挂载卷，读取 .minio_dl_disk.json 并自动重绑漂移的盘符/挂载点及同步旧版 /dev/sdX 默认备注名。
func (m *Manager) ScanVolumes(ctx context.Context) ([]model.DetectedVolume, error) {
	vols, err := DetectOSVolumes()
	if err != nil {
		return nil, err
	}
	if err := m.reconcileScannedVolumes(ctx, vols); err != nil {
		return nil, err
	}
	return vols, nil
}

func (m *Manager) reconcileScannedVolumes(ctx context.Context, vols []model.DetectedVolume) error {
	registered, err := m.store.ListRegisteredDisks(ctx)
	if err != nil {
		return err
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
			// 若备注名仍为旧版自动生成的 /dev/sdX 或含旧盘符格式，同步修正为当前真实设备名/挂载点（不改写用户自定义名称）
			if nextLabel, changed := syncLegacyAutoLabel(reg.Label, reg.MountPoint, v.MountPoint, v.DeviceName); changed {
				if uErr := m.store.UpdateDiskLabel(ctx, reg.DiskUUID, nextLabel); uErr == nil {
					id.Label = nextLabel
					_ = WriteIdentityFile(v.MountPoint, *id)
					m.notifyLabelSynced(reg.DiskUUID, nextLabel)
				}
			}
			// 已启用的在线盘在盘符漂移或重挂载后自动补齐最优写入参数
			if reg.Enabled {
				m.EnsureMountWriteOptimized(v.MountPoint)
			}
		}
	}
	return nil
}

// syncLegacyAutoLabel 自动同步受重启/插拔影响的旧版默认命名（绝不改写用户自定义名称）：
//  1. 旧版 Linux 默认格式 "/dev/sdX (/mnt/xxx)" 或裸 "/dev/sdX"：当实际块设备名或挂载点变化时同步更新；
//  2. 带旧挂载点尾缀的默认格式 "<前缀> (<oldMount>)" 或 "SSD-<旧盘符>"/"HDD-<旧盘符>"：挂载点漂移时同步更新。
func syncLegacyAutoLabel(curLabel, oldMount, newMount, curDeviceName string) (string, bool) {
	trimmed := strings.TrimSpace(curLabel)
	if trimmed == "" {
		return curLabel, false
	}
	oldTrim := strings.TrimSpace(oldMount)
	newTrim := strings.TrimSpace(newMount)
	mountChanged := oldTrim != "" && newTrim != "" &&
		!strings.EqualFold(filepath.Clean(oldTrim), filepath.Clean(newTrim))
	devName := strings.TrimSpace(curDeviceName)

	// 1. 旧版 Linux 一键注册产生的 "/dev/sdb1 (/mnt/temdata1)" 或裸 "/dev/sdb1"
	if strings.HasPrefix(trimmed, "/dev/") {
		if idx := strings.Index(trimmed, " ("); idx > 0 && strings.HasSuffix(trimmed, ")") {
			labelDev := strings.TrimSpace(trimmed[:idx])
			labelMount := strings.TrimSpace(trimmed[idx+2 : len(trimmed)-1])
			nextDev := labelDev
			if strings.HasPrefix(devName, "/dev/") {
				nextDev = devName
			}
			nextMount := labelMount
			if newTrim != "" {
				nextMount = newTrim
			}
			candidate := fmt.Sprintf("%s (%s)", nextDev, nextMount)
			if candidate != trimmed {
				return candidate, true
			}
			return curLabel, false
		}
		if !strings.ContainsAny(trimmed, " \t") && strings.HasPrefix(devName, "/dev/") && devName != trimmed {
			return devName, true
		}
		return curLabel, false
	}

	// 2. 盘符或挂载点漂移时，同步 "<卷标> (<oldMount>)" 与 "SSD-<盘符>"/"HDD-<盘符>"
	if mountChanged {
		oldSuffix := " (" + oldTrim + ")"
		if len(trimmed) > len(oldSuffix) && strings.EqualFold(trimmed[len(trimmed)-len(oldSuffix):], oldSuffix) {
			prefix := trimmed[:len(trimmed)-len(oldSuffix)]
			return prefix + " (" + newTrim + ")", true
		}
		oldCompact := compactMountToken(oldTrim)
		newCompact := compactMountToken(newTrim)
		if oldCompact != "" && newCompact != "" && !strings.EqualFold(oldCompact, newCompact) {
			for _, pfx := range []string{"SSD-", "HDD-"} {
				if strings.EqualFold(trimmed, pfx+oldCompact) {
					return pfx + newCompact, true
				}
			}
		}
	}
	return curLabel, false
}

func compactMountToken(mp string) string {
	r := strings.NewReplacer(":", "", "\\", "", "/", "")
	return strings.TrimSpace(r.Replace(mp))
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

// ProbeDiskPresence 轻量实时核验指定 disk_uuid 对应的物理盘当前是否在位（仅核验盘根身份 UUID 与空间可访问，不做 IO 采样）。
// 若原挂载点已换盘或离线，会尝试扫描当前挂载卷定位是否仅发生盘符漂移；仍未找到则返回不在位与具体原因。
func (m *Manager) ProbeDiskPresence(ctx context.Context, diskUUID, fallbackMount string) (online bool, mountPoint string, reason string) {
	checkPath := func(mp string) (bool, string) {
		trimmed := strings.TrimSpace(mp)
		if trimmed == "" {
			return false, "挂载路径为空"
		}
		if isSys, sysReason := IsProtectedSystemPath(trimmed); isSys {
			return false, sysReason
		}
		if _, err := GetDiskSpace(trimmed); err != nil {
			return false, fmt.Sprintf("挂载点离线或不可访问: %v", err)
		}
		id, err := ReadIdentityFile(trimmed)
		if err != nil || id == nil {
			return false, "原挂载点缺少 .minio_dl_disk.json 身份文件（可能已换盘或已卸载）"
		}
		if id.DiskUUID != diskUUID {
			return false, fmt.Sprintf("原挂载点已更换其他磁盘（期望 UUID %s，实际 %s）", shortUUID(diskUUID), shortUUID(id.DiskUUID))
		}
		return true, ""
	}

	reg, exists, err := m.store.GetRegisteredDisk(ctx, diskUUID)
	if err != nil {
		return false, fallbackMount, fmt.Sprintf("查询磁盘台账失败: %v", err)
	}
	if !exists {
		if ok, _ := checkPath(fallbackMount); ok {
			return true, fallbackMount, ""
		}
		return false, fallbackMount, "已从磁盘台账移除且原路径不可用"
	}

	// 1. 优先核验台账记录的挂载点（原盘未换盘/未漂移时零全卷扫描开销）
	ok, directReason := checkPath(reg.MountPoint)
	if ok {
		return true, reg.MountPoint, ""
	}
	// 若历史快照路径与台账不同，顺带快速检查一次历史路径
	if fallbackMount != "" && !strings.EqualFold(filepath.Clean(fallbackMount), filepath.Clean(reg.MountPoint)) {
		if fOK, _ := checkPath(fallbackMount); fOK {
			return true, fallbackMount, ""
		}
	}

	// 2. 尝试遍历当前 OS 挂载卷排查是否仅发生盘符/挂载点漂移
	if locatedMP, _, found := m.LocateDiskByUUID(ctx, diskUUID); found && locatedMP != "" {
		return true, locatedMP, ""
	}
	return false, reg.MountPoint, directReason
}

func shortUUID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8]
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
			if nextLabel, changed := syncLegacyAutoLabel(reg.Label, reg.MountPoint, v.MountPoint, v.DeviceName); changed {
				if uErr := m.store.UpdateDiskLabel(ctx, diskUUID, nextLabel); uErr == nil {
					id.Label = nextLabel
					_ = WriteIdentityFile(v.MountPoint, *id)
					m.notifyLabelSynced(diskUUID, nextLabel)
				}
			}
			if reg.Enabled {
				m.EnsureMountWriteOptimized(v.MountPoint)
			}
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
		maxConc = RecommendedDiskConcurrency(DetectMediaType(mp), m.currentTuning())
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
	// 注册磁盘后立即识别介质/总线/文件系统并在线调优挂载参数与内核块队列（非致命）
	m.OptimizeMountWriteParams(mp)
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

	origLabel := cur.Label
	origSubdir := cur.DataSubdir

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

	// 仅在磁盘备注名或数据子目录变更时才重写根目录身份文件，
	// 避免运行中热调并发流数/预留空间时对高负载写盘触发 f.Sync() 阻塞。
	if cur.Label != origLabel || cur.DataSubdir != origSubdir {
		if _, sErr := GetDiskSpace(cur.MountPoint); sErr == nil {
			_ = WriteIdentityFile(cur.MountPoint, model.DiskIdentityFile{
				DiskUUID:     cur.DiskUUID,
				Label:        cur.Label,
				DataSubdir:   cur.DataSubdir,
				CreatedAt:    cur.CreatedAt,
				AppSignature: AppSignature,
			})
		}
	}
	if cur.Enabled {
		if _, sErr := GetDiskSpace(cur.MountPoint); sErr == nil {
			m.EnsureMountWriteOptimized(cur.MountPoint)
		}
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
	if d.Enabled {
		wt := m.EnsureMountWriteOptimized(d.MountPoint)
		view.WriteTuning = &wt
	} else if cached := m.lookupCachedWriteTuning(d.MountPoint); cached != nil {
		view.WriteTuning = cached
	}
	return view
}
