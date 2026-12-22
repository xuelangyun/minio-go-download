package query

import "minio-downloader/internal/model"

// QuotaDecision 表示配额截断器对单条记录的判定结果。
type QuotaDecision int

const (
	// QuotaAccept 接受当前记录并继续读取。
	QuotaAccept QuotaDecision = iota
	// QuotaAcceptAndStop 接受当前记录且已达上限（常用于首条超限例外或刚好触达条数上限），随后立即停止。
	QuotaAcceptAndStop
	// QuotaStop 拒绝当前记录并立即终止流式读取。
	QuotaStop
)

// QuotaLimiter 流式配额截断状态机（支持字节、时长、条数三维限制）。
type QuotaLimiter struct {
	opts          model.QuotaOptions
	acceptedRows  int64
	acceptedBytes int64
	acceptedSec   float64
	firstOversize bool
}

// NewQuotaLimiter 创建流式配额截断器。
func NewQuotaLimiter(opts model.QuotaOptions) *QuotaLimiter {
	return &QuotaLimiter{opts: opts}
}

// HasAnyLimit 判断是否启用了任一配额上限。
func (q *QuotaLimiter) HasAnyLimit() bool {
	return q.opts.MaxTotalBytes > 0 || q.opts.MaxTotalDurationSec > 0 || q.opts.MaxRowCount > 0
}

// TryAccept 评估下一条记录是否满足配额，并在接受时累加计数。
func (q *QuotaLimiter) TryAccept(rowBytes int64, rowDurationSec float64) QuotaDecision {
	if rowBytes < 0 {
		rowBytes = 0
	}
	if rowDurationSec < 0 {
		rowDurationSec = 0
	}

	if q.opts.MaxRowCount > 0 && q.acceptedRows >= q.opts.MaxRowCount {
		return QuotaStop
	}

	exceedsBytes := q.opts.MaxTotalBytes > 0 && q.acceptedBytes+rowBytes > q.opts.MaxTotalBytes
	exceedsDur := q.opts.MaxTotalDurationSec > 0 && q.acceptedSec+rowDurationSec > q.opts.MaxTotalDurationSec

	if exceedsBytes || exceedsDur {
		// 首条例外：尚未接收任何记录时放行首条并立即终止，避免返回空集合
		if q.acceptedRows == 0 {
			q.acceptedRows++
			q.acceptedBytes += rowBytes
			q.acceptedSec += rowDurationSec
			q.firstOversize = true
			return QuotaAcceptAndStop
		}
		return QuotaStop
	}

	q.acceptedRows++
	q.acceptedBytes += rowBytes
	q.acceptedSec += rowDurationSec

	if q.opts.MaxRowCount > 0 && q.acceptedRows >= q.opts.MaxRowCount {
		return QuotaAcceptAndStop
	}
	if q.opts.MaxTotalBytes > 0 && q.acceptedBytes >= q.opts.MaxTotalBytes {
		return QuotaAcceptAndStop
	}
	if q.opts.MaxTotalDurationSec > 0 && q.acceptedSec >= q.opts.MaxTotalDurationSec {
		return QuotaAcceptAndStop
	}
	return QuotaAccept
}

// Stats 返回当前已接受的统计值。
func (q *QuotaLimiter) Stats() (rows int64, totalBytes int64, totalSec float64, firstOversize bool) {
	return q.acceptedRows, q.acceptedBytes, q.acceptedSec, q.firstOversize
}
