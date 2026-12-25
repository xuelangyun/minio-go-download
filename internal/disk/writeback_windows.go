//go:build windows

package disk

import "os"

const (
	// DefaultWritebackWindowBytes 跨平台常量对齐（Windows 下 FileWriteback 为直通包装）。
	DefaultWritebackWindowBytes int64 = 32 * 1024 * 1024
	// SerialWritebackWindowBytes 串行顺序写模式下的大滑窗回写阈值跨平台常量对齐（128 MiB）。
	SerialWritebackWindowBytes int64 = 128 * 1024 * 1024
	// MinWritebackFileBytes 跨平台常量对齐。
	MinWritebackFileBytes int64 = 4 * 1024 * 1024
)

// FileWriteback Windows 下作为零额外系统调用开销的文件直通包装器。
type FileWriteback struct {
	f *os.File
}

// NewFileWriteback 创建直通文件写入包装器。
func NewFileWriteback(f *os.File, _ int64) *FileWriteback {
	return &FileWriteback{f: f}
}

// Write 直接委托给底层 *os.File.Write。
func (w *FileWriteback) Write(p []byte) (int, error) {
	return w.f.Write(p)
}

// Finish Windows 下为空操作。
func (w *FileWriteback) Finish(_ bool) {}

// Close Windows 下为空操作，保持跨平台接口一致。
func (w *FileWriteback) Close() {}

// FinishFileWriteback Windows 下为空操作。
func FinishFileWriteback(_ *os.File, _ int64, _ bool) {}
