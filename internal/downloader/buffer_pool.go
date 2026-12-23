package downloader

import (
	"bufio"
	"io"
	"sync"
)

const (
	// MinWriteBufSize 单文件顺序写缓冲区最小档位（256 KiB）。
	MinWriteBufSize = 256 * 1024
	// DefaultWriteBufSize 单文件顺序写缓冲区默认大小（8 MiB）。
	DefaultWriteBufSize = 8 * 1024 * 1024
	// MaxWriteBufSize 单文件顺序写缓冲区最大档位（64 MiB，大内存机器可用于平滑机械盘大块写入）。
	MaxWriteBufSize = 64 * 1024 * 1024
	// StreamCopyBufSize 流式拷贝块大小（512 KiB）。
	StreamCopyBufSize = 512 * 1024
)

// writeBufBuckets 分档复用 bufio.Writer 的容量阶梯，避免小文件占用过大内存且真正复用写缓冲。
var writeBufBuckets = [...]int{
	256 * 1024,
	1 * 1024 * 1024,
	2 * 1024 * 1024,
	4 * 1024 * 1024,
	8 * 1024 * 1024,
	16 * 1024 * 1024,
	32 * 1024 * 1024,
	64 * 1024 * 1024,
}

var (
	// copyBufPool 复用 512KB 流拷贝切片，避免高频 GC 抖动。
	copyBufPool = sync.Pool{
		New: func() any {
			buf := make([]byte, StreamCopyBufSize)
			return &buf
		},
	}

	// bufWriterPools 按档位复用 *bufio.Writer，使配置的 write_buffer_bytes 生效且避免每文件重复分配大块内存。
	bufWriterPools [len(writeBufBuckets)]sync.Pool
)

func init() {
	for i, sz := range writeBufBuckets {
		bucketSize := sz
		bufWriterPools[i] = sync.Pool{
			New: func() any {
				return bufio.NewWriterSize(io.Discard, bucketSize)
			},
		}
	}
}

// selectWriteBufBucket 根据配置的写缓冲上限与目标文件大小选择最贴合的缓冲池档位。
func selectWriteBufBucket(configuredBytes int, expectedFileSize int64) (int, int) {
	if configuredBytes < MinWriteBufSize {
		configuredBytes = DefaultWriteBufSize
	} else if configuredBytes > MaxWriteBufSize {
		configuredBytes = MaxWriteBufSize
	}

	target := configuredBytes
	if expectedFileSize > 0 && expectedFileSize < int64(target) {
		target = int(expectedFileSize)
	}
	if target < MinWriteBufSize {
		target = MinWriteBufSize
	}

	for i, sz := range writeBufBuckets {
		if sz >= target {
			return i, sz
		}
	}
	last := len(writeBufBuckets) - 1
	return last, writeBufBuckets[last]
}

// acquireCopyBuf 从池中借出 512KB 流拷贝缓冲区。
func acquireCopyBuf() *[]byte {
	return copyBufPool.Get().(*[]byte)
}

// releaseCopyBuf 归还 512KB 流拷贝缓冲区。
func releaseCopyBuf(b *[]byte) {
	if b != nil {
		copyBufPool.Put(b)
	}
}

// acquireBufWriter 按配置与文件大小从分档池借出并绑定目标 Writer 的 *bufio.Writer。
func acquireBufWriter(dst io.Writer, configuredBytes int, expectedFileSize int64) (*bufio.Writer, int) {
	idx, _ := selectWriteBufBucket(configuredBytes, expectedFileSize)
	bw := bufWriterPools[idx].Get().(*bufio.Writer)
	bw.Reset(dst)
	return bw, idx
}

// releaseBufWriter 解绑底层文件引用并将 *bufio.Writer 归还对应分档池。
func releaseBufWriter(bw *bufio.Writer, bucketIdx int) {
	if bw == nil || bucketIdx < 0 || bucketIdx >= len(bufWriterPools) {
		return
	}
	bw.Reset(io.Discard)
	bufWriterPools[bucketIdx].Put(bw)
}
