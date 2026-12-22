package videoprobe

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
)

const (
	ebmlIDSegment        uint32 = 0x18538067
	ebmlIDSeekHead       uint32 = 0x114D9B74
	ebmlIDSeek           uint32 = 0x4DBB
	ebmlIDSeekID         uint32 = 0x53AB
	ebmlIDSeekPosition   uint32 = 0x53AC
	ebmlIDInfo           uint32 = 0x1549A966
	ebmlIDTimestampScale uint32 = 0x2AD7B1
	ebmlIDDuration       uint32 = 0x4489
)

// ProbeMKVDuration 通过 HTTP Range 解析 Matroska/MKV 的 EBML Segment/Info 时长（秒，保留 3 位小数）。
func ProbeMKVDuration(ctx context.Context, reader RangeReader) (float64, error) {
	fileSize := reader.Size()
	if fileSize <= 16 {
		return 0, fmt.Errorf("MKV 文件过小 (%d 字节)", fileSize)
	}

	prefetchEnd := minInt64(fileSize-1, 65535)
	buf, err := reader.ReadRange(ctx, 0, prefetchEnd)
	if err != nil {
		return 0, fmt.Errorf("预读 MKV 头部失败: %w", err)
	}

	// 1. 顶层遍历寻找 Segment (0x18538067)
	pos := 0
	var segDataStart int64 = -1
	var segBufOffset int

	for pos < len(buf) {
		elemID, idLen, ok := readEBMLID(buf[pos:])
		if !ok {
			break
		}
		elemSize, sizeLen, unknownSize, ok := readEBMLSize(buf[pos+idLen:])
		if !ok {
			break
		}
		dataStart := pos + idLen + sizeLen
		if elemID == ebmlIDSegment {
			segDataStart = int64(dataStart)
			segBufOffset = dataStart
			break
		}
		if unknownSize || elemSize < 0 {
			break
		}
		next := dataStart + int(elemSize)
		if next <= pos || next > len(buf) {
			break
		}
		pos = next
	}

	if segDataStart < 0 {
		return 0, fmt.Errorf("未在 MKV 头部找到 EBML Segment 元素")
	}

	// 2. 在 Segment 前 64KB 内寻找 Info (0x1549A966) 与兜底 SeekHead (0x114D9B74)
	var seekInfoRelPos int64 = -1
	cur := segBufOffset
	for cur < len(buf) {
		elemID, idLen, ok := readEBMLID(buf[cur:])
		if !ok {
			break
		}
		elemSize, sizeLen, unknownSize, ok := readEBMLSize(buf[cur+idLen:])
		if !ok {
			break
		}
		dataStart := cur + idLen + sizeLen
		if elemID == ebmlIDInfo {
			var infoData []byte
			if !unknownSize && dataStart+int(elemSize) <= len(buf) {
				infoData = buf[dataStart : dataStart+int(elemSize)]
			} else if !unknownSize && elemSize > 0 && elemSize <= 65536 {
				// Info 跨越首次预读边界，补发一次精确 Range 请求
				absStart := int64(dataStart)
				absEnd := minInt64(fileSize-1, absStart+elemSize-1)
				fetched, rErr := reader.ReadRange(ctx, absStart, absEnd)
				if rErr == nil {
					infoData = fetched
				}
			} else {
				infoData = buf[dataStart:]
			}
			return parseMKVInfo(infoData)
		}

		if elemID == ebmlIDSeekHead && !unknownSize && dataStart+int(elemSize) <= len(buf) {
			if foundPos, ok := findInfoOffsetInSeekHead(buf[dataStart : dataStart+int(elemSize)]); ok {
				seekInfoRelPos = foundPos
			}
		}

		if unknownSize || elemSize < 0 {
			break
		}
		next := dataStart + int(elemSize)
		if next <= cur || next > len(buf) {
			break
		}
		cur = next
	}

	// 3. 若 Info 位于文件尾部，则按 SeekHead 记录的相对偏移再发起一次 Range 读取
	if seekInfoRelPos >= 0 {
		absOffset := segDataStart + seekInfoRelPos
		if absOffset < fileSize {
			readEnd := minInt64(fileSize-1, absOffset+16383)
			tailBuf, err := reader.ReadRange(ctx, absOffset, readEnd)
			if err != nil {
				return 0, fmt.Errorf("按 SeekHead 读取 MKV Info 失败: %w", err)
			}
			elemID, idLen, ok := readEBMLID(tailBuf)
			if ok && elemID == ebmlIDInfo {
				elemSize, sizeLen, unknownSize, ok2 := readEBMLSize(tailBuf[idLen:])
				if ok2 {
					start := idLen + sizeLen
					end := len(tailBuf)
					if !unknownSize && start+int(elemSize) < end {
						end = start + int(elemSize)
					}
					if start < end {
						return parseMKVInfo(tailBuf[start:end])
					}
				}
			}
		}
	}

	return 0, fmt.Errorf("未在 MKV 中找到有效的 Info/Duration 元素")
}

// findInfoOffsetInSeekHead 扫描 SeekHead 寻找指向 Info (0x1549A966) 的 Segment 相对偏移。
func findInfoOffsetInSeekHead(data []byte) (int64, bool) {
	pos := 0
	for pos < len(data) {
		elemID, idLen, ok := readEBMLID(data[pos:])
		if !ok {
			break
		}
		elemSize, sizeLen, unknownSize, ok := readEBMLSize(data[pos+idLen:])
		if !ok || unknownSize {
			break
		}
		start := pos + idLen + sizeLen
		end := start + int(elemSize)
		if end > len(data) {
			break
		}
		if elemID == ebmlIDSeek {
			if relPos, found := parseSeekEntry(data[start:end]); found {
				return relPos, true
			}
		}
		pos = end
	}
	return -1, false
}

// parseSeekEntry 解析单个 Seek 元素，若目标 ID 为 Info 则返回相对偏移。
func parseSeekEntry(data []byte) (int64, bool) {
	var targetID uint32
	var relPos int64 = -1
	pos := 0
	for pos < len(data) {
		elemID, idLen, ok := readEBMLID(data[pos:])
		if !ok {
			break
		}
		elemSize, sizeLen, unknownSize, ok := readEBMLSize(data[pos+idLen:])
		if !ok || unknownSize {
			break
		}
		start := pos + idLen + sizeLen
		end := start + int(elemSize)
		if end > len(data) {
			break
		}
		switch elemID {
		case ebmlIDSeekID:
			targetID = uint32(readBigEndianUint(data[start:end]))
		case ebmlIDSeekPosition:
			relPos = int64(readBigEndianUint(data[start:end]))
		}
		pos = end
	}
	if targetID == ebmlIDInfo && relPos >= 0 {
		return relPos, true
	}
	return -1, false
}

// parseMKVInfo 从 EBML Info 块提取 TimestampScale 与 Duration 并换算为秒。
func parseMKVInfo(info []byte) (float64, error) {
	var timestampScale uint64 = 1000000 // Matroska 规范默认 1,000,000 ns/tick
	var duration float64
	hasDuration := false

	pos := 0
	for pos < len(info) {
		elemID, idLen, ok := readEBMLID(info[pos:])
		if !ok {
			break
		}
		elemSize, sizeLen, unknownSize, ok := readEBMLSize(info[pos+idLen:])
		if !ok || unknownSize {
			break
		}
		start := pos + idLen + sizeLen
		end := start + int(elemSize)
		if end > len(info) {
			break
		}

		switch elemID {
		case ebmlIDTimestampScale:
			if v := readBigEndianUint(info[start:end]); v > 0 {
				timestampScale = v
			}
		case ebmlIDDuration:
			payload := info[start:end]
			switch len(payload) {
			case 4:
				duration = float64(math.Float32frombits(binary.BigEndian.Uint32(payload)))
				hasDuration = true
			case 8:
				duration = math.Float64frombits(binary.BigEndian.Uint64(payload))
				hasDuration = true
			}
		}
		pos = end
	}

	if !hasDuration || duration <= 0 {
		return 0, fmt.Errorf("MKV Info 中缺少有效 Duration 字段")
	}
	sec := duration * float64(timestampScale) / 1e9
	return math.Round(sec*1000) / 1000, nil
}

// readEBMLID 读取保留 VINT 标志位的 Element ID（1..4 字节）。
func readEBMLID(b []byte) (uint32, int, bool) {
	if len(b) == 0 || b[0] == 0 {
		return 0, 0, false
	}
	length := countLeadingZeros(b[0]) + 1
	if length > 4 || length > len(b) {
		return 0, 0, false
	}
	var id uint32
	for i := 0; i < length; i++ {
		id = (id << 8) | uint32(b[i])
	}
	return id, length, true
}

// readEBMLSize 读取去除首字节标志位后的 EBML Data Size（1..8 字节）。
func readEBMLSize(b []byte) (int64, int, bool, bool) {
	if len(b) == 0 || b[0] == 0 {
		return 0, 0, false, false
	}
	lz := countLeadingZeros(b[0])
	length := lz + 1
	if length > 8 || length > len(b) {
		return 0, 0, false, false
	}
	mask := byte(0xFF >> uint(length))
	val := uint64(b[0] & mask)
	allOnes := (b[0] & mask) == mask
	for i := 1; i < length; i++ {
		val = (val << 8) | uint64(b[i])
		if b[i] != 0xFF {
			allOnes = false
		}
	}
	return int64(val), length, allOnes, true
}

func countLeadingZeros(v byte) int {
	n := 0
	for mask := byte(0x80); mask != 0 && (v&mask) == 0; mask >>= 1 {
		n++
	}
	return n
}

func readBigEndianUint(b []byte) uint64 {
	var v uint64
	for _, x := range b {
		v = (v << 8) | uint64(x)
	}
	return v
}
