// Command mkres generates Windows application resources for Kit-chan using
// only the Go standard library:
//   - cmd/kit-chan/assets/kit-chan.ico (16, 32, 48, 256 px PNG-compressed entries)
//   - cmd/kit-chan/kit-chan_windows_amd64.syso (COFF .rsrc with icon, manifest, version info)
package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
)

func main() {
	srcPath := flag.String("src", "cmd/kit-chan/assets/kit-chan-chibi.png", "source PNG icon")
	icoPath := flag.String("ico", "cmd/kit-chan/assets/kit-chan.ico", "output .ico path")
	sysoPath := flag.String("syso", "cmd/kit-chan/kit-chan_windows_amd64.syso", "output .syso path")
	verStr := flag.String("version", "1.5.1", "semantic version (major.minor.patch)")
	flag.Parse()

	srcBytes, err := os.ReadFile(*srcPath)
	if err != nil {
		fatalf("read %s: %v", *srcPath, err)
	}
	srcImg, err := png.Decode(bytes.NewReader(srcBytes))
	if err != nil {
		fatalf("decode %s: %v", *srcPath, err)
	}

	sizes := []int{16, 32, 48, 256}
	pngEntries := make([][]byte, len(sizes))
	for i, sz := range sizes {
		resized := resizeArea(srcImg, sz, sz)
		var buf bytes.Buffer
		enc := png.Encoder{CompressionLevel: png.BestCompression}
		if err := enc.Encode(&buf, resized); err != nil {
			fatalf("encode %dx%d png: %v", sz, sz, err)
		}
		pngEntries[i] = buf.Bytes()
	}

	icoData := buildICO(sizes, pngEntries)
	if err := os.WriteFile(*icoPath, icoData, 0o644); err != nil {
		fatalf("write %s: %v", *icoPath, err)
	}

	maj, min, pat, bld := parseVersion(*verStr)
	verRes := buildVersionInfo(maj, min, pat, bld, *verStr)
	manifestRes := []byte(buildManifest(maj, min, pat, bld))
	grpIconRes := buildGroupIcon(sizes, pngEntries)

	var entries []resEntry
	for i, p := range pngEntries {
		entries = append(entries, resEntry{
			resType: 3, // RT_ICON
			resID:   uint32(i + 1),
			langID:  0x0409,
			data:    p,
		})
	}
	entries = append(entries,
		resEntry{resType: 14, resID: 1, langID: 0x0409, data: grpIconRes},  // RT_GROUP_ICON
		resEntry{resType: 16, resID: 1, langID: 0x0409, data: verRes},      // RT_VERSION
		resEntry{resType: 24, resID: 1, langID: 0x0409, data: manifestRes}, // RT_MANIFEST
	)

	sysoData := buildCOFFRsrcAMD64(entries)
	if err := os.WriteFile(*sysoPath, sysoData, 0o644); err != nil {
		fatalf("write %s: %v", *sysoPath, err)
	}
	fmt.Printf("mkres: wrote %s (%d B) and %s (%d B) for v%d.%d.%d.%d\n",
		*icoPath, len(icoData), *sysoPath, len(sysoData), maj, min, pat, bld)
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "mkres: "+format+"\n", args...)
	os.Exit(1)
}

func parseVersion(s string) (uint16, uint16, uint16, uint16) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	var nums [4]uint16
	for i := 0; i < len(parts) && i < 4; i++ {
		if v, err := strconv.Atoi(parts[i]); err == nil && v >= 0 && v <= 65535 {
			nums[i] = uint16(v)
		}
	}
	return nums[0], nums[1], nums[2], nums[3]
}

// resizeArea performs clean premultiplied box/area downsampling to w x h.
func resizeArea(src image.Image, dstW, dstH int) *image.NRGBA {
	b := src.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	for y := 0; y < dstH; y++ {
		y0 := b.Min.Y + y*srcH/dstH
		y1 := b.Min.Y + (y+1)*srcH/dstH
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for x := 0; x < dstW; x++ {
			x0 := b.Min.X + x*srcW/dstW
			x1 := b.Min.X + (x+1)*srcW/dstW
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var rSum, gSum, bSum, aSum uint64
			var count uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					r, g, bl, a := src.At(sx, sy).RGBA()
					rSum += uint64(r)
					gSum += uint64(g)
					bSum += uint64(bl)
					aSum += uint64(a)
					count++
				}
			}
			if aSum == 0 || count == 0 {
				dst.SetNRGBA(x, y, color.NRGBA{})
				continue
			}
			a8 := uint8((aSum/count + 128) >> 8)
			r8 := uint8(minUint64(255, (rSum*255+aSum/2)/aSum))
			g8 := uint8(minUint64(255, (gSum*255+aSum/2)/aSum))
			b8 := uint8(minUint64(255, (bSum*255+aSum/2)/aSum))
			dst.SetNRGBA(x, y, color.NRGBA{R: r8, G: g8, B: b8, A: a8})
		}
	}
	return dst
}

func minUint64(a, b uint64) uint64 {
	if a < b {
		return a
	}
	return b
}

func icoDimByte(sz int) byte {
	if sz >= 256 {
		return 0
	}
	return byte(sz)
}

func buildICO(sizes []int, pngs [][]byte) []byte {
	var buf bytes.Buffer
	// ICONDIR: reserved(2), type=1(2), count(2)
	binary.Write(&buf, binary.LittleEndian, uint16(0))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint16(len(sizes)))

	offset := uint32(6 + 16*len(sizes))
	for i, sz := range sizes {
		d := icoDimByte(sz)
		buf.WriteByte(d)
		buf.WriteByte(d)
		buf.WriteByte(0)                                              // color count
		buf.WriteByte(0)                                              // reserved
		binary.Write(&buf, binary.LittleEndian, uint16(1))            // planes
		binary.Write(&buf, binary.LittleEndian, uint16(32))           // bpp
		binary.Write(&buf, binary.LittleEndian, uint32(len(pngs[i]))) // size
		binary.Write(&buf, binary.LittleEndian, offset)               // offset
		offset += uint32(len(pngs[i]))
	}
	for _, p := range pngs {
		buf.Write(p)
	}
	return buf.Bytes()
}

func buildGroupIcon(sizes []int, pngs [][]byte) []byte {
	var buf bytes.Buffer
	binary.Write(&buf, binary.LittleEndian, uint16(0))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint16(len(sizes)))
	for i, sz := range sizes {
		d := icoDimByte(sz)
		buf.WriteByte(d)
		buf.WriteByte(d)
		buf.WriteByte(0)
		buf.WriteByte(0)
		binary.Write(&buf, binary.LittleEndian, uint16(1))
		binary.Write(&buf, binary.LittleEndian, uint16(32))
		binary.Write(&buf, binary.LittleEndian, uint32(len(pngs[i])))
		binary.Write(&buf, binary.LittleEndian, uint16(i+1)) // RT_ICON ID
	}
	return buf.Bytes()
}

func buildManifest(maj, min, pat, bld uint16) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <assemblyIdentity version="%d.%d.%d.%d" processorArchitecture="amd64" name="Kit-chan" type="win32"/>
  <description>Kit-chan Desktop Companion</description>
  <dependency>
    <dependentAssembly>
      <assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0" processorArchitecture="*" publicKeyToken="6595b64144ccf1df" language="*"/>
    </dependentAssembly>
  </dependency>
  <trustInfo xmlns="urn:schemas-microsoft-com:asm.v3">
    <security>
      <requestedPrivileges>
        <requestedExecutionLevel level="asInvoker" uiAccess="false"/>
      </requestedPrivileges>
    </security>
  </trustInfo>
  <compatibility xmlns="urn:schemas-microsoft-com:compatibility.v1">
    <application>
      <supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/>
    </application>
  </compatibility>
  <application xmlns="urn:schemas-microsoft-com:asm.v3">
    <windowsSettings>
      <dpiAware xmlns="http://schemas.microsoft.com/SMI/2005/WindowsSettings">true/pm</dpiAware>
      <dpiAwareness xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">PerMonitorV2, PerMonitor</dpiAwareness>
    </windowsSettings>
  </application>
</assembly>
`, maj, min, pat, bld)
}

func utf16z(s string) []byte {
	u := utf16.Encode([]rune(s))
	u = append(u, 0)
	b := make([]byte, len(u)*2)
	for i, v := range u {
		binary.LittleEndian.PutUint16(b[i*2:], v)
	}
	return b
}

func pad4(buf *bytes.Buffer) {
	for buf.Len()%4 != 0 {
		buf.WriteByte(0)
	}
}

func buildVerBlock(key string, wType uint16, val []byte, valLen uint16, children [][]byte) []byte {
	var out bytes.Buffer
	// Reserve 6-byte header (wLength, wValueLength, wType).
	binary.Write(&out, binary.LittleEndian, uint16(0))
	binary.Write(&out, binary.LittleEndian, valLen)
	binary.Write(&out, binary.LittleEndian, wType)
	out.Write(utf16z(key))
	if len(val) > 0 || len(children) > 0 {
		pad4(&out)
	}
	if len(val) > 0 {
		out.Write(val)
		if len(children) > 0 {
			pad4(&out)
		}
	}
	for i, ch := range children {
		out.Write(ch)
		if i < len(children)-1 {
			pad4(&out)
		}
	}
	b := out.Bytes()
	binary.LittleEndian.PutUint16(b[0:2], uint16(len(b)))
	return b
}

func buildVersionInfo(maj, min, pat, bld uint16, verText string) []byte {
	verFull := fmt.Sprintf("%d.%d.%d.%d", maj, min, pat, bld)
	if verText == "" {
		verText = verFull
	}

	// VS_FIXEDFILEINFO (52 bytes)
	var ffi bytes.Buffer
	binary.Write(&ffi, binary.LittleEndian, uint32(0xFEEF04BD))          // dwSignature
	binary.Write(&ffi, binary.LittleEndian, uint32(0x00010000))          // dwStrucVersion
	binary.Write(&ffi, binary.LittleEndian, uint32(maj)<<16|uint32(min)) // dwFileVersionMS
	binary.Write(&ffi, binary.LittleEndian, uint32(pat)<<16|uint32(bld)) // dwFileVersionLS
	binary.Write(&ffi, binary.LittleEndian, uint32(maj)<<16|uint32(min)) // dwProductVersionMS
	binary.Write(&ffi, binary.LittleEndian, uint32(pat)<<16|uint32(bld)) // dwProductVersionLS
	binary.Write(&ffi, binary.LittleEndian, uint32(0x3F))                // dwFileFlagsMask
	binary.Write(&ffi, binary.LittleEndian, uint32(0))                   // dwFileFlags
	binary.Write(&ffi, binary.LittleEndian, uint32(0x00040004))          // VOS_NT_WINDOWS32
	binary.Write(&ffi, binary.LittleEndian, uint32(0x00000001))          // VFT_APP
	binary.Write(&ffi, binary.LittleEndian, uint32(0))                   // dwFileSubtype
	binary.Write(&ffi, binary.LittleEndian, uint32(0))                   // dwFileDateMS
	binary.Write(&ffi, binary.LittleEndian, uint32(0))                   // dwFileDateLS

	kv := [][2]string{
		{"CompanyName", "Kit-chan Contributors"},
		{"FileDescription", "Kit-chan Desktop Companion"},
		{"FileVersion", verFull},
		{"InternalName", "Kit-chan"},
		{"LegalCopyright", "MIT License"},
		{"OriginalFilename", "Kit-chan.exe"},
		{"ProductName", "Kit-chan"},
		{"ProductVersion", verText},
	}
	var strChildren [][]byte
	for _, pair := range kv {
		v := utf16z(pair[1])
		strChildren = append(strChildren, buildVerBlock(pair[0], 1, v, uint16(len(v)/2), nil))
	}
	strTable := buildVerBlock("040904B0", 1, nil, 0, strChildren)
	strFileInfo := buildVerBlock("StringFileInfo", 1, nil, 0, [][]byte{strTable})

	var trVal bytes.Buffer
	binary.Write(&trVal, binary.LittleEndian, uint16(0x0409))
	binary.Write(&trVal, binary.LittleEndian, uint16(0x04B0))
	trBlock := buildVerBlock("Translation", 0, trVal.Bytes(), uint16(trVal.Len()), nil)
	varFileInfo := buildVerBlock("VarFileInfo", 1, nil, 0, [][]byte{trBlock})

	return buildVerBlock("VS_VERSION_INFO", 0, ffi.Bytes(), uint16(ffi.Len()), [][]byte{strFileInfo, varFileInfo})
}

type resEntry struct {
	resType uint32
	resID   uint32
	langID  uint32
	data    []byte
}

func buildCOFFRsrcAMD64(entries []resEntry) []byte {
	// Group by type -> id -> lang (all sorted ascending).
	typeMap := map[uint32]map[uint32][]resEntry{}
	for _, e := range entries {
		if typeMap[e.resType] == nil {
			typeMap[e.resType] = map[uint32][]resEntry{}
		}
		typeMap[e.resType][e.resID] = append(typeMap[e.resType][e.resID], e)
	}
	var types []uint32
	for t := range typeMap {
		types = append(types, t)
	}
	sort.Slice(types, func(i, j int) bool { return types[i] < types[j] })

	type leafRef struct {
		entry       resEntry
		dataEntryAt uint32
	}

	// Calculate directory layout sizes first.
	dirSize := func(n int) uint32 { return uint32(16 + n*8) }

	// Root directory
	off := dirSize(len(types))

	// Level 2 directories (one per type)
	lvl2Off := map[uint32]uint32{}
	idsByType := map[uint32][]uint32{}
	for _, t := range types {
		var ids []uint32
		for id := range typeMap[t] {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		idsByType[t] = ids
		lvl2Off[t] = off
		off += dirSize(len(ids))
	}

	// Level 3 directories (one per (type, id))
	type tiKey struct{ t, id uint32 }
	lvl3Off := map[tiKey]uint32{}
	for _, t := range types {
		for _, id := range idsByType[t] {
			langs := typeMap[t][id]
			sort.Slice(langs, func(i, j int) bool { return langs[i].langID < langs[j].langID })
			typeMap[t][id] = langs
			lvl3Off[tiKey{t, id}] = off
			off += dirSize(len(langs))
		}
	}

	// Data entries (16 bytes each)
	var leaves []leafRef
	dataEntryOff := map[int]uint32{}
	for _, t := range types {
		for _, id := range idsByType[t] {
			for _, e := range typeMap[t][id] {
				idx := len(leaves)
				leaves = append(leaves, leafRef{entry: e, dataEntryAt: off})
				dataEntryOff[idx] = off
				off += 16
			}
		}
	}

	// Align payload start to 8 bytes.
	for off%8 != 0 {
		off++
	}
	payloadOff := make([]uint32, len(leaves))
	for i, lf := range leaves {
		payloadOff[i] = off
		off += uint32(len(lf.entry.data))
		for off%8 != 0 {
			off++
		}
	}

	var rsrc bytes.Buffer
	writeDirHdr := func(n int) {
		binary.Write(&rsrc, binary.LittleEndian, uint32(0)) // Characteristics
		binary.Write(&rsrc, binary.LittleEndian, uint32(0)) // TimeDateStamp
		binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // MajorVersion
		binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // MinorVersion
		binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // NumberOfNamedEntries
		binary.Write(&rsrc, binary.LittleEndian, uint16(n)) // NumberOfIdEntries
	}

	// Write root dir
	writeDirHdr(len(types))
	for _, t := range types {
		binary.Write(&rsrc, binary.LittleEndian, t)
		binary.Write(&rsrc, binary.LittleEndian, uint32(0x80000000)|lvl2Off[t])
	}

	// Write level 2 dirs
	for _, t := range types {
		ids := idsByType[t]
		writeDirHdr(len(ids))
		for _, id := range ids {
			binary.Write(&rsrc, binary.LittleEndian, id)
			binary.Write(&rsrc, binary.LittleEndian, uint32(0x80000000)|lvl3Off[tiKey{t, id}])
		}
	}

	// Write level 3 dirs
	leafIdx := 0
	for _, t := range types {
		for _, id := range idsByType[t] {
			langs := typeMap[t][id]
			writeDirHdr(len(langs))
			for _, e := range langs {
				binary.Write(&rsrc, binary.LittleEndian, e.langID)
				binary.Write(&rsrc, binary.LittleEndian, dataEntryOff[leafIdx])
				leafIdx++
			}
		}
	}

	// Write IMAGE_RESOURCE_DATA_ENTRY entries + record relocations
	var relocs []uint32
	for i, lf := range leaves {
		relocs = append(relocs, uint32(rsrc.Len()))
		binary.Write(&rsrc, binary.LittleEndian, payloadOff[i])              // OffsetToData (relocated via ADDR32NB)
		binary.Write(&rsrc, binary.LittleEndian, uint32(len(lf.entry.data))) // Size
		binary.Write(&rsrc, binary.LittleEndian, uint32(0))                  // CodePage
		binary.Write(&rsrc, binary.LittleEndian, uint32(0))                  // Reserved
	}

	// Pad to payload start and write payloads
	for uint32(rsrc.Len()) < payloadOff[0] {
		rsrc.WriteByte(0)
	}
	for i, lf := range leaves {
		for uint32(rsrc.Len()) < payloadOff[i] {
			rsrc.WriteByte(0)
		}
		rsrc.Write(lf.entry.data)
	}
	for rsrc.Len()%8 != 0 {
		rsrc.WriteByte(0)
	}

	rsrcBytes := rsrc.Bytes()
	const (
		coffHdrSize = 20
		secHdrSize  = 40
		relocSize   = 10
	)
	rawDataPtr := uint32(coffHdrSize + secHdrSize)
	relocPtr := rawDataPtr + uint32(len(rsrcBytes))
	symTabPtr := relocPtr + uint32(len(relocs)*relocSize)

	var coff bytes.Buffer
	// COFF file header (20 bytes)
	binary.Write(&coff, binary.LittleEndian, uint16(0x8664)) // IMAGE_FILE_MACHINE_AMD64
	binary.Write(&coff, binary.LittleEndian, uint16(1))      // NumberOfSections
	binary.Write(&coff, binary.LittleEndian, uint32(0))      // TimeDateStamp
	binary.Write(&coff, binary.LittleEndian, symTabPtr)      // PointerToSymbolTable
	binary.Write(&coff, binary.LittleEndian, uint32(1))      // NumberOfSymbols
	binary.Write(&coff, binary.LittleEndian, uint16(0))      // SizeOfOptionalHeader
	binary.Write(&coff, binary.LittleEndian, uint16(0))      // Characteristics

	// Section header (40 bytes)
	var secName [8]byte
	copy(secName[:], ".rsrc")
	coff.Write(secName[:])
	binary.Write(&coff, binary.LittleEndian, uint32(0))              // VirtualSize
	binary.Write(&coff, binary.LittleEndian, uint32(0))              // VirtualAddress
	binary.Write(&coff, binary.LittleEndian, uint32(len(rsrcBytes))) // SizeOfRawData
	binary.Write(&coff, binary.LittleEndian, rawDataPtr)             // PointerToRawData
	binary.Write(&coff, binary.LittleEndian, relocPtr)               // PointerToRelocations
	binary.Write(&coff, binary.LittleEndian, uint32(0))              // PointerToLinenumbers
	binary.Write(&coff, binary.LittleEndian, uint16(len(relocs)))    // NumberOfRelocations
	binary.Write(&coff, binary.LittleEndian, uint16(0))              // NumberOfLinenumbers
	binary.Write(&coff, binary.LittleEndian, uint32(0x40000040))     // INITIALIZED_DATA | MEM_READ

	// Section raw data
	coff.Write(rsrcBytes)

	// Relocations (IMAGE_REL_AMD64_ADDR32NB = 3)
	for _, rva := range relocs {
		binary.Write(&coff, binary.LittleEndian, rva)
		binary.Write(&coff, binary.LittleEndian, uint32(0)) // symbol 0 (.rsrc)
		binary.Write(&coff, binary.LittleEndian, uint16(3)) // IMAGE_REL_AMD64_ADDR32NB
	}

	// Symbol table: 1 static section symbol for .rsrc (18 bytes)
	coff.Write(secName[:])
	binary.Write(&coff, binary.LittleEndian, uint32(0)) // Value
	binary.Write(&coff, binary.LittleEndian, int16(1))  // SectionNumber (1-based)
	binary.Write(&coff, binary.LittleEndian, uint16(0)) // Type
	coff.WriteByte(3)                                   // IMAGE_SYM_CLASS_STATIC
	coff.WriteByte(0)                                   // NumberOfAuxSymbols

	// String table (empty, 4-byte length = 4)
	binary.Write(&coff, binary.LittleEndian, uint32(4))

	return coff.Bytes()
}
