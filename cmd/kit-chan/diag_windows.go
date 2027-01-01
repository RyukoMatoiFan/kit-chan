//go:build windows

package main

import (
	"fmt"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var (
	ntdll               = syscall.NewLazyDLL("ntdll.dll")
	procRtlGetVersion   = ntdll.NewProc("RtlGetVersion")
	procGetTickCount64  = kernel32.NewProc("GetTickCount64")
	procGetDiskFreeSpEx = kernel32.NewProc("GetDiskFreeSpaceExW")
	procGlobalMemStatEx = kernel32.NewProc("GlobalMemoryStatusEx")

	winspool              = syscall.NewLazyDLL("winspool.drv")
	procGetDefaultPrinter = winspool.NewProc("GetDefaultPrinterW")
	procOpenPrinter       = winspool.NewProc("OpenPrinterW")
	procGetPrinter        = winspool.NewProc("GetPrinterW")
	procClosePrinter      = winspool.NewProc("ClosePrinter")
)

type rtlOSVersionInfoW struct {
	OSVersionInfoSize uint32
	MajorVersion      uint32
	MinorVersion      uint32
	BuildNumber       uint32
	PlatformID        uint32
	CSDVersion        [128]uint16
}

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

// Minimal read-only snapshot collected ONLY in the "Help with PC" scenario.
// Deliberately omits process lists, window titles, usernames, and private paths.
type pcDiagSummary struct {
	DisplayDPI                                                                            int32
	OutputDevices, VolumePct                                                              int
	AudioKnown, IsMuted, NetworkKnown, InternetUp, WiFiAvailable, PrinterKnown, DiskKnown bool
	WiFiConnected, WiFiKnown                                                              bool
	DeviceName                                                                            string
	PrinterJobs, PrinterFlags                                                             uint32
	OSLabel                                                                               string
	Uptime                                                                                time.Duration
	DiskFreeGB                                                                            float64
	DiskTotalGB                                                                           float64
	DiskLow                                                                               bool
	MemoryLoadPct                                                                         uint32
	MemoryLow                                                                             bool
	NetworkUp                                                                             bool
	PrinterName                                                                           string
	PrinterStatus                                                                         string
}

func collectPCDiag() pcDiagSummary {
	s := pcDiagSummary{
		OSLabel:   queryWindowsVersion(),
		Uptime:    querySystemUptime(),
		NetworkUp: hasActiveNetworkAdapter(),
	}
	s.DiskFreeGB, s.DiskTotalGB = querySystemDiskGB()
	s.DiskKnown = s.DiskTotalGB > 0
	s.DiskLow = s.DiskTotalGB > 0 && s.DiskFreeGB < 10.0
	s.MemoryLoadPct = queryMemoryLoadPct()
	s.MemoryLow = s.MemoryLoadPct >= 90
	s.PrinterName, s.PrinterStatus = queryDefaultPrinterStatus(&s)
	return s
}

func (s pcDiagSummary) Format() string {
	var parts []string
	if s.OSLabel != "" {
		parts = append(parts, "OS: "+s.OSLabel)
	}
	if s.Uptime > 0 {
		h := int(s.Uptime.Hours())
		m := int(s.Uptime.Minutes()) % 60
		parts = append(parts, fmt.Sprintf("Uptime: %dh %dm", h, m))
	}
	if s.DiskTotalGB > 0 {
		note := ""
		if s.DiskLow {
			note = " (LOW)"
		}
		parts = append(parts, fmt.Sprintf("System drive free: %.1f / %.1f GB%s", s.DiskFreeGB, s.DiskTotalGB, note))
	}
	if s.MemoryLoadPct > 0 {
		note := "normal"
		if s.MemoryLow {
			note = "LOW (>90% used)"
		}
		parts = append(parts, fmt.Sprintf("Memory: %d%% used (%s)", s.MemoryLoadPct, note))
	}
	if s.NetworkUp {
		parts = append(parts, "Network adapter: connected")
	} else {
		parts = append(parts, "Network adapter: disconnected")
	}
	if s.PrinterName != "" {
		parts = append(parts, fmt.Sprintf("Default printer: %s (%s)", s.PrinterName, s.PrinterStatus))
	} else {
		parts = append(parts, "Default printer: none")
	}
	return strings.Join(parts, "; ")
}

func queryWindowsVersion() string {
	if procRtlGetVersion.Find() != nil {
		return "Windows"
	}
	var vi rtlOSVersionInfoW
	vi.OSVersionInfoSize = uint32(unsafe.Sizeof(vi))
	r, _, _ := procRtlGetVersion.Call(uintptr(unsafe.Pointer(&vi)))
	if r != 0 {
		return "Windows"
	}
	name := fmt.Sprintf("Windows %d.%d", vi.MajorVersion, vi.MinorVersion)
	if vi.MajorVersion == 10 {
		if vi.BuildNumber >= 22000 {
			name = "Windows 11"
		} else {
			name = "Windows 10"
		}
	}
	return fmt.Sprintf("%s (build %d)", name, vi.BuildNumber)
}

func querySystemUptime() time.Duration {
	if procGetTickCount64.Find() != nil {
		return 0
	}
	ms, _, _ := procGetTickCount64.Call()
	return time.Duration(uint64(ms)) * time.Millisecond
}

func querySystemDiskGB() (freeGB, totalGB float64) {
	if procGetDiskFreeSpEx.Find() != nil {
		return 0, 0
	}
	var freeAvail, totalBytes, totalFree uint64
	ok, _, _ := procGetDiskFreeSpEx.Call(
		uintptr(unsafe.Pointer(u16ptr(`C:\`))),
		uintptr(unsafe.Pointer(&freeAvail)),
		uintptr(unsafe.Pointer(&totalBytes)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if ok == 0 || totalBytes == 0 {
		return 0, 0
	}
	const gb = 1024.0 * 1024.0 * 1024.0
	return float64(freeAvail) / gb, float64(totalBytes) / gb
}

func queryMemoryLoadPct() uint32 {
	if procGlobalMemStatEx.Find() != nil {
		return 0
	}
	var ms memoryStatusEx
	ms.Length = uint32(unsafe.Sizeof(ms))
	if ok, _, _ := procGlobalMemStatEx.Call(uintptr(unsafe.Pointer(&ms))); ok == 0 {
		return 0
	}
	return ms.MemoryLoad
}

// PRINTER_STATUS_* bits from WinSpool.h
const (
	printerStatusPaused       = 0x00000001
	printerStatusError        = 0x00000002
	printerStatusPaperJam     = 0x00000008
	printerStatusPaperOut     = 0x00000010
	printerStatusOffline      = 0x00000080
	printerStatusBusy         = 0x00000200
	printerStatusPrinting     = 0x00000400
	printerStatusNotAvailable = 0x00001000
	printerStatusNoToner      = 0x00040000
	printerStatusDoorOpen     = 0x00400000
)

// PRINTER_INFO_2W on Windows amd64.
type printerInfo2W struct {
	ServerName         *uint16
	PrinterName        *uint16
	ShareName          *uint16
	PortName           *uint16
	DriverName         *uint16
	Comment            *uint16
	Location           *uint16
	DevMode            uintptr
	SepFile            *uint16
	PrintProcessor     *uint16
	Datatype           *uint16
	Parameters         *uint16
	SecurityDescriptor uintptr
	Attributes         uint32
	Priority           uint32
	DefaultPriority    uint32
	StartTime          uint32
	UntilTime          uint32
	Status             uint32
	Jobs               uint32
	AveragePPM         uint32
}

func formatPrinterStatus(status uint32) string {
	if status == 0 {
		return "ready"
	}
	var flags []string
	if status&printerStatusOffline != 0 {
		flags = append(flags, "offline")
	}
	if status&printerStatusError != 0 {
		flags = append(flags, "error")
	}
	if status&printerStatusPaperOut != 0 {
		flags = append(flags, "out of paper")
	}
	if status&printerStatusPaperJam != 0 {
		flags = append(flags, "paper jam")
	}
	if status&printerStatusPaused != 0 {
		flags = append(flags, "paused")
	}
	if status&printerStatusNoToner != 0 {
		flags = append(flags, "no toner/ink")
	}
	if status&printerStatusDoorOpen != 0 {
		flags = append(flags, "door open")
	}
	if status&printerStatusNotAvailable != 0 {
		flags = append(flags, "not available")
	}
	if status&printerStatusPrinting != 0 {
		flags = append(flags, "printing")
	}
	if status&printerStatusBusy != 0 {
		flags = append(flags, "busy")
	}
	if len(flags) == 0 {
		return fmt.Sprintf("status 0x%x", status)
	}
	return strings.Join(flags, ", ")
}

func queryDefaultPrinterStatus(out ...*pcDiagSummary) (name string, status string) {
	if procGetDefaultPrinter.Find() != nil {
		return "", ""
	}
	var buf [1024]uint16
	needed := uint32(len(buf))
	ok, _, _ := procGetDefaultPrinter.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&needed)))
	if ok == 0 {
		return "", ""
	}
	name = syscall.UTF16ToString(buf[:])
	if name == "" {
		return "", ""
	}
	status = "configured"
	if strings.HasPrefix(name, "\\\\") || procOpenPrinter.Find() != nil || procGetPrinter.Find() != nil {
		return name, status
	}
	var hPrinter uintptr
	if ok, _, _ := procOpenPrinter.Call(uintptr(unsafe.Pointer(u16ptr(name))), uintptr(unsafe.Pointer(&hPrinter)), 0); ok == 0 || hPrinter == 0 {
		return name, status
	}
	defer procClosePrinter.Call(hPrinter)

	// Avoid a second spooler round trip in the usual case.
	raw := make([]byte, 16<<10)
	for {
		var needed uint32
		ok, _, _ := procGetPrinter.Call(hPrinter, 2, uintptr(unsafe.Pointer(&raw[0])), uintptr(len(raw)), uintptr(unsafe.Pointer(&needed)))
		if ok != 0 {
			if needed < uint32(unsafe.Sizeof(printerInfo2W{})) {
				return name, status
			}
			break
		}
		if needed <= uint32(len(raw)) || needed > 256<<10 || len(raw) != 16<<10 {
			return name, status
		}
		raw = make([]byte, needed)
	}
	pi := (*printerInfo2W)(unsafe.Pointer(&raw[0]))
	if len(out) > 0 {
		out[0].PrinterKnown = true
		out[0].PrinterJobs = pi.Jobs
		out[0].PrinterFlags = pi.Status
	}
	return name, formatPrinterStatus(pi.Status)
}
