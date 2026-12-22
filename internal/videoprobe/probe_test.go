package videoprobe

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"testing"
)

type memRangeReader struct {
	data []byte
}

func (m *memRangeReader) Size() int64 {
	return int64(len(m.data))
}

func (m *memRangeReader) ReadRange(_ context.Context, start, end int64) ([]byte, error) {
	if end >= int64(len(m.data)) {
		end = int64(len(m.data)) - 1
	}
	return append([]byte(nil), m.data[start:end+1]...), nil
}

// buildSyntheticMP4 构造带尾部 moov/mvhd 的测试 MP4 数据（验证跳过 mdat 跳转能力）。
func buildSyntheticMP4(timescale uint32, duration uint32, tailMoov bool) []byte {
	var buf bytes.Buffer

	// ftyp box (16 bytes)
	ftyp := make([]byte, 16)
	binary.BigEndian.PutUint32(ftyp[0:4], 16)
	copy(ftyp[4:8], "ftyp")
	copy(ftyp[8:12], "isom")

	// mvhd box (version=0, payload 20 bytes -> total 28 bytes)
	mvhd := make([]byte, 28)
	binary.BigEndian.PutUint32(mvhd[0:4], 28)
	copy(mvhd[4:8], "mvhd")
	mvhd[8] = 0 // version 0
	binary.BigEndian.PutUint32(mvhd[8+12:8+16], timescale)
	binary.BigEndian.PutUint32(mvhd[8+16:8+20], duration)

	// moov box
	moov := make([]byte, 8+len(mvhd))
	binary.BigEndian.PutUint32(moov[0:4], uint32(len(moov)))
	copy(moov[4:8], "moov")
	copy(moov[8:], mvhd)

	// mdat box (80KB 超过 64KB 预读，用于测试远程跳转尾部 moov)
	mdat := make([]byte, 80*1024)
	binary.BigEndian.PutUint32(mdat[0:4], uint32(len(mdat)))
	copy(mdat[4:8], "mdat")

	buf.Write(ftyp)
	if tailMoov {
		buf.Write(mdat)
		buf.Write(moov)
	} else {
		buf.Write(moov)
		buf.Write(mdat)
	}
	return buf.Bytes()
}

// buildSyntheticMKV 构造带 Segment/Info/TimestampScale/Duration 的测试 MKV 数据。
func buildSyntheticMKV(tsScale uint32, durationTicks float64) []byte {
	var infoBody bytes.Buffer
	// TimestampScale (0x2AD7B1), size=4
	infoBody.Write([]byte{0x2A, 0xD7, 0xB1, 0x84})
	tsBytes := make([]byte, 4)
	binary.BigEndian.PutUint32(tsBytes, tsScale)
	infoBody.Write(tsBytes)

	// Duration (0x4489), size=8 (float64)
	infoBody.Write([]byte{0x44, 0x89, 0x88})
	durBytes := make([]byte, 8)
	binary.BigEndian.PutUint64(durBytes, math.Float64bits(durationTicks))
	infoBody.Write(durBytes)

	var segBody bytes.Buffer
	// Info (0x1549A966)
	segBody.Write([]byte{0x15, 0x49, 0xA9, 0x66})
	segBody.WriteByte(byte(0x80 | infoBody.Len()))
	segBody.Write(infoBody.Bytes())

	var full bytes.Buffer
	// EBML Header (0x1A45DFA3), size=4
	full.Write([]byte{0x1A, 0x45, 0xDF, 0xA3, 0x84, 0x42, 0x86, 0x81, 0x01})
	// Segment (0x18538067)
	full.Write([]byte{0x18, 0x53, 0x80, 0x67})
	full.WriteByte(byte(0x80 | segBody.Len()))
	full.Write(segBody.Bytes())
	return full.Bytes()
}

func TestProbeMP4HeadAndTailMoov(t *testing.T) {
	ctx := context.Background()
	for _, tail := range []bool{false, true} {
		raw := buildSyntheticMP4(1000, 15234, tail)
		res := ProbeVideoWithReader(ctx, "camera_head_color.mp4", &memRangeReader{data: raw})
		if res.ErrorMsg != "" {
			t.Fatalf("tail=%v MP4 探测失败: %s", tail, res.ErrorMsg)
		}
		if res.DurationSec != 15.234 {
			t.Fatalf("tail=%v 期望时长 15.234，实际 %.3f", tail, res.DurationSec)
		}
	}
}

func TestProbeMKVDuration(t *testing.T) {
	ctx := context.Background()
	raw := buildSyntheticMKV(1000000, 23456.7)
	res := ProbeVideoWithReader(ctx, "depth.mkv", &memRangeReader{data: raw})
	if res.ErrorMsg != "" {
		t.Fatalf("MKV 探测失败: %s", res.ErrorMsg)
	}
	if res.DurationSec != 23.457 {
		t.Fatalf("期望时长 23.457，实际 %.3f", res.DurationSec)
	}
}

func TestSelectRepresentativeVideo(t *testing.T) {
	chosen, ok := SelectRepresentativeVideo("kupasi_v21", []VideoCandidate{
		{Key: "a/camera_hand_right_color.mp4", Size: 1000},
		{Key: "a/camera_head_color.mp4", Size: 2000},
	})
	if !ok || chosen.Key != "a/camera_head_color.mp4" {
		t.Fatalf("银河2.1 代表视频选择错误: %+v", chosen)
	}

	chosen22, ok := SelectRepresentativeVideo("galbot_v22", []VideoCandidate{
		{Key: "b/camera_head_right_color.mp4", Size: 5000},
		{Key: "b/camera_head_left_color.mp4", Size: 0},
	})
	if !ok || chosen22.Key != "b/camera_head_left_color.mp4" {
		t.Fatalf("银河2.2 最高优先级 0 字节文件应仍被选中以便报异常: %+v", chosen22)
	}
}
