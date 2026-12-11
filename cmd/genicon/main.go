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
	"os/exec"
	"path/filepath"
)

// sdfRoundedBox computes signed distance from point (px, py) to axis-aligned box [x0, y0, x1, y1] with corner radius r.
func sdfRoundedBox(px, py, x0, y0, x1, y1, r float64) float64 {
	cx := (x0 + x1) * 0.5
	cy := (y0 + y1) * 0.5
	hx := (x1-x0)*0.5 - r
	hy := (y1-y0)*0.5 - r
	dx := math.Abs(px-cx) - hx
	dy := math.Abs(py-cy) - hy
	outDist := math.Hypot(math.Max(dx, 0), math.Max(dy, 0))
	inDist := math.Min(math.Max(dx, dy), 0)
	return outDist + inDist - r
}

func smoothAlpha(dist, aaWidth float64) float64 {
	if dist >= aaWidth {
		return 0
	}
	if dist <= -aaWidth {
		return 1
	}
	return (aaWidth - dist) / (2 * aaWidth)
}

func lerp(a, b, t float64) float64 {
	return a + (b-a)*t
}

// renderDeskLinkIcon renders the unified blue squircle + overlapping dual-screen DeskLink icon at size x size
// using 2x2 supersampled SDF anti-aliasing in normalized [0..64] design space.
func renderDeskLinkIcon(size int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	scale := 64.0 / float64(size)
	aa := 0.45 * scale
	offsets := [2]float64{0.25, 0.75}

	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var accR, accG, accB, accA float64

			for _, oy := range offsets {
				for _, ox := range offsets {
					fx := (float64(px) + ox) * scale
					fy := (float64(py) + oy) * scale

					bgDist := sdfRoundedBox(fx, fy, 4.0, 4.0, 60.0, 60.0, 14.0)
					bgA := smoothAlpha(bgDist, aa)
					if bgA <= 0 {
						continue
					}

					// Blue vertical gradient (#0A8CFF -> #0068DC)
					t := math.Max(0, math.Min(1, (fy-4.0)/56.0))
					r := lerp(10, 0, t)
					g := lerp(140, 104, t)
					b := lerp(255, 220, t)

					// Back screen frame (top-right: [23..51, 14..35], cutout [27..47, 18..31])
					backOuterA := smoothAlpha(sdfRoundedBox(fx, fy, 23.0, 14.0, 51.0, 35.0, 2.4), aa)
					backInnerA := smoothAlpha(sdfRoundedBox(fx, fy, 26.8, 17.8, 47.2, 31.2, 1.1), aa)
					backRingA := math.Max(0, backOuterA-backInnerA)

					r = lerp(r, 255, backRingA)
					g = lerp(g, 255, backRingA)
					b = lerp(b, 255, backRingA)

					// Front screen card (bottom-left: [13..41, 27..49], screen tint [16.8..37.2, 31.8..45.2])
					frontOuterA := smoothAlpha(sdfRoundedBox(fx, fy, 13.0, 27.0, 41.0, 49.0, 2.5), aa)
					if frontOuterA > 0 {
						// Mask out back ring behind front card with a subtle clean gap
						r = lerp(r, 255, frontOuterA)
						g = lerp(g, 255, frontOuterA)
						b = lerp(b, 255, frontOuterA)

						frontScreenA := smoothAlpha(sdfRoundedBox(fx, fy, 16.8, 31.8, 37.2, 45.2, 1.1), aa)
						if frontScreenA > 0 {
							r = lerp(r, 225, frontScreenA)
							g = lerp(g, 240, frontScreenA)
							b = lerp(b, 255, frontScreenA)
						}
					}

					// Premultiplied accumulation for clean edge compositing
					accR += r * bgA
					accG += g * bgA
					accB += b * bgA
					accA += bgA
				}
			}

			if accA > 0 {
				finalA := accA / 4.0
				finalR := accR / accA
				finalG := accG / accA
				finalB := accB / accA
				img.SetNRGBA(px, py, color.NRGBA{
					R: uint8(math.Round(math.Max(0, math.Min(255, finalR)))),
					G: uint8(math.Round(math.Max(0, math.Min(255, finalG)))),
					B: uint8(math.Round(math.Max(0, math.Min(255, finalB)))),
					A: uint8(math.Round(math.Max(0, math.Min(255, finalA*255.0)))),
				})
			}
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

type iconFrame struct {
	size int
	png  []byte
}

func buildICO(frames []iconFrame) []byte {
	var out bytes.Buffer
	// ICONDIR header (6 bytes)
	_ = binary.Write(&out, binary.LittleEndian, uint16(0))
	_ = binary.Write(&out, binary.LittleEndian, uint16(1)) // 1 = ICO
	_ = binary.Write(&out, binary.LittleEndian, uint16(len(frames)))

	offset := uint32(6 + 16*len(frames))
	for _, f := range frames {
		wByte := uint8(f.size)
		hByte := uint8(f.size)
		if f.size >= 256 {
			wByte, hByte = 0, 0
		}
		out.WriteByte(wByte)
		out.WriteByte(hByte)
		out.WriteByte(0) // palette
		out.WriteByte(0) // reserved
		_ = binary.Write(&out, binary.LittleEndian, uint16(1))  // planes
		_ = binary.Write(&out, binary.LittleEndian, uint16(32)) // bpp
		_ = binary.Write(&out, binary.LittleEndian, uint32(len(f.png)))
		_ = binary.Write(&out, binary.LittleEndian, offset)
		offset += uint32(len(f.png))
	}
	for _, f := range frames {
		out.Write(f.png)
	}
	return out.Bytes()
}

// buildWindowsAMD64Syso builds a COFF amd64 object file (.syso) with a .rsrc section containing
// RT_ICON (type 3, IDs 1..N) and RT_GROUP_ICON (type 14, ID 1), relocated with IMAGE_REL_AMD64_ADDR32NB.
func buildWindowsAMD64Syso(frames []iconFrame) []byte {
	nIcons := len(frames)

	// Build GRPICONDIR payload for RT_GROUP_ICON (ID 1): 6 + 14*nIcons bytes
	var grp bytes.Buffer
	_ = binary.Write(&grp, binary.LittleEndian, uint16(0))
	_ = binary.Write(&grp, binary.LittleEndian, uint16(1))
	_ = binary.Write(&grp, binary.LittleEndian, uint16(nIcons))
	for i, f := range frames {
		wByte := uint8(f.size)
		hByte := uint8(f.size)
		if f.size >= 256 {
			wByte, hByte = 0, 0
		}
		grp.WriteByte(wByte)
		grp.WriteByte(hByte)
		grp.WriteByte(0)
		grp.WriteByte(0)
		_ = binary.Write(&grp, binary.LittleEndian, uint16(1))
		_ = binary.Write(&grp, binary.LittleEndian, uint16(32))
		_ = binary.Write(&grp, binary.LittleEndian, uint32(len(f.png)))
		_ = binary.Write(&grp, binary.LittleEndian, uint16(i+1)) // nID = 1..N
	}
	grpBytes := grp.Bytes()

	// Resource tree layout inside .rsrc:
	// Level 1 (Type dir): 16 + 2*8 = 32 bytes (Type 3 = RT_ICON, Type 14 = RT_GROUP_ICON)
	// Level 2 (Name/ID dirs):
	//   - RT_ICON dir:       16 + nIcons*8 bytes
	//   - RT_GROUP_ICON dir: 16 + 1*8 = 24 bytes
	// Level 3 (Language dirs, 0x0409):
	//   - (nIcons + 1) dirs, each 16 + 1*8 = 24 bytes
	// Data Entries:
	//   - (nIcons + 1) IMAGE_RESOURCE_DATA_ENTRY structs, each 16 bytes
	// Raw payloads (8-byte aligned):
	//   - frames[0..nIcons-1].png, then grpBytes
	var rsrc bytes.Buffer
	const dirFlag = 0x80000000

	offTypeDir := uint32(0)
	_ = offTypeDir
	offIconIDDir := uint32(32)
	offGrpIDDir := offIconIDDir + uint32(16+nIcons*8)
	offLangDirs := offGrpIDDir + 24
	totalItems := nIcons + 1
	offDataEntries := offLangDirs + uint32(totalItems*24)
	offPayloads := (offDataEntries + uint32(totalItems*16) + 7) &^ 7

	writeDirHeader := func(numIDEntries uint16) {
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0)) // Characteristics
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0)) // TimeDateStamp
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // MajorVersion
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // MinorVersion
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // NumberOfNamedEntries
		_ = binary.Write(&rsrc, binary.LittleEndian, numIDEntries)
	}
	writeDirEntry := func(id uint32, target uint32, isSubdir bool) {
		_ = binary.Write(&rsrc, binary.LittleEndian, id)
		if isSubdir {
			target |= dirFlag
		}
		_ = binary.Write(&rsrc, binary.LittleEndian, target)
	}

	// Level 1: Root Type Directory (3 = RT_ICON, 14 = RT_GROUP_ICON; sorted ascending by ID!)
	writeDirHeader(2)
	writeDirEntry(3, offIconIDDir, true)
	writeDirEntry(14, offGrpIDDir, true)

	// Level 2a: RT_ICON ID Directory (IDs 1..nIcons)
	writeDirHeader(uint16(nIcons))
	for i := 0; i < nIcons; i++ {
		writeDirEntry(uint32(i+1), offLangDirs+uint32(i*24), true)
	}

	// Level 2b: RT_GROUP_ICON ID Directory (ID 1)
	writeDirHeader(1)
	writeDirEntry(1, offLangDirs+uint32(nIcons*24), true)

	// Level 3: Language Directories (lang 0x0409 en-US / neutral)
	for i := 0; i < totalItems; i++ {
		writeDirHeader(1)
		writeDirEntry(0x0409, offDataEntries+uint32(i*16), false)
	}

	// Compute payload offsets and record relocation positions
	payloads := make([][]byte, 0, totalItems)
	for _, f := range frames {
		payloads = append(payloads, f.png)
	}
	payloads = append(payloads, grpBytes)

	relocOffsets := make([]uint32, 0, totalItems)
	curPayloadOff := offPayloads
	payloadOffsets := make([]uint32, totalItems)
	for i, p := range payloads {
		payloadOffsets[i] = curPayloadOff
		curPayloadOff = (curPayloadOff + uint32(len(p)) + 7) &^ 7
	}

	// Write IMAGE_RESOURCE_DATA_ENTRY structs
	for i, p := range payloads {
		relocOffsets = append(relocOffsets, uint32(rsrc.Len()))
		_ = binary.Write(&rsrc, binary.LittleEndian, payloadOffsets[i]) // OffsetToData (relocated by ADDR32NB)
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(len(p)))    // Size
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0))         // CodePage
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0))         // Reserved
	}

	// Pad to offPayloads and write payload bytes
	for uint32(rsrc.Len()) < offPayloads {
		rsrc.WriteByte(0)
	}
	for i, p := range payloads {
		for uint32(rsrc.Len()) < payloadOffsets[i] {
			rsrc.WriteByte(0)
		}
		rsrc.Write(p)
	}
	for rsrc.Len()%8 != 0 {
		rsrc.WriteByte(0)
	}
	rsrcData := rsrc.Bytes()

	// Assemble COFF Object File (20-byte FileHeader + 40-byte SectionHeader + rsrcData + Relocs + 18-byte Symbol + 4-byte StringTable)
	var coff bytes.Buffer
	ptrRawData := uint32(20 + 40)
	ptrRelocs := ptrRawData + uint32(len(rsrcData))
	ptrSymTab := ptrRelocs + uint32(len(relocOffsets)*10)

	// IMAGE_FILE_HEADER (20 bytes)
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0x8664)) // IMAGE_FILE_MACHINE_AMD64
	_ = binary.Write(&coff, binary.LittleEndian, uint16(1))      // NumberOfSections = 1
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))      // TimeDateStamp
	_ = binary.Write(&coff, binary.LittleEndian, ptrSymTab)      // PointerToSymbolTable
	_ = binary.Write(&coff, binary.LittleEndian, uint32(1))      // NumberOfSymbols = 1
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))      // SizeOfOptionalHeader
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))      // Characteristics

	// IMAGE_SECTION_HEADER (40 bytes)
	var secName [8]byte
	copy(secName[:], ".rsrc")
	coff.Write(secName[:])
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))                    // VirtualSize
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))                    // VirtualAddress
	_ = binary.Write(&coff, binary.LittleEndian, uint32(len(rsrcData)))        // SizeOfRawData
	_ = binary.Write(&coff, binary.LittleEndian, ptrRawData)                   // PointerToRawData
	_ = binary.Write(&coff, binary.LittleEndian, ptrRelocs)                    // PointerToRelocations
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))                    // PointerToLinenumbers
	_ = binary.Write(&coff, binary.LittleEndian, uint16(len(relocOffsets)))    // NumberOfRelocations
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))                    // NumberOfLinenumbers
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0x40000040))           // IMAGE_SCN_CNT_INITIALIZED_DATA | IMAGE_SCN_MEM_READ

	// Section raw data
	coff.Write(rsrcData)

	// COFF Relocations (10 bytes each): VirtualAddress(4), SymbolTableIndex(4), Type(2)
	for _, roff := range relocOffsets {
		_ = binary.Write(&coff, binary.LittleEndian, roff)
		_ = binary.Write(&coff, binary.LittleEndian, uint32(0))      // symbol 0 (.rsrc)
		_ = binary.Write(&coff, binary.LittleEndian, uint16(0x0003)) // IMAGE_REL_AMD64_ADDR32NB
	}

	// COFF Symbol 0 (18 bytes): ".rsrc" section static symbol
	coff.Write(secName[:])
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0)) // Value = 0
	_ = binary.Write(&coff, binary.LittleEndian, int16(1))  // SectionNumber = 1
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0)) // Type = 0
	coff.WriteByte(3)                                       // StorageClass = IMAGE_SYM_CLASS_STATIC
	coff.WriteByte(0)                                       // NumberOfAuxSymbols = 0

	// Empty COFF String Table (4 bytes = uint32(4))
	_ = binary.Write(&coff, binary.LittleEndian, uint32(4))

	return coff.Bytes()
}

func buildAppleICNSFallback(pngBySize map[int][]byte) []byte {
	chunks := []struct {
		code string
		size int
	}{
		{"icp4", 16},
		{"icp5", 32},
		{"icp6", 64},
		{"ic07", 128},
		{"ic08", 256},
		{"ic09", 512},
		{"ic10", 1024},
	}
	var body bytes.Buffer
	for _, c := range chunks {
		data := pngBySize[c.size]
		if len(data) == 0 {
			continue
		}
		body.WriteString(c.code)
		_ = binary.Write(&body, binary.BigEndian, uint32(8+len(data)))
		body.Write(data)
	}
	var out bytes.Buffer
	out.WriteString("icns")
	_ = binary.Write(&out, binary.BigEndian, uint32(8+body.Len()))
	out.Write(body.Bytes())
	return out.Bytes()
}

func main() {
	if err := os.MkdirAll("assets", 0o755); err != nil {
		panic(err)
	}

	sizes := []int{16, 32, 48, 64, 128, 256, 512, 1024}
	pngs := make(map[int][]byte, len(sizes))
	for _, sz := range sizes {
		pngs[sz] = renderDeskLinkIcon(sz)
	}

	// 1. Write Windows .ico & COFF .syso resource
	winFrames := []iconFrame{
		{size: 256, png: pngs[256]},
		{size: 64, png: pngs[64]},
		{size: 48, png: pngs[48]},
		{size: 32, png: pngs[32]},
		{size: 16, png: pngs[16]},
	}
	if err := os.WriteFile("assets/desklink.ico", buildICO(winFrames), 0o644); err != nil {
		panic(err)
	}
	if err := os.WriteFile("cmd/desklink/rsrc_windows_amd64.syso", buildWindowsAMD64Syso(winFrames), 0o644); err != nil {
		panic(err)
	}

	// 2. Build macOS DeskLink.icns via /usr/bin/iconutil (with pure-Go ICNS fallback)
	tmpIconset, err := os.MkdirTemp("", "DeskLink-*.iconset")
	wroteICNS := false
	if err == nil {
		iconsetDir := tmpIconset
		if filepath.Ext(iconsetDir) != ".iconset" {
			iconsetDir = tmpIconset + ".iconset"
			_ = os.MkdirAll(iconsetDir, 0o755)
		}
		defer os.RemoveAll(tmpIconset)
		defer os.RemoveAll(iconsetDir)

		mapping := map[string]int{
			"icon_16x16.png":      16,
			"icon_16x16@2x.png":   32,
			"icon_32x32.png":      32,
			"icon_32x32@2x.png":   64,
			"icon_128x128.png":    128,
			"icon_128x128@2x.png": 256,
			"icon_256x256.png":    256,
			"icon_256x256@2x.png": 512,
			"icon_512x512.png":    512,
			"icon_512x512@2x.png": 1024,
		}
		for name, sz := range mapping {
			_ = os.WriteFile(filepath.Join(iconsetDir, name), pngs[sz], 0o644)
		}
		if exec.Command("/usr/bin/iconutil", "-c", "icns", "-o", "assets/DeskLink.icns", iconsetDir).Run() == nil {
			wroteICNS = true
		}
	}
	if !wroteICNS {
		if err := os.WriteFile("assets/DeskLink.icns", buildAppleICNSFallback(pngs), 0o644); err != nil {
			panic(err)
		}
	}

	fmt.Println("Generated assets/DeskLink.icns, assets/desklink.ico, and cmd/desklink/rsrc_windows_amd64.syso")
}
