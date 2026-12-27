package disk

import (
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"minio-downloader/internal/model"
)

const (
	// BusTypeUSB USB 外置总线（如 UAS/usb-storage 硬盘盒）。
	BusTypeUSB = "USB"
	// BusTypeNVMe PCIe NVMe 直连总线。
	BusTypeNVMe = "NVMe"
	// BusTypeSASSATA 内置 SAS 或 SATA 控制器总线。
	BusTypeSASSATA = "SAS-SATA"

	// hddTargetFIFOBatch 机械盘 mq-deadline 单批电梯调度请求数，匹配大块顺序刷盘。
	hddTargetFIFOBatch = 64
	// hddTargetWBTLatUSec 机械盘回写限流延迟阈值（250ms），避免误降档同时保留保护。
	hddTargetWBTLatUSec = 250000
	// ssdTargetWBTLatUSec 固态盘回写限流延迟阈值（20ms），避免缓外写入抖动触发 2ms 降档。
	ssdTargetWBTLatUSec = 20000
	// usbTargetNRRequests USB 总线块设备队列请求槽目标值。
	usbTargetNRRequests = 128
	// nonUSBTargetNRRequests 内置 SAS/SATA/NVMe 块设备队列请求槽目标值。
	nonUSBTargetNRRequests = 256
	// nonUSBTargetMaxSectorsKB 非 USB 总线单次请求上限目标值（KB）。
	nonUSBTargetMaxSectorsKB = 1024
)

// LinuxMountRecord 表示解析后的 /proc/self/mountinfo 单条挂载记录。
type LinuxMountRecord struct {
	MountPoint string // 挂载点路径
	VFSOpts    string // VFS 层挂载选项（如 rw,relatime,noatime）
	FSType     string // 文件系统类型（如 xfs, ext4, ntfs3, fuseblk）
	SourceDev  string // 源设备路径（如 /dev/sdag1）
	SuperOpts  string // 超级块挂载选项
}

// BlockQueueTuneInput 块设备队列参数调优输入参数。
type BlockQueueTuneInput struct {
	BlockDir   string // 物理整盘 sysfs 目录（如 /sys/block/sdag）
	DeviceName string // 物理整盘名（如 sdag）
	MediaType  string // 介质类型（为空时自动读取 queue/rotational）
	BusType    string // 总线类型（为空时按 sysfs 路径与设备名自动识别）
}

// BlockQueueTuneOutcome 块设备队列参数调优输出结果。
type BlockQueueTuneOutcome struct {
	MediaType    string   // 最终识别的介质类型（HDD/SSD）
	BusType      string   // 最终识别的总线类型（USB/NVMe/SAS-SATA）
	AppliedItems []string // 实际写入并生效的参数变更项
}

// ParseLinuxMountInfo 解析 Linux /proc/self/mountinfo 全文为结构化挂载记录。
func ParseLinuxMountInfo(content string) []LinuxMountRecord {
	lines := strings.Split(content, "\n")
	out := make([]LinuxMountRecord, 0, len(lines))
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		sep := strings.Index(line, " - ")
		if sep < 0 {
			continue
		}
		left := strings.Fields(line[:sep])
		right := strings.Fields(line[sep+3:])
		if len(left) < 6 || len(right) < 3 {
			continue
		}
		out = append(out, LinuxMountRecord{
			MountPoint: path.Clean(unescapeMountOptsPath(left[4])),
			VFSOpts:    left[5],
			FSType:     right[0],
			SourceDev:  right[1],
			SuperOpts:  right[2],
		})
	}
	return out
}

// MatchLinuxMountForPath 在挂载记录列表中匹配包含 targetPath 的最长前缀挂载项。
func MatchLinuxMountForPath(records []LinuxMountRecord, targetPath string) (LinuxMountRecord, bool) {
	cleanTarget := strings.TrimSpace(targetPath)
	if cleanTarget == "" {
		return LinuxMountRecord{}, false
	}
	cleanTarget = path.Clean(strings.ReplaceAll(cleanTarget, `\`, "/"))
	bestLen := -1
	var best LinuxMountRecord
	found := false
	for _, rec := range records {
		mp := path.Clean(strings.ReplaceAll(rec.MountPoint, `\`, "/"))
		if cleanTarget == mp || (mp == "/" && strings.HasPrefix(cleanTarget, "/")) || strings.HasPrefix(cleanTarget, mp+"/") {
			if len(mp) > bestLen {
				bestLen = len(mp)
				best = rec
				found = true
			}
		}
	}
	return best, found
}

// HasMountOpt 判断逗号分隔的挂载选项串中是否包含指定选项名。
func HasMountOpt(optsCSV, want string) bool {
	target := strings.TrimSpace(want)
	if target == "" {
		return false
	}
	for _, item := range strings.Split(optsCSV, ",") {
		if strings.TrimSpace(item) == target {
			return true
		}
	}
	return false
}

// FormatKeyMountOpts 提取展示用的关键读写与时间戳挂载选项。
func FormatKeyMountOpts(optsCSV string) string {
	keys := make([]string, 0, 4)
	for _, item := range strings.Split(optsCSV, ",") {
		opt := strings.TrimSpace(item)
		switch opt {
		case "rw", "ro", "noatime", "nodiratime", "relatime", "strictatime", "lazytime":
			keys = append(keys, opt)
		}
	}
	if len(keys) == 0 {
		return strings.TrimSpace(optsCSV)
	}
	return strings.Join(keys, ",")
}

// DetectBusTypeFromSysfsPath 根据物理块设备 sysfs 真实路径与设备名识别总线类型。
func DetectBusTypeFromSysfsPath(realSysPath, devName string) string {
	lowerPath := strings.ToLower(strings.ReplaceAll(realSysPath, `\`, "/"))
	lowerDev := strings.ToLower(strings.TrimSpace(devName))
	if strings.Contains(lowerPath, "/usb") {
		return BusTypeUSB
	}
	if strings.HasPrefix(lowerDev, "nvme") || strings.Contains(lowerPath, "/nvme/") {
		return BusTypeNVMe
	}
	return BusTypeSASSATA
}

// TuneBlockQueueDir 按介质类型与总线类型对指定物理盘 sysfs queue 目录幂等应用最优写入参数。
func TuneBlockQueueDir(input BlockQueueTuneInput) BlockQueueTuneOutcome {
	out := BlockQueueTuneOutcome{
		MediaType: input.MediaType,
		BusType:   input.BusType,
	}
	if input.BlockDir == "" {
		return out
	}
	queueDir := filepath.Join(input.BlockDir, "queue")
	if out.MediaType == "" {
		out.MediaType = readRotationalFile(filepath.Join(queueDir, "rotational"))
	}
	if out.BusType == "" {
		out.BusType = DetectBusTypeFromSysfsPath(input.BlockDir, input.DeviceName)
	}
	if out.MediaType != MediaTypeHDD && out.MediaType != MediaTypeSSD {
		return out
	}

	isHDD := out.MediaType == MediaTypeHDD
	isUSB := out.BusType == BusTypeUSB

	if isHDD {
		schedPath := filepath.Join(queueDir, "scheduler")
		if active, available := parseActiveAndAvailableSchedulers(readTrimmedFile(schedPath)); active != "mq-deadline" && containsString(available, "mq-deadline") {
			if writeSysfsValue(schedPath, "mq-deadline") {
				out.AppliedItems = append(out.AppliedItems, "scheduler=mq-deadline")
			}
		}
		fifoPath := filepath.Join(queueDir, "iosched", "fifo_batch")
		if cur, ok := readSysfsInt(fifoPath); ok && cur < hddTargetFIFOBatch {
			if writeSysfsValue(fifoPath, strconv.Itoa(hddTargetFIFOBatch)) {
				out.AppliedItems = append(out.AppliedItems, "fifo_batch="+strconv.Itoa(hddTargetFIFOBatch))
			}
		}
		wbtPath := filepath.Join(queueDir, "wbt_lat_usec")
		// 仅在 WBT 已开启(>0)且阈值偏小时放宽，绝不写 0 关闭 WBT 或覆盖人工关闭配置
		if cur, ok := readSysfsInt(wbtPath); ok && cur > 0 && cur < hddTargetWBTLatUSec {
			if writeSysfsValue(wbtPath, strconv.Itoa(hddTargetWBTLatUSec)) {
				out.AppliedItems = append(out.AppliedItems, "wbt_lat_usec="+strconv.Itoa(hddTargetWBTLatUSec))
			}
		}
	} else {
		wbtPath := filepath.Join(queueDir, "wbt_lat_usec")
		// 固态盘仅放宽默认 2ms 的过紧阈值，避免缓外写入抖动引发误降档
		if cur, ok := readSysfsInt(wbtPath); ok && cur > 0 && cur < ssdTargetWBTLatUSec {
			if writeSysfsValue(wbtPath, strconv.Itoa(ssdTargetWBTLatUSec)) {
				out.AppliedItems = append(out.AppliedItems, "wbt_lat_usec="+strconv.Itoa(ssdTargetWBTLatUSec))
			}
		}
	}

	targetNR := nonUSBTargetNRRequests
	if isUSB {
		targetNR = usbTargetNRRequests
	}
	nrPath := filepath.Join(queueDir, "nr_requests")
	if cur, ok := readSysfsInt(nrPath); ok && cur > 0 && cur < targetNR {
		if writeSysfsValue(nrPath, strconv.Itoa(targetNR)) {
			out.AppliedItems = append(out.AppliedItems, "nr_requests="+strconv.Itoa(targetNR))
		}
	}

	// USB 盘保持驱动协商的 max_sectors_kb 不变以规避桥接芯片兼容性问题
	if !isUSB {
		maxSecPath := filepath.Join(queueDir, "max_sectors_kb")
		maxHWSecPath := filepath.Join(queueDir, "max_hw_sectors_kb")
		curSec, curOK := readSysfsInt(maxSecPath)
		hwSec, hwOK := readSysfsInt(maxHWSecPath)
		if curOK && hwOK && hwSec > 0 {
			wantSec := nonUSBTargetMaxSectorsKB
			if hwSec < wantSec {
				wantSec = hwSec
			}
			if curSec < wantSec {
				if writeSysfsValue(maxSecPath, strconv.Itoa(wantSec)) {
					out.AppliedItems = append(out.AppliedItems, "max_sectors_kb="+strconv.Itoa(wantSec))
				}
			}
		}
	}

	return out
}

// RecommendedDiskConcurrency 根据介质类型与全局调优策略推导新注册磁盘的默认大文件并发流数。
func RecommendedDiskConcurrency(mediaType string, tuning model.DownloadTuningConfig) int {
	base := tuning.DefaultDiskConcurrency
	if base < 1 {
		base = 4
	} else if base > 16 {
		base = 16
	}
	// 仅在显式关闭串行顺序写缓冲时，机械盘回退单流防止随机写寻道
	if mediaType == MediaTypeHDD && tuning.SerialWriteMode == model.SerialWriteModeOff {
		return 1
	}
	return base
}

func parseActiveAndAvailableSchedulers(raw string) (string, []string) {
	fields := strings.Fields(raw)
	active := ""
	avail := make([]string, 0, len(fields))
	for _, f := range fields {
		if strings.HasPrefix(f, "[") && strings.HasSuffix(f, "]") && len(f) > 2 {
			name := f[1 : len(f)-1]
			active = name
			avail = append(avail, name)
		} else {
			avail = append(avail, f)
		}
	}
	return active, avail
}

func containsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func readTrimmedFile(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func readSysfsInt(path string) (int, bool) {
	raw := readTrimmedFile(path)
	if raw == "" {
		return 0, false
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, false
	}
	return v, true
}

func writeSysfsValue(path, val string) bool {
	if err := os.WriteFile(path, []byte(val+"\n"), 0o644); err != nil {
		return false
	}
	return strings.TrimSpace(readTrimmedFile(path)) != ""
}

func unescapeMountOptsPath(s string) string {
	r := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	return r.Replace(s)
}
