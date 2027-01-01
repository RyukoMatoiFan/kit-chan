package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"
)

const maxLinkBytes = 64 << 10

var procMultiByteToWideChar = kernel32.NewProc("MultiByteToWideChar")

func decodeANSI(raw []byte) (string, bool) {
	if len(raw) == 0 {
		return "", true
	}
	ascii := true
	for _, v := range raw {
		if v >= 128 {
			ascii = false
			break
		}
	}
	if ascii {
		return string(raw), true
	}
	const cpACP = 0
	const mbErrInvalidChars = 0x00000008
	n, _, _ := procMultiByteToWideChar.Call(cpACP, mbErrInvalidChars, uintptr(unsafe.Pointer(&raw[0])), uintptr(len(raw)), 0, 0)
	if n == 0 {
		return "", false
	}
	u := make([]uint16, n)
	written, _, _ := procMultiByteToWideChar.Call(cpACP, mbErrInvalidChars, uintptr(unsafe.Pointer(&raw[0])), uintptr(len(raw)), uintptr(unsafe.Pointer(&u[0])), n)
	if written == 0 {
		return "", false
	}
	return string(utf16.Decode(u[:written])), true
}

// MS-SHLLINK §2.1–2.4. Never execute arguments or resolve network links.
func linkTarget(b []byte) string {
	le := binary.LittleEndian
	if len(b) < 76 || len(b) > maxLinkBytes || le.Uint32(b) != 76 ||
		!bytes.Equal(b[4:20], []byte{1, 20, 2, 0, 0, 0, 0, 0, 192, 0, 0, 0, 0, 0, 0, 70}) {
		return ""
	}
	flags := le.Uint32(b[20:])
	if flags&0x20 != 0 {
		return ""
	}
	off := 76
	if flags&1 != 0 {
		if len(b) < 78 {
			return ""
		}
		off += 2 + int(le.Uint16(b[76:]))
	}
	if off > len(b) {
		return ""
	}
	if flags&2 == 0 {
		if flags&8 == 0 {
			return ""
		}
		data := b[off:]
		for _, flag := range []uint32{4, 8} {
			if flags&flag == 0 {
				continue
			}
			if len(data) < 2 {
				return ""
			}
			n := int(le.Uint16(data))
			data = data[2:]
			if flags&128 != 0 {
				n *= 2
			}
			if n > len(data) {
				return ""
			}
			if flag == 8 {
				var path string
				if flags&128 != 0 {
					u := make([]uint16, n/2)
					for i := range u {
						u[i] = le.Uint16(data[i*2:])
					}
					path = string(utf16.Decode(u))
				} else {
					var ok bool
					path, ok = decodeANSI(data[:n])
					if !ok {
						return ""
					}
				}
				if path == "" || strings.HasPrefix(path, "/") || strings.HasPrefix(path, `\`) || strings.ContainsAny(path, ":\x00") {
					return ""
				}
				return path
			}
			data = data[n:]
		}
		return ""
	}
	if off+28 > len(b) {
		return ""
	}
	b = b[off:]
	size, h := int(le.Uint32(b)), int(le.Uint32(b[4:]))
	if size > len(b) || h > size || h < 28 || le.Uint32(b[8:]) != 1 {
		return ""
	}
	b = b[:size]
	field := func(i int, wide bool) (string, bool) {
		n := int(le.Uint32(b[i:]))
		if n < h || n >= size {
			return "", false
		}
		if wide {
			var u []uint16
			for ; n+1 < size; n += 2 {
				v := le.Uint16(b[n:])
				if v == 0 {
					return string(utf16.Decode(u)), true
				}
				u = append(u, v)
			}
		} else if end := bytes.IndexByte(b[n:], 0); end >= 0 {
			return decodeANSI(b[n : n+end])
		}
		return "", false
	}
	wide := h >= 36 && le.Uint32(b[28:]) != 0
	base, suffix := 16, 24
	if wide {
		base, suffix = 28, 32
	}
	path, ok := field(base, wide)
	if !ok || path == "" {
		return ""
	}
	if wide && le.Uint32(b[32:]) == 0 {
		suffix = 24
		wide = false
	}
	tail, ok := field(suffix, wide)
	if !ok {
		return ""
	}
	if tail != "" && !strings.HasSuffix(strings.ToLower(path), strings.ToLower(tail)) {
		if !strings.HasSuffix(path, `\`) && !strings.HasPrefix(tail, `\`) {
			path += `\`
		}
		path += tail
	}
	if !validLocalPath(path) {
		return ""
	}
	return path
}

func recentLink(path string) string {
	if !strings.EqualFold(filepath.Ext(path), ".lnk") {
		return ""
	}
	pin, err := pinPath(path, false, false)
	if err != nil {
		return ""
	}
	defer pin.close()
	b, err := limitedFile(path, maxLinkBytes)
	if err != nil {
		return ""
	}
	target := linkTarget(b)
	if target != "" && !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(path), target)
	}
	if !validLocalPath(target) {
		return ""
	}
	return target
}

var lostCue = regexp.MustCompile(`(?i)(?:^|[^\pL])(куда делся|куда делась|не могу найти|потерял[аи]?|недавно открывал[аи]?|где файл|пропал файл)(?:$|[^\pL])`)

type recentHint struct{ Path, Status string }

func investigateRecent(ctx context.Context, e *undoEngine, text string, dirs []string) []recentHint {
	cmd := commandText(text)
	cue := lostCue.FindStringIndex(cmd)
	if cue == nil || e == nil {
		return nil
	}
	q := localFileQuery(cmd[cue[1]:])
	if quotedFragment.MatchString(text) {
		q = localFileQuery(text)
	}
	filter := compileNames(strings.Trim(q, " ?!."), time.Now())
	p := e.view().Policy.resolved()
	staged := map[string]time.Time{}
	var sources []string
	if p.UndoRoot != "" {
		txs, _ := e.ListRecent(64)
		for _, tx := range txs {
			for _, op := range tx.Ops {
				if op.Kind == opQuarantine {
					key := strings.ToLower(op.SrcPath)
					if _, ok := staged[key]; ok {
						continue // ListRecent is newest first.
					}
					staged[key] = tx.CreatedAt
					if op.Before != nil && op.Before.ModTimeUnixNs != 0 {
						staged[key] = time.Unix(0, op.Before.ModTimeUnixNs)
					}
					sources = append(sources, op.SrcPath)
				}
			}
		}
	}
	var hints []recentHint
	seen := map[string]bool{}
	add := func(path string, modified time.Time) {
		key := strings.ToLower(path)
		if path == "" || seen[key] || !validLocalPath(path) || !p.allowed(path) || len(hints) >= 8 {
			return
		}
		status := "missing"
		if pin, err := p.pinUser(path, opRead, false); err == nil {
			info, err := os.Stat(path)
			pin.close()
			if err != nil {
				return
			}
			modified = info.ModTime()
			status = "exists"
		} else if stamp, ok := staged[key]; ok {
			modified = stamp
			status = "staged_or_recycled"
		} else if !os.IsNotExist(err) {
			return
		}
		if ok, _ := filter.match(filepath.Base(path), modified); !ok {
			return
		}
		seen[key] = true
		hints = append(hints, recentHint{displayLogicalPath(p, path), status})
	}
	for _, path := range sources {
		add(path, time.Time{})
	}
	for _, dir := range dirs {
		if ctx.Err() != nil || len(hints) >= 8 {
			break
		}
		pin, err := pinPath(dir, false, false)
		if err != nil {
			continue
		}
		if f, err := os.Open(dir); err == nil {
			entries, _ := f.ReadDir(256)
			f.Close()
			for _, entry := range entries {
				if ctx.Err() != nil || len(hints) >= 8 {
					break
				}
				if info, err := entry.Info(); err == nil && !entry.IsDir() {
					add(recentLink(filepath.Join(dir, entry.Name())), info.ModTime())
				}
			}
		}
		pin.close()
	}
	return hints
}
