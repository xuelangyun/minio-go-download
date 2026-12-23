package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
)

// svgTemplate 与下方 SDF 栅格化渲染器采用完全一致的 256x256 几何坐标与色值，
// 保证浏览器 SVG favicon、ICO、Apple Touch Icon 与 Windows 二进制 .exe 图标视觉完全统一。
const svgTemplate = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 256 256" width="256" height="256" role="img" aria-label="MinIO 多盘高速下载系统">
  <defs>
    <linearGradient id="bgGrad" x1="12" y1="12" x2="244" y2="244" gradientUnits="userSpaceOnUse">
      <stop offset="0%" stop-color="#0f294a"/>
      <stop offset="52%" stop-color="#0b3b75"/>
      <stop offset="100%" stop-color="#071e3d"/>
    </linearGradient>
    <radialGradient id="ambientGlow" cx="128" cy="100" r="112" gradientUnits="userSpaceOnUse">
      <stop offset="0%" stop-color="#38bdf8" stop-opacity="0.24"/>
      <stop offset="100%" stop-color="#38bdf8" stop-opacity="0"/>
    </radialGradient>
    <linearGradient id="arrowGrad" x1="128" y1="44" x2="128" y2="155" gradientUnits="userSpaceOnUse">
      <stop offset="0%" stop-color="#bae6fd"/>
      <stop offset="48%" stop-color="#38bdf8"/>
      <stop offset="100%" stop-color="#0284c7"/>
    </linearGradient>
    <linearGradient id="drive1Grad" x1="128" y1="164" x2="128" y2="201" gradientUnits="userSpaceOnUse">
      <stop offset="0%" stop-color="#ffffff"/>
      <stop offset="100%" stop-color="#dbeafe"/>
    </linearGradient>
    <linearGradient id="drive2Grad" x1="56" y1="214" x2="200" y2="214" gradientUnits="userSpaceOnUse">
      <stop offset="0%" stop-color="#0ea5e9"/>
      <stop offset="100%" stop-color="#38bdf8"/>
    </linearGradient>
  </defs>

  <!-- 圆角深蓝徽章底板 -->
  <rect x="12" y="12" width="232" height="232" rx="54" fill="url(#bgGrad)"/>
  <rect x="12" y="12" width="232" height="232" rx="54" fill="url(#ambientGlow)"/>
  <rect x="13.25" y="13.25" width="229.5" height="229.5" rx="52.75" fill="none" stroke="#7dd3fc" stroke-opacity="0.26" stroke-width="2.5"/>

  <!-- 极速向下传输箭头 -->
  <rect x="112" y="44" width="32" height="72" rx="12" fill="url(#arrowGrad)"/>
  <polygon points="82,108 174,108 128,148" fill="url(#arrowGrad)" stroke="url(#arrowGrad)" stroke-width="14" stroke-linejoin="round"/>

  <!-- 多盘 SSD 堆叠底座（副盘） -->
  <rect x="56" y="207" width="144" height="14" rx="7" fill="url(#drive2Grad)" fill-opacity="0.78"/>

  <!-- 主 SSD 盘体与状态指示灯 -->
  <rect x="42" y="164" width="172" height="37" rx="12" fill="url(#drive1Grad)"/>
  <rect x="58" y="176.5" width="76" height="12" rx="6" fill="#0b3366"/>
  <circle cx="168" cy="182.5" r="6.5" fill="#0ea5e9"/>
  <circle cx="191" cy="182.5" r="6.5" fill="#10b981"/>
</svg>
`

type rgbaF struct {
	r, g, b, a float64
}

func hexColor(hex uint32, alpha float64) rgbaF {
	return rgbaF{
		r: float64((hex>>16)&0xFF) / 255.0,
		g: float64((hex>>8)&0xFF) / 255.0,
		b: float64(hex&0xFF) / 255.0,
		a: alpha,
	}
}

func lerpColor(c1, c2 rgbaF, t float64) rgbaF {
	if t <= 0 {
		return c1
	}
	if t >= 1 {
		return c2
	}
	return rgbaF{
		r: c1.r + (c2.r-c1.r)*t,
		g: c1.g + (c2.g-c1.g)*t,
		b: c1.b + (c2.b-c1.b)*t,
		a: c1.a + (c2.a-c1.a)*t,
	}
}

func over(dst, src rgbaF) rgbaF {
	outA := src.a + dst.a*(1.0-src.a)
	if outA <= 1e-9 {
		return rgbaF{}
	}
	return rgbaF{
		r: (src.r*src.a + dst.r*dst.a*(1.0-src.a)) / outA,
		g: (src.g*src.a + dst.g*dst.a*(1.0-src.a)) / outA,
		b: (src.b*src.a + dst.b*dst.a*(1.0-src.a)) / outA,
		a: outA,
	}
}

func sdRoundedBox(px, py, cx, cy, halfW, halfH, r float64) float64 {
	qx := math.Abs(px-cx) - (halfW - r)
	qy := math.Abs(py-cy) - (halfH - r)
	mx := math.Max(qx, 0)
	my := math.Max(qy, 0)
	return math.Hypot(mx, my) + math.Min(math.Max(qx, qy), 0) - r
}

func sdCircle(px, py, cx, cy, r float64) float64 {
	return math.Hypot(px-cx, py-cy) - r
}

func dot2(ax, ay, bx, by float64) float64 {
	return ax*bx + ay*by
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func sdTriangle(px, py, x0, y0, x1, y1, x2, y2 float64) float64 {
	e0x, e0y := x1-x0, y1-y0
	e1x, e1y := x2-x1, y2-y1
	e2x, e2y := x0-x2, y0-y2

	v0x, v0y := px-x0, py-y0
	v1x, v1y := px-x1, py-y1
	v2x, v2y := px-x2, py-y2

	t0 := clamp01(dot2(v0x, v0y, e0x, e0y) / dot2(e0x, e0y, e0x, e0y))
	pq0x, pq0y := v0x-e0x*t0, v0y-e0y*t0

	t1 := clamp01(dot2(v1x, v1y, e1x, e1y) / dot2(e1x, e1y, e1x, e1y))
	pq1x, pq1y := v1x-e1x*t1, v1y-e1y*t1

	t2 := clamp01(dot2(v2x, v2y, e2x, e2y) / dot2(e2x, e2y, e2x, e2y))
	pq2x, pq2y := v2x-e2x*t2, v2y-e2y*t2

	s := 1.0
	if e0x*e2y-e0y*e2x < 0 {
		s = -1.0
	}

	d0 := dot2(pq0x, pq0y, pq0x, pq0y)
	s0 := s * (v0x*e0y - v0y*e0x)
	d1 := dot2(pq1x, pq1y, pq1x, pq1y)
	s1 := s * (v1x*e1y - v1y*e1x)
	d2 := dot2(pq2x, pq2y, pq2x, pq2y)
	s2 := s * (v2x*e2y - v2y*e2x)

	minD := math.Min(d0, math.Min(d1, d2))
	minS := math.Min(s0, math.Min(s1, s2))
	if minS >= 0 {
		return -math.Sqrt(minD)
	}
	return math.Sqrt(minD)
}

func sampleIcon(x, y float64) rgbaF {
	// 1. 圆角徽章底板
	dBg := sdRoundedBox(x, y, 128, 128, 116, 116, 54)
	if dBg > 0 {
		return rgbaF{}
	}

	// 对角线线性渐变 (12,12) -> (244,244)
	tBg := clamp01(((x - 12) + (y - 12)) / (2.0 * 232.0))
	var c rgbaF
	if tBg < 0.52 {
		c = lerpColor(hexColor(0x0f294a, 1), hexColor(0x0b3b75, 1), tBg/0.52)
	} else {
		c = lerpColor(hexColor(0x0b3b75, 1), hexColor(0x071e3d, 1), (tBg-0.52)/0.48)
	}

	// 顶部径向氛围光晕
	glowDist := math.Hypot(x-128, y-100) / 112.0
	if glowDist < 1.0 {
		c = over(c, hexColor(0x38bdf8, 0.24*(1.0-glowDist)))
	}

	// 内描边高光 (inset 1.25px, stroke-width 2.5px -> dBg in [-2.5, 0])
	if dBg >= -2.5 {
		c = over(c, hexColor(0x7dd3fc, 0.26))
	}

	// 2. 极速向下传输箭头（箭杆 + 圆角三角形箭头合并）
	dShaft := sdRoundedBox(x, y, 128, 80, 16, 36, 12)
	dHead := sdTriangle(x, y, 82, 108, 174, 108, 128, 148) - 7.0
	if math.Min(dShaft, dHead) <= 0 {
		tArr := clamp01((y - 44.0) / (155.0 - 44.0))
		var ac rgbaF
		if tArr < 0.48 {
			ac = lerpColor(hexColor(0xbae6fd, 1), hexColor(0x38bdf8, 1), tArr/0.48)
		} else {
			ac = lerpColor(hexColor(0x38bdf8, 1), hexColor(0x0284c7, 1), (tArr-0.48)/0.52)
		}
		c = over(c, ac)
	}

	// 3. 副 SSD 托盘（多盘堆叠视觉层次）
	if sdRoundedBox(x, y, 128, 214, 72, 7, 7) <= 0 {
		tD2 := clamp01((x - 56.0) / 144.0)
		d2Col := lerpColor(hexColor(0x0ea5e9, 0.78), hexColor(0x38bdf8, 0.78), tD2)
		c = over(c, d2Col)
	}

	// 4. 主 SSD 盘体
	if sdRoundedBox(x, y, 128, 182.5, 86, 18.5, 12) <= 0 {
		tD1 := clamp01((y - 164.0) / 37.0)
		c = over(c, lerpColor(hexColor(0xffffff, 1), hexColor(0xdbeafe, 1), tD1))

		// 左侧盘槽镂空条
		if sdRoundedBox(x, y, 96, 182.5, 38, 6, 6) <= 0 {
			c = over(c, hexColor(0x0b3366, 1))
		}
		// 传输活跃指示灯（天蓝）
		if sdCircle(x, y, 168, 182.5, 6.5) <= 0 {
			c = over(c, hexColor(0x0ea5e9, 1))
		}
		// 在线健康指示灯（翡翠绿）
		if sdCircle(x, y, 191, 182.5, 6.5) <= 0 {
			c = over(c, hexColor(0x10b981, 1))
		}
	}

	return c
}

func renderIcon(size int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	const ss = 8 // 8x8 超采样抗锯齿（64 samples/pixel）
	scale := 256.0 / float64(size)
	invTotal := 1.0 / float64(ss*ss)

	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var pr, pg, pb, pa float64
			for sy := 0; sy < ss; sy++ {
				y := (float64(py) + (float64(sy)+0.5)/float64(ss)) * scale
				for sx := 0; sx < ss; sx++ {
					x := (float64(px) + (float64(sx)+0.5)/float64(ss)) * scale
					s := sampleIcon(x, y)
					pr += s.r * s.a
					pg += s.g * s.a
					pb += s.b * s.a
					pa += s.a
				}
			}
			pa *= invTotal
			if pa <= 1e-6 {
				img.SetNRGBA(px, py, color.NRGBA{})
				continue
			}
			r := clamp01((pr * invTotal) / pa)
			g := clamp01((pg * invTotal) / pa)
			b := clamp01((pb * invTotal) / pa)
			img.SetNRGBA(px, py, color.NRGBA{
				R: uint8(math.Round(r * 255.0)),
				G: uint8(math.Round(g * 255.0)),
				B: uint8(math.Round(b * 255.0)),
				A: uint8(math.Round(clamp01(pa) * 255.0)),
			})
		}
	}
	return img
}

type iconImageEntry struct {
	size    int
	payload []byte
}

func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// encodeBMPDIB 将 32 位 NRGBA 图像编码为 Windows ICO 标准的 DIB 载荷（BITMAPINFOHEADER + 底向上 BGRA + AND 掩码）。
func encodeBMPDIB(img *image.NRGBA) []byte {
	w := img.Bounds().Dx()
	h := img.Bounds().Dy()
	xorBytes := w * h * 4
	andRowBytes := ((w + 31) / 32) * 4
	andBytes := andRowBytes * h

	buf := bytes.NewBuffer(make([]byte, 0, 40+xorBytes+andBytes))
	// BITMAPINFOHEADER (40 bytes)
	_ = binary.Write(buf, binary.LittleEndian, uint32(40))             // biSize
	_ = binary.Write(buf, binary.LittleEndian, int32(w))               // biWidth
	_ = binary.Write(buf, binary.LittleEndian, int32(h*2))             // biHeight (XOR + AND)
	_ = binary.Write(buf, binary.LittleEndian, uint16(1))              // biPlanes
	_ = binary.Write(buf, binary.LittleEndian, uint16(32))             // biBitCount
	_ = binary.Write(buf, binary.LittleEndian, uint32(0))              // biCompression (BI_RGB)
	_ = binary.Write(buf, binary.LittleEndian, uint32(xorBytes+andBytes))
	_ = binary.Write(buf, binary.LittleEndian, int32(0))
	_ = binary.Write(buf, binary.LittleEndian, int32(0))
	_ = binary.Write(buf, binary.LittleEndian, uint32(0))
	_ = binary.Write(buf, binary.LittleEndian, uint32(0))

	// XOR 位图（从底行到顶行，BGRA 顺序）
	for y := h - 1; y >= 0; y-- {
		for x := 0; x < w; x++ {
			c := img.NRGBAAt(x, y)
			buf.WriteByte(c.B)
			buf.WriteByte(c.G)
			buf.WriteByte(c.R)
			buf.WriteByte(c.A)
		}
	}

	// AND 掩码（全透明像素置 1，其余置 0，兼顾老旧 GDI 渲染器）
	for y := h - 1; y >= 0; y-- {
		row := make([]byte, andRowBytes)
		for x := 0; x < w; x++ {
			if img.NRGBAAt(x, y).A == 0 {
				row[x/8] |= 1 << uint(7-(x%8))
			}
		}
		buf.Write(row)
	}
	return buf.Bytes()
}

func buildICO(entries []iconImageEntry) []byte {
	var buf bytes.Buffer
	// ICONDIR
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(len(entries)))

	offset := uint32(6 + 16*len(entries))
	for _, e := range entries {
		dim := uint8(e.size)
		if e.size >= 256 {
			dim = 0
		}
		buf.WriteByte(dim)
		buf.WriteByte(dim)
		buf.WriteByte(0) // bColorCount
		buf.WriteByte(0) // bReserved
		_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
		_ = binary.Write(&buf, binary.LittleEndian, uint16(32))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(e.payload)))
		_ = binary.Write(&buf, binary.LittleEndian, offset)
		offset += uint32(len(e.payload))
	}
	for _, e := range entries {
		buf.Write(e.payload)
	}
	return buf.Bytes()
}

func buildGroupIconResource(entries []iconImageEntry) []byte {
	var buf bytes.Buffer
	// GRPICONDIR
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(len(entries)))

	for i, e := range entries {
		dim := uint8(e.size)
		if e.size >= 256 {
			dim = 0
		}
		buf.WriteByte(dim)
		buf.WriteByte(dim)
		buf.WriteByte(0)
		buf.WriteByte(0)
		_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
		_ = binary.Write(&buf, binary.LittleEndian, uint16(32))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(e.payload)))
		_ = binary.Write(&buf, binary.LittleEndian, uint16(i+1)) // RT_ICON ID = 1..N
	}
	return buf.Bytes()
}

// buildWindowsAMD64Syso 构造符合 Microsoft PE/COFF 规范的 .rsrc 对象文件（IMAGE_FILE_MACHINE_AMD64），
// 供 `go build` 在 GOOS=windows GOARCH=amd64 时自动将多分辨率应用图标链接进 .exe。
func buildWindowsAMD64Syso(entries []iconImageEntry) []byte {
	const (
		rtIcon      uint32 = 3
		rtGroupIcon uint32 = 14
		langENUS    uint32 = 0x0409
		subdirFlag  uint32 = 0x80000000
	)

	groupPayload := buildGroupIconResource(entries)
	nIcons := len(entries)
	totalDataEntries := nIcons + 1

	// 计算 .rsrc 内各层级偏移：
	// Level 1: Root dir (16 + 2*8 = 32 bytes)
	// Level 2: RT_ICON name dir (16 + nIcons*8), RT_GROUP_ICON name dir (16 + 1*8 = 24)
	// Level 3: (nIcons + 1) 个 Language dir，每个 (16 + 1*8 = 24)
	// Data entries: (nIcons + 1) * 16 bytes
	// Payloads: 按 4 字节对齐顺序排列
	rootSize := uint32(16 + 2*8)
	iconNameDirOff := rootSize
	iconNameDirSize := uint32(16 + nIcons*8)
	groupNameDirOff := iconNameDirOff + iconNameDirSize
	groupNameDirSize := uint32(16 + 8)

	langDirsBase := groupNameDirOff + groupNameDirSize
	langDirSize := uint32(16 + 8)
	dataEntriesBase := langDirsBase + uint32(totalDataEntries)*langDirSize
	payloadsBase := dataEntriesBase + uint32(totalDataEntries)*16

	writeDirHeader := func(b *bytes.Buffer, idEntries uint16) {
		_ = binary.Write(b, binary.LittleEndian, uint32(0)) // Characteristics
		_ = binary.Write(b, binary.LittleEndian, uint32(0)) // TimeDateStamp
		_ = binary.Write(b, binary.LittleEndian, uint16(0)) // MajorVersion
		_ = binary.Write(b, binary.LittleEndian, uint16(0)) // MinorVersion
		_ = binary.Write(b, binary.LittleEndian, uint16(0)) // NumberOfNamedEntries
		_ = binary.Write(b, binary.LittleEndian, idEntries) // NumberOfIdEntries
	}
	writeDirEntry := func(b *bytes.Buffer, id, offset uint32) {
		_ = binary.Write(b, binary.LittleEndian, id)
		_ = binary.Write(b, binary.LittleEndian, offset)
	}

	var rsrc bytes.Buffer

	// Level 1: Type directory (IDs 必须升序: 3 < 14)
	writeDirHeader(&rsrc, 2)
	writeDirEntry(&rsrc, rtIcon, subdirFlag|iconNameDirOff)
	writeDirEntry(&rsrc, rtGroupIcon, subdirFlag|groupNameDirOff)

	// Level 2a: RT_ICON IDs (1..N)
	writeDirHeader(&rsrc, uint16(nIcons))
	for i := 0; i < nIcons; i++ {
		langOff := langDirsBase + uint32(i)*langDirSize
		writeDirEntry(&rsrc, uint32(i+1), subdirFlag|langOff)
	}

	// Level 2b: RT_GROUP_ICON ID (1)
	writeDirHeader(&rsrc, 1)
	writeDirEntry(&rsrc, 1, subdirFlag|(langDirsBase+uint32(nIcons)*langDirSize))

	// Level 3: Language directories
	for i := 0; i < totalDataEntries; i++ {
		writeDirHeader(&rsrc, 1)
		dataEntryOff := dataEntriesBase + uint32(i)*16
		writeDirEntry(&rsrc, langENUS, dataEntryOff)
	}

	// 预先计算每个载荷在 .rsrc 中的 4 字节对齐偏移
	allPayloads := make([][]byte, 0, totalDataEntries)
	for _, e := range entries {
		allPayloads = append(allPayloads, e.payload)
	}
	allPayloads = append(allPayloads, groupPayload)

	payloadOffsets := make([]uint32, totalDataEntries)
	curOff := payloadsBase
	for i, p := range allPayloads {
		payloadOffsets[i] = curOff
		curOff += uint32(len(p))
		if rem := curOff % 4; rem != 0 {
			curOff += 4 - rem
		}
	}

	// IMAGE_RESOURCE_DATA_ENTRY 列表，同时记录每条 OffsetToData 的重定位位置
	relocVAs := make([]uint32, totalDataEntries)
	for i, p := range allPayloads {
		relocVAs[i] = uint32(rsrc.Len())
		_ = binary.Write(&rsrc, binary.LittleEndian, payloadOffsets[i]) // OffsetToData (由 ADDR32NB 重定位为 RVA)
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(len(p)))    // Size
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0))         // CodePage
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0))         // Reserved
	}

	// 写入实际载荷字节（4 字节对齐填充 0）
	for _, p := range allPayloads {
		rsrc.Write(p)
		for rsrc.Len()%4 != 0 {
			rsrc.WriteByte(0)
		}
	}

	rsrcBytes := rsrc.Bytes()

	// 组装完整 COFF 对象文件
	const (
		coffHeaderSize  = 20
		secHeaderSize   = 40
		relocEntrySize  = 10
		machineAMD64    = 0x8664
		relAMD64Addr32N = 0x0003 // IMAGE_REL_AMD64_ADDR32NB
		scnRsrcFlags    = 0x40000040
	)
	rawDataPtr := uint32(coffHeaderSize + secHeaderSize)
	relocPtr := rawDataPtr + uint32(len(rsrcBytes))
	symTabPtr := relocPtr + uint32(len(relocVAs)*relocEntrySize)

	var coff bytes.Buffer
	// 1. COFF File Header
	_ = binary.Write(&coff, binary.LittleEndian, uint16(machineAMD64))
	_ = binary.Write(&coff, binary.LittleEndian, uint16(1))         // NumberOfSections
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))         // TimeDateStamp
	_ = binary.Write(&coff, binary.LittleEndian, symTabPtr)         // PointerToSymbolTable
	_ = binary.Write(&coff, binary.LittleEndian, uint32(1))         // NumberOfSymbols
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))         // SizeOfOptionalHeader
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))         // Characteristics

	// 2. Section Header (.rsrc)
	var secName [8]byte
	copy(secName[:], ".rsrc")
	coff.Write(secName[:])
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))                // VirtualSize
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))                // VirtualAddress
	_ = binary.Write(&coff, binary.LittleEndian, uint32(len(rsrcBytes)))   // SizeOfRawData
	_ = binary.Write(&coff, binary.LittleEndian, rawDataPtr)               // PointerToRawData
	_ = binary.Write(&coff, binary.LittleEndian, relocPtr)                 // PointerToRelocations
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))                // PointerToLinenumbers
	_ = binary.Write(&coff, binary.LittleEndian, uint16(len(relocVAs)))    // NumberOfRelocations
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))                // NumberOfLinenumbers
	_ = binary.Write(&coff, binary.LittleEndian, uint32(scnRsrcFlags))     // Characteristics

	// 3. Raw .rsrc data
	coff.Write(rsrcBytes)

	// 4. Relocations
	for _, va := range relocVAs {
		_ = binary.Write(&coff, binary.LittleEndian, va)
		_ = binary.Write(&coff, binary.LittleEndian, uint32(0)) // Symbol 0 (.rsrc)
		_ = binary.Write(&coff, binary.LittleEndian, uint16(relAMD64Addr32N))
	}

	// 5. Symbol Table (1 symbol: .rsrc static section symbol)
	coff.Write(secName[:])
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0)) // Value
	_ = binary.Write(&coff, binary.LittleEndian, int16(1))  // SectionNumber (1-based)
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0)) // Type
	coff.WriteByte(3)                                       // StorageClass = IMAGE_SYM_CLASS_STATIC
	coff.WriteByte(0)                                       // NumberOfAuxSymbols

	// 6. String Table (空表，长度字段为 4)
	_ = binary.Write(&coff, binary.LittleEndian, uint32(4))

	return coff.Bytes()
}

func mustWriteFile(path string, data []byte) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		panic(err)
	}
	fmt.Printf("  wrote %-40s (%d bytes)\n", path, len(data))
}

func main() {
	fmt.Println("Generating unified application icons...")

	// 1. 生成浏览器 SVG 图标
	mustWriteFile(filepath.Join("web", "public", "favicon.svg"), []byte(svgTemplate))

	// 2. 生成多分辨率 ICO（小尺寸用 32-bit DIB 保证老 API 兼容，128/256 用 PNG 压缩减小体积）
	icoSizes := []int{16, 24, 32, 48, 64, 128, 256}
	entries := make([]iconImageEntry, 0, len(icoSizes))
	for _, sz := range icoSizes {
		img := renderIcon(sz)
		var payload []byte
		var err error
		if sz >= 128 {
			payload, err = encodePNG(img)
			if err != nil {
				panic(err)
			}
		} else {
			payload = encodeBMPDIB(img)
		}
		entries = append(entries, iconImageEntry{size: sz, payload: payload})
	}

	icoData := buildICO(entries)
	mustWriteFile(filepath.Join("web", "public", "favicon.ico"), icoData)

	// 3. 生成 Apple Touch / 书签高清 PNG (180x180)
	touchPNG, err := encodePNG(renderIcon(180))
	if err != nil {
		panic(err)
	}
	mustWriteFile(filepath.Join("web", "public", "apple-touch-icon.png"), touchPNG)

	// 4. 生成 Windows amd64 二进制资源对象 (.syso)
	sysoData := buildWindowsAMD64Syso(entries)
	mustWriteFile(filepath.Join("cmd", "server", "rsrc_windows_amd64.syso"), sysoData)

	fmt.Println("Done.")
}
