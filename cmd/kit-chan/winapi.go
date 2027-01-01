//go:build windows

package main

import (
	"sync"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

// ---------------------------------------------------------------------------
// DLL handles
// ---------------------------------------------------------------------------

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	crypt32  = syscall.NewLazyDLL("crypt32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	comdlg32 = syscall.NewLazyDLL("comdlg32.dll")
	imm32    = syscall.NewLazyDLL("imm32.dll")
)

var (
	procRegisterClassExW      = user32.NewProc("RegisterClassExW")
	procCreateWindowExW       = user32.NewProc("CreateWindowExW")
	procDefWindowProcW        = user32.NewProc("DefWindowProcW")
	procDestroyWindow         = user32.NewProc("DestroyWindow")
	procShowWindow            = user32.NewProc("ShowWindow")
	procSetWindowPos          = user32.NewProc("SetWindowPos")
	procGetMessageW           = user32.NewProc("GetMessageW")
	procTranslateMessage      = user32.NewProc("TranslateMessage")
	procDispatchMessageW      = user32.NewProc("DispatchMessageW")
	procPostQuitMessage       = user32.NewProc("PostQuitMessage")
	procPostMessageW          = user32.NewProc("PostMessageW")
	procSendMessageW          = user32.NewProc("SendMessageW")
	procSendMessageTimeoutW   = user32.NewProc("SendMessageTimeoutW")
	procMessageBoxW           = user32.NewProc("MessageBoxW")
	procBeginPaint            = user32.NewProc("BeginPaint")
	procEndPaint              = user32.NewProc("EndPaint")
	procGetClientRect         = user32.NewProc("GetClientRect")
	procGetWindowRect         = user32.NewProc("GetWindowRect")
	procMoveWindow            = user32.NewProc("MoveWindow")
	procSetWindowTextW        = user32.NewProc("SetWindowTextW")
	procGetWindowTextW        = user32.NewProc("GetWindowTextW")
	procGetWindowTextLengthW  = user32.NewProc("GetWindowTextLengthW")
	procEnableWindow          = user32.NewProc("EnableWindow")
	procSetForegroundWindow   = user32.NewProc("SetForegroundWindow")
	procSetFocus              = user32.NewProc("SetFocus")
	procLoadCursorW           = user32.NewProc("LoadCursorW")
	procSetCursor             = user32.NewProc("SetCursor")
	procIsWindowEnabled       = user32.NewProc("IsWindowEnabled")
	procLoadImageW            = user32.NewProc("LoadImageW")
	procDestroyIcon           = user32.NewProc("DestroyIcon")
	procCreatePopupMenu       = user32.NewProc("CreatePopupMenu")
	procAppendMenuW           = user32.NewProc("AppendMenuW")
	procTrackPopupMenu        = user32.NewProc("TrackPopupMenu")
	procDestroyMenu           = user32.NewProc("DestroyMenu")
	procClientToScreen        = user32.NewProc("ClientToScreen")
	procSystemParametersInfoW = user32.NewProc("SystemParametersInfoW")
	procSetLayeredWindowAttr  = user32.NewProc("SetLayeredWindowAttributes")
	procUpdateLayeredWindow   = user32.NewProc("UpdateLayeredWindow")
	procSetCapture            = user32.NewProc("SetCapture")
	procReleaseCapture        = user32.NewProc("ReleaseCapture")
	procGetCursorPos          = user32.NewProc("GetCursorPos")
	procGetSystemMetrics      = user32.NewProc("GetSystemMetrics")
	procGetKeyState           = user32.NewProc("GetKeyState")
	procInvalidateRect        = user32.NewProc("InvalidateRect")
	procIsWindow              = user32.NewProc("IsWindow")
	procIsWindowVisible       = user32.NewProc("IsWindowVisible")
	procCallWindowProcW       = user32.NewProc("CallWindowProcW")
	procSetWindowLongPtrW     = user32.NewProc("SetWindowLongPtrW")
	procGetWindowLongPtrW     = user32.NewProc("GetWindowLongPtrW")
	procSetProcessDpiAwareCtx = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware    = user32.NewProc("SetProcessDPIAware")
	procGetDpiForWindow       = user32.NewProc("GetDpiForWindow")
	procMonitorFromWindow     = user32.NewProc("MonitorFromWindow")
	procMonitorFromPoint      = user32.NewProc("MonitorFromPoint")
	procGetMonitorInfoW       = user32.NewProc("GetMonitorInfoW")
	procSetWindowDispAffinity = user32.NewProc("SetWindowDisplayAffinity")
	procRegisterWindowMsgW    = user32.NewProc("RegisterWindowMessageW")
	procFindWindowW           = user32.NewProc("FindWindowW")
	procAdjustWindowRectEx    = user32.NewProc("AdjustWindowRectEx")
	procGetSysColor           = user32.NewProc("GetSysColor")
	procFlashWindowEx         = user32.NewProc("FlashWindowEx")
	procGetDC                 = user32.NewProc("GetDC")
	procReleaseDC             = user32.NewProc("ReleaseDC")
	procPrintWindow           = user32.NewProc("PrintWindow")
	procSetTimer              = user32.NewProc("SetTimer")
	procKillTimer             = user32.NewProc("KillTimer")
	procScreenToClient        = user32.NewProc("ScreenToClient")
	procGetWindowThreadProcId = user32.NewProc("GetWindowThreadProcessId")
	procDrawTextW             = user32.NewProc("DrawTextW")
	procDrawFocusRect         = user32.NewProc("DrawFocusRect")
	procFillRect              = user32.NewProc("FillRect")
	procGetFocus              = user32.NewProc("GetFocus")
	procTrackMouseEvent       = user32.NewProc("TrackMouseEvent")

	procOpenClipboard       = user32.NewProc("OpenClipboard")
	procCloseClipboard      = user32.NewProc("CloseClipboard")
	procEmptyClipboard      = user32.NewProc("EmptyClipboard")
	procSetClipboardData    = user32.NewProc("SetClipboardData")
	procGetClipboardData    = user32.NewProc("GetClipboardData")
	procIsClipboardFmtAvail = user32.NewProc("IsClipboardFormatAvailable")
	procGetForegroundWindow = user32.NewProc("GetForegroundWindow")
	procSetWinEventHook     = user32.NewProc("SetWinEventHook")
	procUnhookWinEvent      = user32.NewProc("UnhookWinEvent")
	procGetLastInputInfo    = user32.NewProc("GetLastInputInfo")
	procRegisterHotKey      = user32.NewProc("RegisterHotKey")
	procUnregisterHotKey    = user32.NewProc("UnregisterHotKey")

	procCreateFontW         = gdi32.NewProc("CreateFontW")
	procDeleteObject        = gdi32.NewProc("DeleteObject")
	procStretchDIBits       = gdi32.NewProc("StretchDIBits")
	procSetStretchBltMode   = gdi32.NewProc("SetStretchBltMode")
	procCreateCompatibleDC  = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatibleBmp = gdi32.NewProc("CreateCompatibleBitmap")
	procCreateDIBSection    = gdi32.NewProc("CreateDIBSection")
	procSelectObject        = gdi32.NewProc("SelectObject")
	procGetDIBits           = gdi32.NewProc("GetDIBits")
	procGetDeviceCaps       = gdi32.NewProc("GetDeviceCaps")
	procDeleteDC            = gdi32.NewProc("DeleteDC")
	procBitBlt              = gdi32.NewProc("BitBlt")
	procRoundRect           = gdi32.NewProc("RoundRect")
	procCreatePen           = gdi32.NewProc("CreatePen")
	procGetStockObject      = gdi32.NewProc("GetStockObject")
	procGetTextMetricsW     = gdi32.NewProc("GetTextMetricsW")

	procImmGetContext            = imm32.NewProc("ImmGetContext")
	procImmReleaseContext        = imm32.NewProc("ImmReleaseContext")
	procImmGetCompositionStringW = imm32.NewProc("ImmGetCompositionStringW")

	procGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")
	procLocalFree        = kernel32.NewProc("LocalFree")
	procGlobalAlloc      = kernel32.NewProc("GlobalAlloc")
	procGlobalLock       = kernel32.NewProc("GlobalLock")
	procGlobalUnlock     = kernel32.NewProc("GlobalUnlock")
	procGlobalFree       = kernel32.NewProc("GlobalFree")
	procGlobalSize       = kernel32.NewProc("GlobalSize")
	procMulDiv           = kernel32.NewProc("MulDiv")

	procCreateMutexW  = kernel32.NewProc("CreateMutexW")
	procCloseHandle   = kernel32.NewProc("CloseHandle")
	procGetTickCount  = kernel32.NewProc("GetTickCount")
	procRtlMoveMemory = kernel32.NewProc("RtlMoveMemory")

	procCryptProtectData   = crypt32.NewProc("CryptProtectData")
	procCryptUnprotectData = crypt32.NewProc("CryptUnprotectData")

	procDragAcceptFiles  = shell32.NewProc("DragAcceptFiles")
	procDragQueryFileW   = shell32.NewProc("DragQueryFileW")
	procDragFinish       = shell32.NewProc("DragFinish")
	procShellExecuteW    = shell32.NewProc("ShellExecuteW")
	procShellNotifyIconW = shell32.NewProc("Shell_NotifyIconW")

	procGetSaveFileNameW     = comdlg32.NewProc("GetSaveFileNameW")
	procCommDlgExtendedError = comdlg32.NewProc("CommDlgExtendedError")
)

// ---------------------------------------------------------------------------
// Constants
// ---------------------------------------------------------------------------

const (
	wmDestroy         = 0x0002
	wmSize            = 0x0005
	wmSetFocus        = 0x0007
	wmKillFocus       = 0x0008
	wmSetRedraw       = 0x000B
	wmSetText         = 0x000C
	wmGetText         = 0x000D
	wmGetTextLength   = 0x000E
	wmPaint           = 0x000F
	wmClose           = 0x0010
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016
	wmEraseBkgnd      = 0x0014
	wmSetCursor       = 0x0020
	wmDrawItem        = 0x002B
	wmSetFont         = 0x0030
	wmNotify          = 0x004E
	wmContextMenu     = 0x007B
	wmDisplayChange   = 0x007E
	wmNCCreate        = 0x0081
	wmKeyDown         = 0x0100
	wmChar            = 0x0102
	wmIMEStartComp    = 0x010D
	wmIMEEndComp      = 0x010E
	wmCommand         = 0x0111
	wmTimer           = 0x0113
	wmCtlColorEdit    = 0x0133
	wmCtlColorBtn     = 0x0135
	wmCtlColorStatic  = 0x0138
	wmMouseMove       = 0x0200
	wmLButtonDown     = 0x0201
	wmLButtonUp       = 0x0202
	wmLButtonDblClk   = 0x0203
	wmRButtonUp       = 0x0205
	wmCaptureChanged  = 0x0215
	wmDropFiles       = 0x0233
	wmMouseLeave      = 0x02A3
	wmDPIChanged      = 0x02E0
	wmPaste           = 0x0302
	wmHotkey          = 0x0312
	wmPrintClient     = 0x0318
	wmApp             = 0x8000

	wmAppResult   = wmApp + 1 // an API/chat result is ready in resultsCh
	wmAppInvoke   = wmApp + 2 // wParam -> uiCall id, run fn on the UI thread
	wmAppFit      = wmApp + 3 // content height changed -> refit the bubble
	wmAppTrayIcon = wmApp + 4 // tray icon callback message

	vkReturn  = 0x0D
	vkEscape  = 0x1B
	vkTab     = 0x09
	vkShift   = 0x10
	vkControl = 0x11
	vkMenu    = 0x12
	vkUp      = 0x26
	vkDown    = 0x28
	vkF1      = 0x70

	modNoRepeat = 0x4000
	idHotkeyF1  = 1

	wsOverlapped   = 0x00000000
	wsPopup        = 0x80000000
	wsChild        = 0x40000000
	wsVisible      = 0x10000000
	wsCaption      = 0x00C00000
	wsSysMenu      = 0x00080000
	wsThickFrame   = 0x00040000
	wsVScroll      = 0x00200000
	wsTabStop      = 0x00010000
	wsClipSiblings = 0x04000000
	wsClipChildren = 0x02000000
	wsDisabled     = 0x08000000

	wsExLayered     = 0x00080000
	wsExTopmost     = 0x00000008
	wsExToolWindow  = 0x00000080
	wsExAppWindow   = 0x00040000
	wsExClientEdge  = 0x00000200
	wsExNoActivate  = 0x08000000
	wsExTransparent = 0x00000020

	esLeft        = 0x0000
	esMultiline   = 0x0004
	esPassword    = 0x0020
	esAutoVScroll = 0x0040
	esAutoHScroll = 0x0080
	esReadOnly    = 0x0800
	esWantReturn  = 0x1000
	esNoHideSel   = 0x0100

	ssLeft           = 0x0000
	ssLeftNoWordWrap = 0x000C
	ssNotify         = 0x0100
	ssEndEllipsis    = 0x4000

	bsPushButton    = 0x0000
	bsDefPushButton = 0x0001
	bsOwnerDraw     = 0x000B

	emGetSel = 0x00B0
	emSetSel = 0x00B1

	emGetModify    = 0x00B8
	emSetModify    = 0x00B9
	emGetLineCount = 0x00BA
	emReplaceSel   = 0x00C2
	emSetLimitText = 0x00C5
	emLineFromChar = 0x00C9
	emSetCueBanner = 0x1501
	enChange       = 0x0300
	bmClick        = 0x00F5

	odtButton      = 4
	odsSelected    = 0x0001
	odsDisabled    = 0x0004
	odsFocus       = 0x0010
	odsNoFocusRect = 0x0200

	dtLeft        = 0x0000
	dtCenter      = 0x0001
	dtRight       = 0x0002
	dtVCenter     = 0x0004
	dtSingleLine  = 0x0020
	dtNoPrefix    = 0x0800
	dtEndEllipsis = 0x8000

	psSolid    = 0
	whiteBrush = 0
	tmeLeave   = 0x0002

	swShowNormal = 1

	gcsCompStr = 0x0008

	swHide = 0
	swShow = 5

	swpNoSize       = 0x0001
	swpNoMove       = 0x0002
	swpNoZOrder     = 0x0004
	swpNoActivate   = 0x0010
	swpFrameChanged = 0x0020
	swpShowWindow   = 0x0040
	swpHideWindow   = 0x0080

	hwndTopmost = ^uintptr(0) // (HWND)-1

	gwlpWndProc  = -4
	gwlStyle     = -16
	gwlpUserData = -21

	spiGetWorkArea            = 0x0030
	spiGetClientAreaAnimation = 0x1042

	smCxDrag = 68
	smCyDrag = 69

	lwaColorKey = 0x00000001
	ulwAlpha    = 0x00000002
	acSrcOver   = 0x00
	acSrcAlpha  = 0x01

	wdaNone               = 0x00000000
	wdaExcludeFromCapture = 0x00000011

	monitorDefaultToPrimary = 0x00000001
	monitorDefaultToNearest = 0x00000002

	mfString    = 0x00000000
	mfChecked   = 0x00000008
	mfPopup     = 0x00000010
	mfSeparator = 0x00000800

	tpmReturnCmd   = 0x0100
	tpmRightButton = 0x0002
	tpmBottomAlign = 0x0020

	mbOK              = 0x00000000
	mbOKCancel        = 0x00000001
	mbIconError       = 0x00000010
	mbIconWarning     = 0x00000030
	mbIconInformation = 0x00000040

	idcArrow   = 32512
	idcSizeAll = 32646
	idcHand    = 32649
	imageIcon = 1
	lrDefault = 0x00000000

	colorBtnFace  = 15
	colorWindow   = 5
	color3DShadow = 16
	colorGrayText = 17

	biRGB         = 0
	dibRGBColors  = 0
	srcCopy       = 0x00CC0020
	colorOnColor  = 3
	transparentBk = 1

	pwRenderFullContent = 0x00000002

	logPixelsY = 90

	fwNormal         = 400
	fwSemiBold       = 600
	fwBold           = 700
	defaultCharset   = 1
	outTTPrecis      = 4
	clearTypeQuality = 5

	cryptProtectUIForbidden = 0x1

	ofnNoChangeDir      = 0x00000008
	ofnHideReadOnly     = 0x00000004
	ofnPathMustExist    = 0x00000800
	ofnEnableSizing     = 0x00800000
	ofnDontAddToRecent  = 0x02000000
	ofnNoTestFileCreate = 0x00010000

	flashwTray      = 0x00000003
	flashwTimerNoFG = 0x0000000C

	cfBitmap      = 2
	cfDIB         = 8
	cfUnicodeText = 13
	cfDIBV5       = 17
	gmemMoveable  = 0x0002

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002
	nifMsg    = 0x00000001
	nifIcon   = 0x00000002
	nifTip    = 0x00000004

	smtoAbortIfHung    = 0x0002
	errorAlreadyExists = 183

	dpiAwarenessContextPerMonitorAwareV2 = ^uintptr(3) // (HANDLE)-4
)

// ---------------------------------------------------------------------------
// Structs
// ---------------------------------------------------------------------------

type point struct {
	X int32
	Y int32
}

type size2D struct {
	CX int32
	CY int32
}

type rect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

func (r rect) w() int32 { return r.Right - r.Left }
func (r rect) h() int32 { return r.Bottom - r.Top }

type blendFunction struct {
	BlendOp             byte
	BlendFlags          byte
	SourceConstantAlpha byte
	AlphaFormat         byte
}

type monitorInfo struct {
	CbSize    uint32
	RcMonitor rect
	RcWork    rect
	DwFlags   uint32
}

type scrollInfo struct {
	CbSize    uint32
	FMask     uint32
	NMin      int32
	NMax      int32
	NPage     uint32
	NPos      int32
	NTrackPos int32
}

type notifyIconDataW struct {
	CbSize           uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UTimeoutVersion  uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         [16]byte
	HBalloonIcon     uintptr
}

type wmsg struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type paintStruct struct {
	Hdc         uintptr
	FErase      int32
	RcPaint     rect
	FRestore    int32
	FIncUpdate  int32
	RgbReserved [32]byte
}

type bitmapInfoHeader struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type bitmapInfo struct {
	Header bitmapInfoHeader
	Colors [1]uint32
}

type dataBlob struct {
	CbData uint32
	PbData *byte
}

type openFileNameW struct {
	LStructSize       uint32
	HwndOwner         uintptr
	HInstance         uintptr
	LpstrFilter       *uint16
	LpstrCustomFilter *uint16
	NMaxCustFilter    uint32
	NFilterIndex      uint32
	LpstrFile         *uint16
	NMaxFile          uint32
	LpstrFileTitle    *uint16
	NMaxFileTitle     uint32
	LpstrInitialDir   *uint16
	LpstrTitle        *uint16
	Flags             uint32
	NFileOffset       uint16
	NFileExtension    uint16
	LpstrDefExt       *uint16
	LCustData         uintptr
	LpfnHook          uintptr
	LpTemplateName    *uint16
	PvReserved        uintptr
	DwReserved        uint32
	FlagsEx           uint32
}

type drawItemStruct struct {
	CtlType    uint32
	CtlID      uint32
	ItemID     uint32
	ItemAction uint32
	ItemState  uint32
	HwndItem   uintptr
	HDC        uintptr
	RcItem     rect
	ItemData   uintptr
}

type nmHdr struct {
	HwndFrom uintptr
	IdFrom   uintptr
	Code     uint32
	_        uint32
}

type trackMouseEvent struct {
	CbSize      uint32
	DwFlags     uint32
	HwndTrack   uintptr
	DwHoverTime uint32
	_           uint32
}

// textMetricW: only the leading fields are used (height/leading); the
// tail is padded generously.
type textMetricW struct {
	Height          int32
	Ascent          int32
	Descent         int32
	InternalLeading int32
	ExternalLeading int32
	_               [120]byte
}

// charFormat2W matches Win32 CHARFORMAT2W (exact 116 bytes).
type charFormat2W struct {
	CbSize          uint32
	DwMask          uint32
	DwEffects       uint32
	YHeight         int32
	YOffset         int32
	CrTextColor     uint32
	BCharSet        byte
	BPitchAndFamily byte
	SzFaceName      [32]uint16
	WWeight         uint16
	SSpacing        int16
	RcBackColor     uint32
	Lcid            uint32
	DwReserved      uint32
	SStyle          int16
	WKerning        uint16
	BUnderlineType  byte
	BAnimation      byte
	BRevAuthor      byte
	BUnderlineColor byte
}

type flashWInfo struct {
	CbSize    uint32
	HWnd      uintptr
	DwFlags   uint32
	UCount    uint32
	DwTimeout uint32
}

// uiCall carries a closure to run on the UI thread (via wmAppInvoke).
type uiCall struct {
	Fn func()
}

var (
	uiCalls   = map[uintptr]*uiCall{}
	uiCallsMu sync.Mutex
	uiCallSeq uintptr
)

// stashUICall registers fn and returns the id passed as wParam.
func stashUICall(fn func()) uintptr {
	uiCallsMu.Lock()
	defer uiCallsMu.Unlock()
	uiCallSeq++
	uiCalls[uiCallSeq] = &uiCall{Fn: fn}
	return uiCallSeq
}

// takeUICall removes and returns the closure for id (nil-safe).
func takeUICall(id uintptr) *uiCall {
	uiCallsMu.Lock()
	defer uiCallsMu.Unlock()
	c := uiCalls[id]
	delete(uiCalls, id)
	return c
}

// ---------------------------------------------------------------------------
// Small helpers
// ---------------------------------------------------------------------------

func u16ptr(s string) *uint16 {
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		p, _ = syscall.UTF16PtrFromString("?")
	}
	return p
}

func u16buf(s string) []uint16 {
	b, err := syscall.UTF16FromString(s)
	if err != nil {
		b, _ = syscall.UTF16FromString("?")
	}
	return b
}

func loword(v uintptr) uint16 { return uint16(v & 0xFFFF) }
func hiword(v uintptr) uint16 { return uint16((v >> 16) & 0xFFFF) }

func rgb(r, g, b uint8) uint32 {
	return uint32(r) | uint32(g)<<8 | uint32(b)<<16
}

// Control IDs (used as HMENU on child windows).
const (
	idInputEdit       = 101
	idSendBtn         = 102
	idKeyBtn          = 103
	idChipText        = 104
	idChipClose       = 105
	idPropLabel       = 106
	idPropEdit        = 107
	idPropSave        = 108
	idPropDismiss     = 109
	idAccInputLbl     = 112
	idCopyBtn         = 113
	idNewChatBtn      = 114
	idCancelBtn       = 115
	idStarterScreen   = 120
	idStarterPCHelp   = 121
	idStarterScam     = 122
	idDidntWorkBtn    = 123
	idCopyReportBtn   = 124
	idActionBtn       = 125
	idFollowScreenBtn = 126
	idFollowWriteBtn  = 127
	idTipsToggle      = 128
	idInstallNowBtn   = 129
	idInstallLaterBtn = 130
	idInstallNeverBtn = 131

	idKeyEdit   = 201
	idKeySave   = 202
	idKeyCancel = 203
	idKeyRemove = 204
	idKeyHint   = 205
	idKeyLink   = 206

	idMenuChat          = 301
	idMenuExit          = 302
	idMenuHide10m       = 303
	idMenuQuiet         = 304
	idMenuLargeText     = 305
	idMenuAutostart     = 306
	idMenuInstall       = 307
	idMenuKey           = 308
	idMenuOpenFolder    = 309
	idMenuCheckUpdate   = 310
	idMenuF1Hotkey      = 311
	idMenuHideCapture   = 312
	idMenuLangAuto      = 320
	idMenuLangBase      = 321 // 321..399 reserved for language items
	idMenuDownloadsBase = 400 // 400..420 reserved for recent Downloads items

	timerCopyReset       = 1001
	timerUnhide          = 1002
	timerSlowThink       = 1003
	timerDelayedThink    = 1010
	timerStreamFlush     = 1004
	timerReportCopyReset = 1005
	timerAnim            = 1006

	timerUpdateIdle = 1008
	timerHotkeyPoll = 1009
)

// ---------------------------------------------------------------------------
// Wrapper functions
// ---------------------------------------------------------------------------

func sendMsg(hwnd uintptr, msg uint32, wp, lp uintptr) uintptr {
	r, _, _ := procSendMessageW.Call(hwnd, uintptr(msg), wp, lp)
	return r
}

func postMsg(hwnd uintptr, msg uint32, wp, lp uintptr) {
	procPostMessageW.Call(hwnd, uintptr(msg), wp, lp)
}

func registerHotKey(hwnd uintptr, id int32, mods, vk uint32) bool {
	r, _, _ := procRegisterHotKey.Call(hwnd, uintptr(id), uintptr(mods), uintptr(vk))
	return r != 0
}

func unregisterHotKey(hwnd uintptr, id int32) {
	procUnregisterHotKey.Call(hwnd, uintptr(id))
}

func setWindowText(hwnd uintptr, s string) {
	procSetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(u16ptr(s))))
}

func getWindowText(hwnd uintptr) string {
	n, _, _ := procGetWindowTextLengthW.Call(hwnd)
	if n == 0 {
		return ""
	}
	buf := make([]uint16, n+1)
	r, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), n+1)
	if r == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:r])
}

func getClientRect(hwnd uintptr) rect {
	var r rect
	procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	return r
}

func getWindowRect(hwnd uintptr) rect {
	var r rect
	procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	return r
}

func moveWindow(hwnd uintptr, x, y, w, h int32, repaint bool) {
	b := uintptr(0)
	if repaint {
		b = 1
	}
	procMoveWindow.Call(hwnd, uintptr(x), uintptr(y), uintptr(w), uintptr(h), b)
}

// childRect returns a child window's rect in parent client coords.
func childRect(parent, hwnd uintptr) rect {
	r := getWindowRect(hwnd)
	p := point{r.Left, r.Top}
	procScreenToClient.Call(parent, uintptr(unsafe.Pointer(&p)))
	return rect{p.X, p.Y, p.X + r.w(), p.Y + r.h()}
}

// moveWindowIfChanged positions a child only when the rect differs,
// which prevents layout->resize->notify feedback loops.
func moveWindowIfChanged(parent, hwnd uintptr, x, y, w, h int32) {
	r := childRect(parent, hwnd)
	if r.Left == x && r.Top == y && r.w() == w && r.h() == h {
		return
	}
	moveWindow(hwnd, x, y, w, h, true)
}

func getFocus() uintptr {
	r, _, _ := procGetFocus.Call()
	return r
}

func showWindow(hwnd uintptr, cmd int32) {
	procShowWindow.Call(hwnd, uintptr(cmd))
}

func setFont(hwnd, font uintptr) {
	sendMsg(hwnd, wmSetFont, font, 1)
}

func enableWindow(hwnd uintptr, on bool) {
	b := uintptr(0)
	if on {
		b = 1
	}
	procEnableWindow.Call(hwnd, b)
}

func setFocus(hwnd uintptr) { procSetFocus.Call(hwnd) }

func loadCursor(id uintptr) uintptr {
	r, _, _ := procLoadCursorW.Call(0, id)
	return r
}

func setCursor(h uintptr) {
	if h != 0 {
		procSetCursor.Call(h)
	}
}

func isWindowEnabled(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	r, _, _ := procIsWindowEnabled.Call(hwnd)
	return r != 0
}

// loadAppIcon loads our embedded RT_GROUP_ICON (resource ID 1) at cx x cy.
func loadAppIcon(cx, cy int32) uintptr {
	h, _, _ := procLoadImageW.Call(hInstance(), 1, uintptr(imageIcon), uintptr(cx), uintptr(cy), uintptr(lrDefault))
	return h
}

func messageBox(hwnd uintptr, text, caption string, style uint32) uintptr {
	r, _, _ := procMessageBoxW.Call(hwnd,
		uintptr(unsafe.Pointer(u16ptr(text))),
		uintptr(unsafe.Pointer(u16ptr(caption))),
		uintptr(style))
	return r
}

func invalidate(hwnd uintptr) {
	procInvalidateRect.Call(hwnd, 0, 0)
}

func isWindow(hwnd uintptr) bool {
	r, _, _ := procIsWindow.Call(hwnd)
	return r != 0
}

func isWindowVisible(hwnd uintptr) bool {
	r, _, _ := procIsWindowVisible.Call(hwnd)
	return r != 0
}

func getWindowLongPtr(hwnd uintptr, idx int32) uintptr {
	r, _, _ := procGetWindowLongPtrW.Call(hwnd, uintptr(idx))
	return r
}

func setWindowLongPtr(hwnd uintptr, idx int32, v uintptr) uintptr {
	r, _, _ := procSetWindowLongPtrW.Call(hwnd, uintptr(idx), v)
	return r
}

func getKeyState(vk int32) int16 {
	r, _, _ := procGetKeyState.Call(uintptr(vk))
	return int16(r)
}

func getCursorPos() (point, bool) {
	var p point
	r, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	return p, r != 0
}

func getSystemMetrics(idx int32) int32 {
	r, _, _ := procGetSystemMetrics.Call(uintptr(idx))
	return int32(r)
}

func mulDiv(n, num, den int32) int32 {
	r, _, _ := procMulDiv.Call(uintptr(n), uintptr(num), uintptr(den))
	return int32(r)
}

func windowDPI(hwnd uintptr) int32 {
	if hwnd != 0 && procGetDpiForWindow.Find() == nil {
		if d, _, _ := procGetDpiForWindow.Call(hwnd); d >= 48 && d <= 768 {
			return int32(d)
		}
	}
	return bubblePrimaryDPI()
}

func createFont(hwndRef uintptr, points int32, bold bool, face string) uintptr {
	return createFontTenths(windowDPI(hwndRef), points*10, bold, false, face)
}

func createFontEx(hwndRef uintptr, points int32, bold, underline bool, face string) uintptr {
	return createFontTenths(windowDPI(hwndRef), points*10, bold, underline, face)
}

// createFontTenths creates a ClearType GDI font sized in tenths of a point
// (e.g. 105 = 10.5 pt) for the given DPI. Uses SemiBold (600) for refined modern headings.
func createFontTenths(dpi int32, tenthsPt int32, bold, underline bool, face string) uintptr {
	if dpi <= 0 {
		dpi = 96
	}
	weight := int32(fwNormal)
	if bold {
		weight = fwSemiBold
	}
	ul := uintptr(0)
	if underline {
		ul = 1
	}
	height := -mulDiv(tenthsPt, dpi, 720)
	h, _, _ := procCreateFontW.Call(
		uintptr(height), 0, 0, 0, uintptr(weight),
		0, ul, 0, uintptr(defaultCharset), // arg6=bItalic(0), arg7=bUnderline(ul), arg8=bStrikeOut(0)
		uintptr(outTTPrecis), 0, uintptr(clearTypeQuality), 0,
		uintptr(unsafe.Pointer(u16ptr(face))))
	return h
}

// trackLeave requests a single WM_MOUSELEAVE notification for hwnd.
func trackLeave(hwnd uintptr) {
	var t trackMouseEvent
	t.CbSize = uint32(unsafe.Sizeof(t))
	t.DwFlags = tmeLeave
	t.HwndTrack = hwnd
	procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&t)))
}

// imeComposing reports a live IME composition string on hwnd, so plain
// Enter is never treated as "send" while the user is composing.
func imeComposing(hwnd uintptr) bool {
	if procImmGetContext.Find() != nil || procImmGetCompositionStringW.Find() != nil {
		return false
	}
	ctx, _, _ := procImmGetContext.Call(hwnd)
	if ctx == 0 {
		return false
	}
	defer procImmReleaseContext.Call(hwnd, ctx)
	n, _, _ := procImmGetCompositionStringW.Call(ctx, uintptr(gcsCompStr), 0, 0)
	// ImmGetCompositionStringW returns a signed LONG, including IMM_ERROR_NODATA (-1).
	return int32(n) > 0
}

// shellOpen hands a URL or folder path to the Windows shell.
// ShellExecuteW returns a value > 32 on success.
func shellOpen(hwnd uintptr, target string) error {
	r, _, err := procShellExecuteW.Call(hwnd,
		uintptr(unsafe.Pointer(u16ptr("open"))),
		uintptr(unsafe.Pointer(u16ptr(target))), 0, 0,
		uintptr(swShowNormal))
	if r <= 32 {
		if err != nil && err != syscall.Errno(0) {
			return err
		}
		return syscall.Errno(r)
	}
	return nil
}

// runOnUI schedules fn on the thread that owns hwnd and blocks until done.
func runOnUI(hwnd uintptr, fn func()) {
	if hwnd == 0 || !isWindow(hwnd) {
		return
	}
	id := stashUICall(fn)
	sendMsg(hwnd, wmAppInvoke, id, 0)
}

// workArea returns the primary monitor work area.
func workArea() rect {
	var r rect
	procSystemParametersInfoW.Call(uintptr(spiGetWorkArea), 0,
		uintptr(unsafe.Pointer(&r)), 0)
	if r.Right <= r.Left || r.Bottom <= r.Top {
		r = rect{0, 0, 1920, 1080}
	}
	return r
}

// monitorWorkArea returns the rcWork of the monitor nearest to hwnd.
func monitorWorkArea(hwnd uintptr) rect {
	if hwnd != 0 && procMonitorFromWindow.Find() == nil && procGetMonitorInfoW.Find() == nil {
		hm, _, _ := procMonitorFromWindow.Call(hwnd, uintptr(monitorDefaultToNearest))
		if hm != 0 {
			var mi monitorInfo
			mi.CbSize = uint32(unsafe.Sizeof(mi))
			if ok, _, _ := procGetMonitorInfoW.Call(hm, uintptr(unsafe.Pointer(&mi))); ok != 0 {
				if mi.RcWork.w() > 0 && mi.RcWork.h() > 0 {
					return mi.RcWork
				}
			}
		}
	}
	return workArea()
}

// clampToRect keeps a w x h box inside wa with margin m.
func clampToRect(x, y, w, h int32, wa rect, m int32) (int32, int32) {
	if x+w > wa.Right-m {
		x = wa.Right - m - w
	}
	if x < wa.Left+m {
		x = wa.Left + m
	}
	if y+h > wa.Bottom-m {
		y = wa.Bottom - m - h
	}
	if y < wa.Top+m {
		y = wa.Top + m
	}
	return x, y
}

// setWindowCaptureHidden toggles WDA_EXCLUDEFROMCAPTURE vs WDA_NONE (Win10 2004+).
// Returns true if the OS accepted the requested affinity flag.
func setWindowCaptureHidden(hwnd uintptr, hide bool) bool {
	if hwnd == 0 || procSetWindowDispAffinity.Find() != nil {
		return false
	}
	affinity := uintptr(wdaNone)
	if hide {
		affinity = uintptr(wdaExcludeFromCapture)
	}
	ok, _, _ := procSetWindowDispAffinity.Call(hwnd, affinity)
	return ok != 0
}

// setExcludeFromCapture applies WDA_EXCLUDEFROMCAPTURE when supported (Win10 2004+).
// Returns true if the OS accepted the affinity flag.
func setExcludeFromCapture(hwnd uintptr) bool {
	return setWindowCaptureHidden(hwnd, true)
}

func registerWindowMessage(name string) uint32 {
	r, _, _ := procRegisterWindowMsgW.Call(uintptr(unsafe.Pointer(u16ptr(name))))
	return uint32(r)
}

type clipboardOps struct {
	openClipboard, emptyClipboard, closeClipboard func() bool
	globalAlloc                                   func(uintptr) uintptr
	globalLock                                    func(uintptr) uintptr
	copyUTF16                                     func(uintptr, []uint16)
	globalUnlock, setClipboardData                func(uintptr) bool
	globalFree                                    func(uintptr)
}

func (op clipboardOps) put(text string) (ok bool) {
	u := append(utf16.Encode([]rune(text)), 0)
	if !op.openClipboard() {
		return false
	}
	defer func() {
		if !op.closeClipboard() {
			ok = false
		}
	}()
	h := op.globalAlloc(uintptr(len(u)) * 2)
	if h == 0 {
		return false
	}
	owned := true
	defer func() {
		if owned {
			op.globalFree(h)
		}
	}()
	ptr := op.globalLock(h)
	if ptr == 0 {
		return false
	}
	op.copyUTF16(ptr, u)
	if !op.globalUnlock(h) || !op.emptyClipboard() || !op.setClipboardData(h) {
		return false
	}
	owned = false // SetClipboardData transferred ownership even if CloseClipboard fails.
	return true
}

func copyTextToClipboard(hwnd uintptr, text string) bool {
	op := clipboardOps{
		openClipboard:  func() bool { r, _, _ := procOpenClipboard.Call(hwnd); return r != 0 },
		emptyClipboard: func() bool { r, _, _ := procEmptyClipboard.Call(); return r != 0 },
		closeClipboard: func() bool { r, _, _ := procCloseClipboard.Call(); return r != 0 },
		globalAlloc:    func(n uintptr) uintptr { r, _, _ := procGlobalAlloc.Call(uintptr(gmemMoveable), n); return r },
		globalLock:     func(h uintptr) uintptr { r, _, _ := procGlobalLock.Call(h); return r },
		copyUTF16: func(ptr uintptr, u []uint16) {
			procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u))*2)
		},
		globalUnlock: func(h uintptr) bool {
			// The last lock releases with a zero return and ERROR_SUCCESS.
			r, _, err := procGlobalUnlock.Call(h)
			return r == 0 && err == syscall.Errno(0)
		},
		setClipboardData: func(h uintptr) bool { r, _, _ := procSetClipboardData.Call(uintptr(cfUnicodeText), h); return r != 0 },
		globalFree:       func(h uintptr) { procGlobalFree.Call(h) },
	}
	return op.put(text)
}

func flashWindow(hwnd uintptr, count uint32) {
	var f flashWInfo
	f.CbSize = uint32(unsafe.Sizeof(f))
	f.HWnd = hwnd
	f.DwFlags = flashwTray | flashwTimerNoFG
	f.UCount = count
	f.DwTimeout = 0
	procFlashWindowEx.Call(uintptr(unsafe.Pointer(&f)))
}

func dragThresholds() (int32, int32) {
	tx := getSystemMetrics(smCxDrag)
	ty := getSystemMetrics(smCyDrag)
	if tx < 4 {
		tx = 4
	}
	if ty < 4 {
		ty = 4
	}
	return tx * 3 / 2, ty * 3 / 2
}
