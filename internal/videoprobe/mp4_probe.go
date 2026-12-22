package videoprobe

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
)

const (
	mp4PrefetchBytes int64 = 65536  // 首次预读 64KB，覆盖绝大多数 faststart 视频
	mp4MaxMoovRead   int64 = 262144 // 读取 moov 子树的上限 256KB
	mp4MaxBoxHops          = 32     // 顶层 Box 最大跳转次数（防恶意/损坏文件死循环）
)

// ProbeMP4Duration 通过 HTTP Range 解析 ISO-BMFF (MP4/MOV) 的 moov/mvhd 时长（单位：秒，保留 3 位小数）。
func ProbeMP4Duration(ctx context.Context, reader RangeReader) (float64, error) {
	fileSize := reader.Size()
	if fileSize <= 8 {
		return 0, fmt.Errorf("MP4/MOV 文件过小 (%d 字节)", fileSize)
	}

	// 1. 首次预读 0..64KB
	prefetchEnd := minInt64(fileSize-1, mp4PrefetchBytes-1)
	headBuf, err := reader.ReadRange(ctx, 0, prefetchEnd)
	if err != nil {
		return 0, fmt.Errorf("预读 MP4 头部失败: %w", err)
	}

	var offset int64
	for hop := 0; hop < mp4MaxBoxHops && offset+8 <= fileSize; hop++ {
		// 读取 16 字节以同时覆盖 32-bit 与 64-bit largesize Box 头
		hdrBytes, err := readFromCacheOrRange(ctx, reader, headBuf, offset, minInt64(16, fileSize-offset))
		if err != nil {
			return 0, fmt.Errorf("读取 MP4 Box 头失败(offset=%d): %w", offset, err)
		}
		if len(hdrBytes) < 8 {
			break
		}

		size32 := binary.BigEndian.Uint32(hdrBytes[0:4])
		boxType := string(hdrBytes[4:8])
		headerLen := int64(8)
		var boxSize int64

		switch size32 {
		case 0:
			// size == 0 表示该 Box 延续至文件末尾
			boxSize = fileSize - offset
		case 1:
			if len(hdrBytes) < 16 {
				return 0, fmt.Errorf("64位 MP4 Box 头部不完整(offset=%d)", offset)
			}
			large := binary.BigEndian.Uint64(hdrBytes[8:16])
			headerLen = 16
			boxSize = int64(large)
		default:
			boxSize = int64(size32)
		}

		if boxSize < headerLen || offset+boxSize > fileSize {
			return 0, fmt.Errorf("非法 MP4 Box 尺寸(type=%s size=%d offset=%d fileSize=%d)", boxType, boxSize, offset, fileSize)
		}

		if boxType == "moov" {
			payloadOffset := offset + headerLen
			payloadLen := boxSize - headerLen
			readLen := minInt64(payloadLen, mp4MaxMoovRead)
			moovPayload, err := readFromCacheOrRange(ctx, reader, headBuf, payloadOffset, readLen)
			if err != nil {
				return 0, fmt.Errorf("读取 MP4 moov 内容失败: %w", err)
			}
			return parseMvhdFromMoov(moovPayload)
		}

		// 跳过 mdat/ftyp/free 等非 moov Box，兼容 moov 位于文件尾部的封装
		offset += boxSize
	}

	return 0, fmt.Errorf("未在 MP4/MOV 中找到有效的 moov/mvhd Box")
}

// parseMvhdFromMoov 在 moov 子节点中定位 mvhd 并计算精确秒数。
func parseMvhdFromMoov(moov []byte) (float64, error) {
	pos := 0
	for pos+8 <= len(moov) {
		size32 := binary.BigEndian.Uint32(moov[pos : pos+4])
		boxType := string(moov[pos+4 : pos+8])
		hdrLen := 8
		var boxSize int64

		switch size32 {
		case 0:
			boxSize = int64(len(moov) - pos)
		case 1:
			if pos+16 > len(moov) {
				return 0, fmt.Errorf("moov 内 64 位子 Box 头截断")
			}
			boxSize = int64(binary.BigEndian.Uint64(moov[pos+8 : pos+16]))
			hdrLen = 16
		default:
			boxSize = int64(size32)
		}

		if boxSize < int64(hdrLen) {
			return 0, fmt.Errorf("moov 内子 Box 尺寸异常(%s: %d)", boxType, boxSize)
		}

		if boxType == "mvhd" {
			payloadStart := pos + hdrLen
			payloadEnd := pos + int(boxSize)
			if payloadEnd > len(moov) {
				payloadEnd = len(moov)
			}
			return parseMvhdPayload(moov[payloadStart:payloadEnd])
		}

		if pos+int(boxSize) > len(moov) {
			break
		}
		pos += int(boxSize)
	}
	return 0, fmt.Errorf("moov 内未找到 mvhd Box")
}

// parseMvhdPayload 解析 mvhd FullBox（支持 version=0 与 version=1）。
func parseMvhdPayload(payload []byte) (float64, error) {
	if len(payload) < 20 {
		return 0, fmt.Errorf("mvhd 内容长度不足(%d)", len(payload))
	}
	version := payload[0]
	var timescale uint32
	var duration uint64

	switch version {
	case 0:
		if len(payload) < 20 {
			return 0, fmt.Errorf("mvhd v0 长度不足")
		}
		timescale = binary.BigEndian.Uint32(payload[12:16])
		duration = uint64(binary.BigEndian.Uint32(payload[16:20]))
	case 1:
		if len(payload) < 32 {
			return 0, fmt.Errorf("mvhd v1 长度不足")
		}
		timescale = binary.BigEndian.Uint32(payload[20:24])
		duration = binary.BigEndian.Uint64(payload[24:32])
	default:
		return 0, fmt.Errorf("不支持的 mvhd 版本: %d", version)
	}

	if timescale == 0 || duration == 0 {
		return 0, fmt.Errorf("mvhd timescale(%d) 或 duration(%d) 无效", timescale, duration)
	}
	sec := float64(duration) / float64(timescale)
	return math.Round(sec*1000) / 1000, nil
}

// readFromCacheOrRange 优先命中首次预读缓存，未命中时再发起 HTTP Range 请求。
func readFromCacheOrRange(ctx context.Context, reader RangeReader, headBuf []byte, offset, length int64) ([]byte, error) {
	if length <= 0 {
		return nil, nil
	}
	if offset >= 0 && offset+length <= int64(len(headBuf)) {
		return headBuf[offset : offset+length], nil
	}
	return reader.ReadRange(ctx, offset, offset+length-1)
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}
