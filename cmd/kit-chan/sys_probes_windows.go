package main

import (
	"math"
	"runtime"
	"syscall"
	"unsafe"
)

type audioState struct {
	id     string
	muted  bool
	scalar float32
}
type audioProvider func(string, func(audioState, func(audioState) bool) bool) bool

func mtaProbe(fn func() bool) bool {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procCoInitializeEx.Call(0, 0)
	if int32(hr) < 0 {
		return false
	}
	defer procCoUninitialize.Call()
	return fn()
}
func probeCOM(class, iid winGUID) *pdfCOM {
	var obj *pdfCOM
	hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&class)), 0, 23, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&obj)))
	if int32(hr) < 0 {
		return nil
	}
	return obj
}
func endpointName(d *pdfCOM) string {
	var store *pdfCOM
	if !d.call(4, 0, uintptr(unsafe.Pointer(&store))) || store == nil {
		return ""
	}
	defer store.release()
	key := struct {
		Guid winGUID
		PID  uint32
	}{winGUID{0xa45c254e, 0xdf1c, 0x4efd, [8]byte{0x80, 0x20, 0x67, 0xd1, 0x46, 0xa8, 0x50, 0xe0}}, 14}
	var v struct {
		Type  uint16
		_     [6]byte
		Value *uint16
		_     uintptr
	}
	if !store.call(5, uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(&v))) {
		return ""
	}
	defer ole32.NewProc("PropVariantClear").Call(uintptr(unsafe.Pointer(&v)))
	if v.Type != 31 || v.Value == nil {
		return ""
	}
	return endpointString(v.Value)
}
func endpointString(p *uint16) string {
	n, _, _ := kernel32.NewProc("lstrlenW").Call(uintptr(unsafe.Pointer(p)))
	return syscall.UTF16ToString(unsafe.Slice(p, n))
}

func coreAudio(f *pcDiagSummary) audioProvider {
	return func(id string, visit func(audioState, func(audioState) bool) bool) bool {
		return mtaProbe(func() bool {
			e := probeCOM(winGUID{0xbcde0395, 0xe52f, 0x467c, [8]byte{0x8e, 0x3d, 0xc4, 0x57, 0x92, 0x91, 0x69, 0x2e}}, winGUID{0xa95664d2, 0x9614, 0x4f35, [8]byte{0xa7, 0x46, 0xde, 0x8d, 0xb6, 0x36, 0x17, 0xe6}})
			if e == nil {
				return false
			}
			defer e.release()
			var devices, d, v *pdfCOM
			if f != nil && e.call(3, 0, 1, uintptr(unsafe.Pointer(&devices))) && devices != nil {
				var n uint32
				if devices.call(3, uintptr(unsafe.Pointer(&n))) {
					f.OutputDevices = int(n)
				}
				devices.release()
			}
			if id == "" {
				if !e.call(4, 0, 1, uintptr(unsafe.Pointer(&d))) || d == nil {
					return false
				}
			} else if !e.call(5, uintptr(unsafe.Pointer(u16ptr(id))), uintptr(unsafe.Pointer(&d))) || d == nil {
				return false
			}
			defer d.release()
			iid := winGUID{0x5cdf2c82, 0x841e, 0x4546, [8]byte{0x97, 0x22, 0x0c, 0xf7, 0x40, 0x78, 0x22, 0x9a}}
			if !d.call(3, uintptr(unsafe.Pointer(&iid)), 23, 0, uintptr(unsafe.Pointer(&v))) || v == nil {
				return false
			}
			defer v.release()
			var p *uint16
			if !d.call(5, uintptr(unsafe.Pointer(&p))) || p == nil {
				return false
			}
			defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(p)))
			s := audioState{id: endpointString(p)}
			var m int32
			if s.id == "" || !v.call(15, uintptr(unsafe.Pointer(&m))) || !v.call(9, uintptr(unsafe.Pointer(&s.scalar))) {
				return false
			}
			s.muted = m != 0
			if f != nil {
				f.AudioKnown = true
				f.DeviceName = endpointName(d)
				f.IsMuted = s.muted
				f.VolumePct = int(s.scalar * 100)
			}
			if visit == nil {
				return true
			}
			return visit(s, func(next audioState) bool {
				if remoteActive() || next.id != s.id {
					return false
				}
				mute := uintptr(0)
				if next.muted {
					mute = 1
				}
				if next.scalar != s.scalar && !v.call(7, uintptr(math.Float32bits(next.scalar)), 0) {
					return false
				}
				if !v.call(14, mute, 0) {
					v.call(7, uintptr(math.Float32bits(s.scalar)), 0)
					return false
				}
				return true
			})
		})
	}
}

// IP_ADAPTER_ADDRESSES through OperStatus. One enumeration also sees
// disconnected Wi-Fi interfaces and adapters without an IPv4 address.
type coachAdapter struct {
	Length, Index                                  uint32
	Next                                           *coachAdapter
	Name, Unicast                                  uintptr
	_                                              [6]uintptr
	Physical                                       [8]byte
	PhysicalLength, Flags, MTU, IfType, OperStatus uint32
}

var getCoachAdapters = iphlpapi.NewProc("GetAdaptersAddresses")

func networkFacts(d *pcDiagSummary) {
	size := uint32(15 << 10)
	for tries := 0; tries < 2 && size > 0 && size <= 4<<20; tries++ {
		buf := make([]byte, size)
		// Skip anycast, multicast, DNS and friendly names. Keep unicast addresses.
		result, _, _ := getCoachAdapters.Call(0, 0x1e, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
		if result == 111 {
			continue
		} // ERROR_BUFFER_OVERFLOW
		if result == 0 {
			d.WiFiKnown = true
			for p := (*coachAdapter)(unsafe.Pointer(&buf[0])); p != nil; p = p.Next {
				if p.IfType == 71 {
					d.WiFiAvailable = true
					d.WiFiConnected = d.WiFiConnected || p.OperStatus == 1 && p.Unicast != 0
				}
				if p.IfType != 24 && p.OperStatus == 1 && p.Unicast != 0 {
					d.NetworkUp = true
				}
			}
			runtime.KeepAlive(buf)
		}
		break
	}
	d.NetworkKnown = mtaProbe(func() bool {
		class := winGUID{0xdcb00c01, 0x570f, 0x4a9b, [8]byte{0x8d, 0x69, 0x19, 0x9f, 0xdb, 0xa5, 0x72, 0x3b}}
		iid := class
		iid.Data1 = 0xdcb00000
		nlm := probeCOM(class, iid)
		if nlm == nil {
			return false
		}
		defer nlm.release()
		var online int16
		if !nlm.call(11, uintptr(unsafe.Pointer(&online))) {
			return false
		}
		d.InternetUp = online != 0
		return true
	})
}
func probeSystem(id string) (d pcDiagSummary) {
	switch id {
	case "no_sound":
		coreAudio(&d)("", nil)
	case "no_wifi":
		networkFacts(&d)
	case "printer_issue":
		d.PrinterName, d.PrinterStatus = queryDefaultPrinterStatus(&d)
	case "low_disk":
		d.DiskFreeGB, d.DiskTotalGB = querySystemDiskGB()
		d.DiskKnown = d.DiskTotalGB > 0
		d.DiskLow = d.DiskKnown && d.DiskFreeGB < 10
	case "larger_text":
		d.DisplayDPI = bubblePrimaryDPI()
	}
	return
}
