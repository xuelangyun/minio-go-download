package downloader

import "sync"

const (
	// DefaultWriteBufSize 单文件顺序写缓冲区大小（4 MiB，针对 USB-NVMe 减少系统调用）。
	DefaultWriteBufSize = 4 * 1024 * 1024
	// StreamCopyBufSize 流式拷贝块大小（512 KiB）。
	StreamCopyBufSize = 512 * 1024
)

var (
	// copyBufPool 复用 512KB 流拷贝切片，避免高频 GC 抖动。
	copyBufPool = sync.Pool{
		New: func() any {
			buf := make([]byte, StreamCopyBufSize)
			return &buf
		},
	}

	// writeBufPool 复用 4MB 顺序写缓冲切片。
	writeBufPool = sync.Pool{
		New: func() any {
			buf := make([]byte, DefaultWriteBufSize)
			return &buf
		},
	}
)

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

// acquireWriteBuf 从池中借出 4MB 写缓冲区。
func acquireWriteBuf() *[]byte {
	return writeBufPool.Get().(*[]byte)
}

// releaseWriteBuf 归还 4MB 写缓冲区。
func releaseWriteBuf(b *[]byte) {
	if b != nil {
		writeBufPool.Put(b)
	}
}
