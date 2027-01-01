package main

import (
	"context"
	"runtime"
	"syscall"
	"unsafe"
)

// IShellWindows.Item takes VARIANT by value. On Windows x64/ARM64 the
// caller passes a pointer to a copy, on x86 it occupies four stack words.
type shellObject struct{ vt *[38]uintptr }

//go:uintptrescapes
func (o *shellObject) call(slot int, args ...uintptr) bool {
	hr, _, _ := syscall.SyscallN(o.vt[slot], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return int32(hr) >= 0
}
func (o *shellObject) release() { o.call(2) }
func (o *shellObject) query(iid winGUID) *shellObject {
	var out *shellObject
	if !o.call(0, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&out))) {
		return nil
	}
	return out
}

var shellBusy = make(chan struct{}, 1)

func explorerSelection(ctx context.Context, h uintptr) explorerContext {
	select {
	case shellBusy <- struct{}{}:
	default:
		return explorerContext{}
	}
	done := make(chan explorerContext, 1)
	go func() {
		defer func() { <-shellBusy }()
		done <- readShellView(ctx, h)
	}()
	select {
	case <-ctx.Done():
		return explorerContext{}
	case view := <-done:
		return view
	}
}

func readShellView(ctx context.Context, h uintptr) explorerContext {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procCoInitializeEx.Call(0, 2)
	if int32(hr) < 0 {
		return explorerContext{}
	}
	defer procCoUninitialize.Call()
	cls := winGUID{0x9ba05972, 0xf6a8, 0x11cf, [8]byte{0xa4, 0x42, 0, 0xa0, 0xc9, 0x0a, 0x8f, 0x39}}
	iid := winGUID{0x85cb6900, 0x4d95, 0x11cf, [8]byte{0x96, 0x0c, 0, 0x80, 0xc7, 0xf4, 0xee, 0x85}}
	var windows *shellObject
	hr, _, _ = procCoCreateInstance.Call(uintptr(unsafe.Pointer(&cls)), 0, 4, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&windows)))
	if int32(hr) < 0 || windows == nil {
		return explorerContext{}
	}
	defer windows.release()
	var n int32
	if !windows.call(7, uintptr(unsafe.Pointer(&n))) {
		return explorerContext{}
	}
	for i := 0; i < min(int(n), 128) && ctx.Err() == nil; i++ {
		var dispatch *shellObject
		index := comVariant{vt: 3, val: uintptr(i)}
		if unsafe.Sizeof(uintptr(0)) == 4 {
			windows.call(8, 3, 0, uintptr(i), 0, uintptr(unsafe.Pointer(&dispatch)))
		} else {
			windows.call(8, uintptr(unsafe.Pointer(&index)), uintptr(unsafe.Pointer(&dispatch)))
		}
		if dispatch == nil {
			continue
		}
		view, ok := activeShellFolder(ctx, dispatch, h)
		dispatch.release()
		if ok {
			return view
		}
	}
	return explorerContext{}
}

func activeShellFolder(ctx context.Context, dispatch *shellObject, h uintptr) (out explorerContext, ok bool) {
	tail := [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}
	web := dispatch.query(winGUID{0x0002df05, 0, 0, tail})
	if web == nil {
		return
	}
	defer web.release()
	var hwnd uintptr
	if !web.call(37, uintptr(unsafe.Pointer(&hwnd))) || hwnd != h {
		return
	}
	provider := web.query(winGUID{0x6d5140c1, 0x7436, 0x11ce, [8]byte{0x80, 0x34, 0, 0xaa, 0, 0x60, 0x09, 0xfa}})
	if provider == nil {
		return
	}
	defer provider.release()
	sid := winGUID{0x4c96be40, 0x915c, 0x11cf, [8]byte{0x99, 0xd3, 0, 0xaa, 0, 0x4a, 0xe8, 0x37}}
	browserID := winGUID{0x000214e2, 0, 0, tail}
	var browser, view *shellObject
	if !provider.call(3, uintptr(unsafe.Pointer(&sid)), uintptr(unsafe.Pointer(&browserID)), uintptr(unsafe.Pointer(&browser))) || browser == nil {
		return
	}
	defer browser.release()
	if !browser.call(15, uintptr(unsafe.Pointer(&view))) || view == nil {
		return
	}
	defer view.release()
	// Explorer tabs share an HWND. Ignore hidden views.
	var child uintptr
	if !view.call(3, uintptr(unsafe.Pointer(&child))) || !isWindowVisible(child) || rootWindow(child) != h {
		return
	}
	folder := view.query(winGUID{0xcde725b0, 0xccc9, 0x4519, [8]byte{0x91, 0x7e, 0x32, 0x5d, 0x72, 0xfa, 0xb4, 0xce}})
	if folder == nil {
		return
	}
	defer folder.release()
	ok = true
	folderID := winGUID{0x000214e6, 0, 0, tail}
	var parent, items *shellObject
	if folder.call(5, uintptr(unsafe.Pointer(&folderID)), uintptr(unsafe.Pointer(&parent))) && parent != nil {
		defer parent.release()
		itemID := winGUID{0x43826d1e, 0xe718, 0x42ee, [8]byte{0xbc, 0x55, 0xa1, 0xe2, 0x61, 0xc3, 0x7b, 0xfe}}
		var item *shellObject
		hr, _, _ := shell32.NewProc("SHGetItemFromObject").Call(uintptr(unsafe.Pointer(parent)), uintptr(unsafe.Pointer(&itemID)), uintptr(unsafe.Pointer(&item)))
		if int32(hr) >= 0 && item != nil {
			out.Folder = item.filePath()
			item.release()
		}
	}
	arrayID := winGUID{0xb63ea76d, 0x1f85, 0x456f, [8]byte{0xa1, 0x9c, 0x48, 0x15, 0x9e, 0xfa, 0x85, 0x8b}}
	if !folder.call(8, 1, uintptr(unsafe.Pointer(&arrayID)), uintptr(unsafe.Pointer(&items))) || items == nil {
		return
	}
	defer items.release()
	var n uint32
	if !items.call(7, uintptr(unsafe.Pointer(&n))) {
		return
	}
	for i := uint32(0); i < min(n, 12) && ctx.Err() == nil; i++ {
		var item *shellObject
		if items.call(8, uintptr(i), uintptr(unsafe.Pointer(&item))) && item != nil {
			out.Selected = append(out.Selected, item.filePath())
			item.release()
		}
	}
	return
}
func (o *shellObject) filePath() string {
	var path *uint16
	if !o.call(5, 0x80058000, uintptr(unsafe.Pointer(&path))) || path == nil {
		return ""
	}
	defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(path)))
	return utf16PtrToString(path)
}
