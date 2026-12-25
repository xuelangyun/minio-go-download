package downloader

import (
	"time"

	"minio-downloader/internal/model"
)

// diskETAInput 单盘预计剩余时间计算的纯内存快照输入（零锁、零 I/O）。
type diskETAInput struct {
	state            string
	hasPending       bool
	assignedItems    int64
	completedItems   int64
	assignedBytes    int64
	writtenBytes     int64
	speedMBps        float64
	activeStartedAt  time.Time
	activeStartBytes int64
	now              time.Time
}

// estimateDiskETASeconds 独立计算单盘预计剩余秒数：
//   - 返回 0：本盘已无待处理项且归属条目全部完成；
//   - 返回 >0：本盘 ONLINE 且存在剩余工作量时的预计剩余秒数（至少 1 秒）；
//   - 返回 -1：本盘未在线、无剩余待处理项（含全部落入失败队列）、或尚无有效速率/字节估算依据。
func estimateDiskETASeconds(in diskETAInput) int64 {
	if !in.hasPending {
		if in.assignedItems > 0 && in.completedItems >= in.assignedItems {
			return 0
		}
		return -1
	}
	if in.state != model.DiskStateOnline {
		return -1
	}

	remBytes := in.assignedBytes - in.writtenBytes
	if remBytes <= 0 && in.assignedItems > in.completedItems && in.completedItems > 0 && in.writtenBytes > 0 {
		// 清单缺少预估字节或实际文件超出预估时，按本盘已完成条目均长估算剩余字节
		remBytes = (in.writtenBytes / in.completedItems) * (in.assignedItems - in.completedItems)
	}
	if remBytes <= 0 {
		return -1
	}

	speedForETA := in.speedMBps
	if speedForETA <= 0.1 && !in.activeStartedAt.IsZero() {
		sessionBytes := in.writtenBytes - in.activeStartBytes
		elapsedSec := in.now.Sub(in.activeStartedAt).Seconds()
		if elapsedSec >= 1.0 && sessionBytes > 0 {
			speedForETA = float64(sessionBytes) / (1024.0 * 1024.0) / elapsedSec
		}
	}
	if speedForETA <= 0.1 {
		return -1
	}

	remMB := float64(remBytes) / (1024.0 * 1024.0)
	etaSec := int64(remMB / speedForETA)
	if etaSec <= 0 {
		return 1
	}
	return etaSec
}
