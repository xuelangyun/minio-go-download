//go:build linux

package disk

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"minio-downloader/internal/model"
)

var linuxNetworkFS = map[string]struct{}{
	"nfs": {}, "nfs4": {}, "cifs": {}, "smb3": {}, "fuse.sshfs": {}, "ceph": {}, "glusterfs": {},
}

var linuxExtraProtectedMounts = map[string]struct{}{
	"/opt": {}, "/tmp": {},
}

// OptimizeDiskWriteParams 在线识别目标数据盘的文件系统、物理介质与总线类型，安全补齐挂载参数与块层队列参数。
func OptimizeDiskWriteParams(mountPoint string) model.DiskWriteTuning {
	res := model.DiskWriteTuning{Supported: true}
	rawInfo, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		res.SkippedNote = "读取 /proc/self/mountinfo 失败: " + err.Error()
		return res
	}
	records := ParseLinuxMountInfo(string(rawInfo))
	entry, ok := MatchLinuxMountForPath(records, mountPoint)
	if !ok {
		res.SkippedNote = "未在 mountinfo 中匹配到对应挂载项"
		return res
	}

	res.FileSystem = entry.FSType
	res.MountOpts = FormatKeyMountOpts(entry.VFSOpts)
	if _, pseudo := linuxPseudoFS[entry.FSType]; pseudo || strings.HasPrefix(entry.FSType, "cgroup") {
		res.SkippedNote = "伪文件系统跳过调优: " + entry.FSType
		return res
	}
	if _, netFS := linuxNetworkFS[entry.FSType]; netFS {
		res.SkippedNote = "网络文件系统跳过调优: " + entry.FSType
		return res
	}
	if isSys, reason := IsProtectedSystemPath(entry.MountPoint); isSys {
		res.SkippedNote = reason
		return res
	}
	if _, extra := linuxExtraProtectedMounts[filepath.Clean(entry.MountPoint)]; extra {
		res.SkippedNote = "受保护运行目录跳过调优: " + entry.MountPoint
		return res
	}
	if HasMountOpt(entry.VFSOpts, "ro") {
		res.SkippedNote = "只读挂载跳过调优"
		return res
	}

	// 1. VFS 层在线补齐 noatime,nodiratime，兼容 xfs / ext4 / ntfs3 / exfat / fuseblk
	if !HasMountOpt(entry.VFSOpts, "noatime") || !HasMountOpt(entry.VFSOpts, "nodiratime") {
		remountOK, note := remountNoAtimeOnline(entry)
		if remountOK {
			res.Remounted = true
			res.Applied = true
			res.AppliedList = append(res.AppliedList, "remount=noatime,nodiratime")
			if refreshed, rErr := os.ReadFile("/proc/self/mountinfo"); rErr == nil {
				if latest, found := MatchLinuxMountForPath(ParseLinuxMountInfo(string(refreshed)), entry.MountPoint); found {
					res.MountOpts = FormatKeyMountOpts(latest.VFSOpts)
				}
			}
		} else if note != "" {
			res.SkippedNote = note
		}
	}

	// 2. 回溯物理整盘并排除任何承载系统分区的共享物理盘，再应用块队列参数
	sysPhysDevs := collectProtectedPhysicalDisks(records)
	physDir, physName, resolvedOK := resolvePhysicalBlockDir(entry.MountPoint, entry.SourceDev)
	if !resolvedOK {
		if res.SkippedNote == "" {
			res.SkippedNote = "未能解析底层物理块设备，已跳过块层调优"
		}
		return res
	}
	res.DeviceName = physName
	res.MediaType = readRotationalFile(filepath.Join(physDir, "queue", "rotational"))
	res.BusType = DetectBusTypeFromSysfsPath(physDir, physName)

	if _, sharedSys := sysPhysDevs[physName]; sharedSys {
		note := fmt.Sprintf("物理盘 %s 承载系统分区，已跳过块层调优", physName)
		res.SkippedNote = joinSkipNotes(res.SkippedNote, note)
		return res
	}

	outcome := TuneBlockQueueDir(BlockQueueTuneInput{
		BlockDir:   physDir,
		DeviceName: physName,
		MediaType:  res.MediaType,
		BusType:    res.BusType,
	})
	if outcome.MediaType != "" {
		res.MediaType = outcome.MediaType
	}
	if outcome.BusType != "" {
		res.BusType = outcome.BusType
	}
	if len(outcome.AppliedItems) > 0 {
		res.Applied = true
		res.AppliedList = append(res.AppliedList, outcome.AppliedItems...)
	}
	return res
}

// remountNoAtimeOnline 使用 MS_REMOUNT|MS_BIND 保留原有安全标志在线补齐 noatime,nodiratime，失败时 root 下回退 mount 命令。
func remountNoAtimeOnline(entry LinuxMountRecord) (bool, string) {
	if os.Geteuid() != 0 {
		return false, "非 root 权限，已跳过在线 remount 与块层调优"
	}
	flags := uintptr(unix.MS_REMOUNT | unix.MS_BIND | unix.MS_NOATIME | unix.MS_NODIRATIME)
	flags |= preserveSafeMountFlags(entry.VFSOpts)
	sysErr := unix.Mount("", entry.MountPoint, "", flags, "")
	if verifyNoAtimeApplied(entry.MountPoint) {
		return true, ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmdErr := exec.CommandContext(ctx, "mount", "-o", "remount,noatime,nodiratime", entry.MountPoint).Run()
	if verifyNoAtimeApplied(entry.MountPoint) {
		return true, ""
	}
	if sysErr != nil {
		return false, "在线 remount noatime 失败: " + sysErr.Error()
	}
	if cmdErr != nil {
		return false, "回退执行 mount remount 失败: " + cmdErr.Error()
	}
	return false, "在线 remount 后未检测到 noatime,nodiratime 生效"
}

func preserveSafeMountFlags(optsCSV string) uintptr {
	var flags uintptr
	for _, raw := range strings.Split(optsCSV, ",") {
		switch strings.TrimSpace(raw) {
		case "nosuid":
			flags |= unix.MS_NOSUID
		case "nodev":
			flags |= unix.MS_NODEV
		case "noexec":
			flags |= unix.MS_NOEXEC
		case "sync":
			flags |= unix.MS_SYNCHRONOUS
		case "dirsync":
			flags |= unix.MS_DIRSYNC
		case "mand":
			flags |= unix.MS_MANDLOCK
		case "lazytime":
			flags |= unix.MS_LAZYTIME
		}
	}
	return flags
}

func verifyNoAtimeApplied(mountPoint string) bool {
	raw, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	entry, ok := MatchLinuxMountForPath(ParseLinuxMountInfo(string(raw)), mountPoint)
	if !ok {
		return false
	}
	return HasMountOpt(entry.VFSOpts, "noatime") && HasMountOpt(entry.VFSOpts, "nodiratime")
}

func collectProtectedPhysicalDisks(records []LinuxMountRecord) map[string]struct{} {
	protected := make(map[string]struct{})
	for _, rec := range records {
		if isSys, _ := IsProtectedSystemPath(rec.MountPoint); !isSys {
			continue
		}
		if _, name, ok := resolvePhysicalBlockDir(rec.MountPoint, rec.SourceDev); ok && name != "" {
			protected[name] = struct{}{}
		}
	}
	return protected
}

// resolvePhysicalBlockDir 将挂载点或分区设备解析回物理整盘 sysfs 真实目录与设备名。
func resolvePhysicalBlockDir(mountPoint, sourceDev string) (string, string, bool) {
	var major, minor uint32
	if strings.HasPrefix(sourceDev, "/dev/") {
		var devSt unix.Stat_t
		if err := unix.Stat(sourceDev, &devSt); err == nil {
			major = unix.Major(uint64(devSt.Rdev))
			minor = unix.Minor(uint64(devSt.Rdev))
		}
	}
	if major == 0 {
		var ok bool
		major, minor, ok = resolveBlockDevNumbers(mountPoint)
		if !ok {
			return "", "", false
		}
	}
	devBlock := filepath.Join("/sys", "dev", "block", fmt.Sprintf("%d:%d", major, minor))
	resolved, err := filepath.EvalSymlinks(devBlock)
	if err != nil || resolved == "" {
		return "", "", false
	}

	targetDir := resolved
	parent := filepath.Dir(resolved)
	if _, pStatErr := os.Stat(filepath.Join(parent, "stat")); pStatErr == nil {
		if _, pQueueErr := os.Stat(filepath.Join(parent, "queue", "rotational")); pQueueErr == nil {
			targetDir = parent
		}
	}
	// dm/md 单盘映射时尝试下钻至首个物理 slave，便于获取真实队列和总线路径
	if entries, rErr := os.ReadDir(filepath.Join(targetDir, "slaves")); rErr == nil && len(entries) == 1 {
		slaveLink := filepath.Join(targetDir, "slaves", entries[0].Name())
		if slaveResolved, sErr := filepath.EvalSymlinks(slaveLink); sErr == nil && slaveResolved != "" {
			sParent := filepath.Dir(slaveResolved)
			if _, spQueueErr := os.Stat(filepath.Join(sParent, "queue", "rotational")); spQueueErr == nil {
				targetDir = sParent
			} else if _, sqErr := os.Stat(filepath.Join(slaveResolved, "queue", "rotational")); sqErr == nil {
				targetDir = slaveResolved
			}
		}
	}
	return targetDir, filepath.Base(targetDir), true
}

func joinSkipNotes(first, second string) string {
	if first == "" {
		return second
	}
	if second == "" {
		return first
	}
	return first + "；" + second
}
