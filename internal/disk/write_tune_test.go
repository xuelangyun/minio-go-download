package disk

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"minio-downloader/internal/model"
	"minio-downloader/internal/sqlite"
)

func TestParseLinuxMountInfoAndMatch(t *testing.T) {
	sample := `
24 1 8:1 / / rw,relatime shared:1 - xfs /dev/sdaf8 rw,attr2,inode64
42 24 8:5 / /var rw,relatime shared:12 - xfs /dev/sdaf5 rw,attr2,inode64
105 24 8:161 / /mnt/temdata15 rw,relatime shared:51 - xfs /dev/sdag1 rw,attr2,inode64
106 24 8:177 / /mnt/usb\040ntfs rw,relatime shared:52 - ntfs3 /dev/sdak1 rw,iocharset=utf8
107 24 8:193 / /mnt/fuse_win rw,relatime shared:53 - fuseblk /dev/sdal1 rw,user_id=0,group_id=0
`
	recs := ParseLinuxMountInfo(sample)
	if len(recs) != 5 {
		t.Fatalf("期望解析 5 条挂载项，实际=%d", len(recs))
	}

	rootRec, ok := MatchLinuxMountForPath(recs, "/opt/700-go")
	if !ok || rootRec.MountPoint != "/" || !HasMountOpt(rootRec.VFSOpts, "relatime") {
		t.Fatalf("根分区匹配异常: ok=%v rec=%+v", ok, rootRec)
	}
	varRec, ok := MatchLinuxMountForPath(recs, "/var/log/test")
	if !ok || varRec.MountPoint != "/var" {
		t.Fatalf("/var 匹配异常: ok=%v rec=%+v", ok, varRec)
	}
	xfsRec, ok := MatchLinuxMountForPath(recs, "/mnt/temdata15/minio_data")
	if !ok || xfsRec.MountPoint != "/mnt/temdata15" || xfsRec.FSType != "xfs" || HasMountOpt(xfsRec.VFSOpts, "noatime") {
		t.Fatalf("XFS 数据盘匹配异常: ok=%v rec=%+v", ok, xfsRec)
	}
	ntfsRec, ok := MatchLinuxMountForPath(recs, "/mnt/usb ntfs")
	if !ok || ntfsRec.FSType != "ntfs3" || ntfsRec.SourceDev != "/dev/sdak1" {
		t.Fatalf("带空格挂载点 ntfs3 匹配异常: ok=%v rec=%+v", ok, ntfsRec)
	}
	fuseRec, ok := MatchLinuxMountForPath(recs, "/mnt/fuse_win/data")
	if !ok || fuseRec.FSType != "fuseblk" {
		t.Fatalf("fuseblk 匹配异常: ok=%v rec=%+v", ok, fuseRec)
	}
	if got := FormatKeyMountOpts("rw,noatime,nodiratime,shared:1"); got != "rw,noatime,nodiratime" {
		t.Fatalf("FormatKeyMountOpts 结果异常: %q", got)
	}
}

func TestDetectBusTypeFromSysfsPath(t *testing.T) {
	cases := []struct {
		sysPath string
		devName string
		want    string
	}{
		{
			sysPath: "/sys/devices/pci0000:00/0000:00:14.0/usb2/2-6/2-6:1.0/host11/target11:0:0/11:0:0:0/block/sdaj",
			devName: "sdaj",
			want:    BusTypeUSB,
		},
		{
			sysPath: "/sys/devices/pci0000:3a/0000:3a:00.0/nvme/nvme0/nvme0n1",
			devName: "nvme0n1",
			want:    BusTypeNVMe,
		},
		{
			sysPath: "/sys/devices/pci0000:5d/0000:5d:00.0/0000:5e:00.0/host0/target0:0:36/0:0:36:0/block/sdag",
			devName: "sdag",
			want:    BusTypeSASSATA,
		},
	}
	for _, tc := range cases {
		if got := DetectBusTypeFromSysfsPath(tc.sysPath, tc.devName); got != tc.want {
			t.Fatalf("DetectBusTypeFromSysfsPath(%q, %q) = %q, want %q", tc.sysPath, tc.devName, got, tc.want)
		}
	}
}

func writeQueueFixture(t *testing.T, root string, name string, val string) string {
	t.Helper()
	p := filepath.Join(root, "queue", name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("创建模拟 queue 目录失败: %v", err)
	}
	if err := os.WriteFile(p, []byte(val+"\n"), 0o644); err != nil {
		t.Fatalf("写入模拟 sysfs 文件失败(%s): %v", p, err)
	}
	return p
}

func TestTuneBlockQueueDirProfiles(t *testing.T) {
	t.Run("内置 SAS-SATA 机械盘全项优化", func(t *testing.T) {
		dir := t.TempDir()
		writeQueueFixture(t, dir, "rotational", "1")
		schedP := writeQueueFixture(t, dir, "scheduler", "[none] mq-deadline kyber")
		fifoP := writeQueueFixture(t, dir, "iosched/fifo_batch", "16")
		wbtP := writeQueueFixture(t, dir, "wbt_lat_usec", "75000")
		nrP := writeQueueFixture(t, dir, "nr_requests", "128")
		secP := writeQueueFixture(t, dir, "max_sectors_kb", "256")
		writeQueueFixture(t, dir, "max_hw_sectors_kb", "4096")

		out := TuneBlockQueueDir(BlockQueueTuneInput{
			BlockDir:   dir,
			DeviceName: "sdag",
			BusType:    BusTypeSASSATA,
		})
		wantItems := []string{"scheduler=mq-deadline", "fifo_batch=64", "wbt_lat_usec=250000", "nr_requests=256", "max_sectors_kb=1024"}
		if !reflect.DeepEqual(out.AppliedItems, wantItems) {
			t.Fatalf("AppliedItems=%v, want %v", out.AppliedItems, wantItems)
		}
		if readTrimmedFile(schedP) != "mq-deadline" || readTrimmedFile(fifoP) != "64" || readTrimmedFile(wbtP) != "250000" || readTrimmedFile(nrP) != "256" || readTrimmedFile(secP) != "1024" {
			t.Fatalf("sysfs 写入结果不符合预期")
		}
	})

	t.Run("RAID 530-8i 机械盘受 max_hw_sectors_kb=256 限制不越界", func(t *testing.T) {
		dir := t.TempDir()
		writeQueueFixture(t, dir, "rotational", "1")
		writeQueueFixture(t, dir, "scheduler", "none [mq-deadline] kyber")
		writeQueueFixture(t, dir, "iosched/fifo_batch", "16")
		writeQueueFixture(t, dir, "wbt_lat_usec", "75000")
		writeQueueFixture(t, dir, "nr_requests", "256")
		secP := writeQueueFixture(t, dir, "max_sectors_kb", "256")
		writeQueueFixture(t, dir, "max_hw_sectors_kb", "256")

		out := TuneBlockQueueDir(BlockQueueTuneInput{
			BlockDir:   dir,
			DeviceName: "sdad",
			BusType:    BusTypeSASSATA,
		})
		wantItems := []string{"fifo_batch=64", "wbt_lat_usec=250000"}
		if !reflect.DeepEqual(out.AppliedItems, wantItems) {
			t.Fatalf("AppliedItems=%v, want %v", out.AppliedItems, wantItems)
		}
		if readTrimmedFile(secP) != "256" {
			t.Fatalf("max_sectors_kb 应保持 256，实际=%s", readTrimmedFile(secP))
		}
	})

	t.Run("外置 USB 机械盘仅调 nr_requests=128 且不动 max_sectors_kb", func(t *testing.T) {
		dir := t.TempDir()
		writeQueueFixture(t, dir, "rotational", "1")
		writeQueueFixture(t, dir, "scheduler", "none [mq-deadline] kyber")
		writeQueueFixture(t, dir, "iosched/fifo_batch", "16")
		writeQueueFixture(t, dir, "wbt_lat_usec", "75000")
		nrP := writeQueueFixture(t, dir, "nr_requests", "60")
		secP := writeQueueFixture(t, dir, "max_sectors_kb", "512")
		writeQueueFixture(t, dir, "max_hw_sectors_kb", "512")

		out := TuneBlockQueueDir(BlockQueueTuneInput{
			BlockDir:   dir,
			DeviceName: "sdaj",
			BusType:    BusTypeUSB,
		})
		wantItems := []string{"fifo_batch=64", "wbt_lat_usec=250000", "nr_requests=128"}
		if !reflect.DeepEqual(out.AppliedItems, wantItems) {
			t.Fatalf("AppliedItems=%v, want %v", out.AppliedItems, wantItems)
		}
		if readTrimmedFile(nrP) != "128" || readTrimmedFile(secP) != "512" {
			t.Fatalf("USB 参数异常: nr=%s sec=%s", readTrimmedFile(nrP), readTrimmedFile(secP))
		}
	})

	t.Run("已人工关闭 WBT 时不覆盖", func(t *testing.T) {
		dir := t.TempDir()
		writeQueueFixture(t, dir, "rotational", "1")
		wbtP := writeQueueFixture(t, dir, "wbt_lat_usec", "0")

		out := TuneBlockQueueDir(BlockQueueTuneInput{
			BlockDir:   dir,
			DeviceName: "sdag",
			BusType:    BusTypeSASSATA,
		})
		if len(out.AppliedItems) != 0 || readTrimmedFile(wbtP) != "0" {
			t.Fatalf("不应修改 wbt_lat_usec=0，actual=%+v wbt=%s", out, readTrimmedFile(wbtP))
		}
	})

	t.Run("SSD 固态盘放宽 2ms WBT 并提升请求上限", func(t *testing.T) {
		dir := t.TempDir()
		writeQueueFixture(t, dir, "rotational", "0")
		wbtP := writeQueueFixture(t, dir, "wbt_lat_usec", "2000")
		nrP := writeQueueFixture(t, dir, "nr_requests", "128")
		secP := writeQueueFixture(t, dir, "max_sectors_kb", "512")
		writeQueueFixture(t, dir, "max_hw_sectors_kb", "2048")

		out := TuneBlockQueueDir(BlockQueueTuneInput{
			BlockDir:   dir,
			DeviceName: "nvme0n1",
			BusType:    BusTypeNVMe,
		})
		wantItems := []string{"wbt_lat_usec=20000", "nr_requests=256", "max_sectors_kb=1024"}
		if !reflect.DeepEqual(out.AppliedItems, wantItems) {
			t.Fatalf("AppliedItems=%v, want %v", out.AppliedItems, wantItems)
		}
		if readTrimmedFile(wbtP) != "20000" || readTrimmedFile(nrP) != "256" || readTrimmedFile(secP) != "1024" {
			t.Fatalf("SSD sysfs 写入结果不符合预期")
		}
	})
}

func TestRecommendedDiskConcurrencyAndRegister(t *testing.T) {
	autoTuning := model.DownloadTuningConfig{
		DefaultDiskConcurrency: 6,
		SerialWriteMode:        model.SerialWriteModeAuto,
	}
	offTuning := model.DownloadTuningConfig{
		DefaultDiskConcurrency: 6,
		SerialWriteMode:        model.SerialWriteModeOff,
	}
	if got := RecommendedDiskConcurrency(MediaTypeHDD, autoTuning); got != 6 {
		t.Fatalf("auto 模式下 HDD 期望并发 6，实际=%d", got)
	}
	if got := RecommendedDiskConcurrency(MediaTypeHDD, offTuning); got != 1 {
		t.Fatalf("off 模式下 HDD 期望并发 1，实际=%d", got)
	}
	if got := RecommendedDiskConcurrency(MediaTypeSSD, offTuning); got != 6 {
		t.Fatalf("SSD 期望并发 6，实际=%d", got)
	}

	ctx := context.Background()
	store, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "tune_reg.db"))
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer store.Close()

	mgr := NewManager(store)
	mgr.SetTuningProvider(func() model.DownloadTuningConfig {
		return autoTuning
	})
	dir := t.TempDir()
	view, err := mgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint:     dir,
		Label:          "AutoTuneTest",
		DataSubdir:     "minio_data",
		MaxConcurrency: 0,
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("注册磁盘失败: %v", err)
	}
	if view.MaxConcurrency != 6 {
		t.Fatalf("期望自动采用全局默认并发 6，实际=%d", view.MaxConcurrency)
	}
	if view.WriteTuning == nil {
		t.Fatalf("期望注册返回携带 write_tuning 状态")
	}
}
