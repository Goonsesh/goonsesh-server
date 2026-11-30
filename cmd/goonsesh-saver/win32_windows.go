//go:build windows

package main

// The few user32/gdi32/kernel32 calls the screen saver needs, pure Go (no cgo).

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procRegisterClassExW              = user32.NewProc("RegisterClassExW")
	procCreateWindowExW               = user32.NewProc("CreateWindowExW")
	procDefWindowProcW                = user32.NewProc("DefWindowProcW")
	procShowWindow                    = user32.NewProc("ShowWindow")
	procUpdateWindow                  = user32.NewProc("UpdateWindow")
	procGetMessageW                   = user32.NewProc("GetMessageW")
	procTranslateMessage              = user32.NewProc("TranslateMessage")
	procDispatchMessageW              = user32.NewProc("DispatchMessageW")
	procPostMessageW                  = user32.NewProc("PostMessageW")
	procPostQuitMessage               = user32.NewProc("PostQuitMessage")
	procSetTimer                      = user32.NewProc("SetTimer")
	procKillTimer                     = user32.NewProc("KillTimer")
	procBeginPaint                    = user32.NewProc("BeginPaint")
	procEndPaint                      = user32.NewProc("EndPaint")
	procInvalidateRect                = user32.NewProc("InvalidateRect")
	procGetClientRect                 = user32.NewProc("GetClientRect")
	procFillRect                      = user32.NewProc("FillRect")
	procDrawTextW                     = user32.NewProc("DrawTextW")
	procSetCursor                     = user32.NewProc("SetCursor")
	procShowCursor                    = user32.NewProc("ShowCursor")
	procGetCursorPos                  = user32.NewProc("GetCursorPos")
	procLoadCursorW                   = user32.NewProc("LoadCursorW")
	procEnumDisplayMonitors           = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW               = user32.NewProc("GetMonitorInfoW")
	procGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	procSetForegroundWindow           = user32.NewProc("SetForegroundWindow")
	procSetFocus                      = user32.NewProc("SetFocus")
	procIsWindow                      = user32.NewProc("IsWindow")
	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext") // Windows 10 1703+
	procSetProcessDPIAware            = user32.NewProc("SetProcessDPIAware")            // Vista+
	procGetDpiForWindow               = user32.NewProc("GetDpiForWindow")               // Windows 10 1607+

	procStretchDIBits     = gdi32.NewProc("StretchDIBits")
	procSetStretchBltMode = gdi32.NewProc("SetStretchBltMode")
	procGetStockObject    = gdi32.NewProc("GetStockObject")
	procCreateFontW       = gdi32.NewProc("CreateFontW")
	procSelectObject      = gdi32.NewProc("SelectObject")
	procDeleteObject      = gdi32.NewProc("DeleteObject")
	procSetTextColor      = gdi32.NewProc("SetTextColor")
	procSetBkMode         = gdi32.NewProc("SetBkMode")
	procGetDeviceCaps     = gdi32.NewProc("GetDeviceCaps")

	procGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")
)

const (
	wsPopup          = 0x80000000
	wsChild          = 0x40000000
	wsVisible        = 0x10000000
	wsExTopmost      = 0x00000008
	wsExToolWindow   = 0x00000080
	csHRedraw        = 0x0002
	csVRedraw        = 0x0001
	swShow           = 5
	idcArrow         = 32512
	smCXScreen       = 0
	smCYScreen       = 1
	blackBrush       = 4
	dibRGBColors     = 0
	srcCopy          = 0x00CC0020
	biRGB            = 0
	colorOnColor     = 3
	bkTransparent    = 1
	logPixelsY       = 90
	fwNormal         = 400
	defaultCharset   = 1
	clearTypeQuality = 5
	ffSwiss          = 0x20
	dtCenter         = 0x0001
	dtWordBreak      = 0x0010
	dtCalcRect       = 0x0400
	dtNoPrefix       = 0x0800
	mbOK             = 0x0000
	mbIconInfo       = 0x0040
	scScreenSave     = 0xF140

	wmDestroy     = 0x0002
	wmSize        = 0x0005
	wmPaint       = 0x000F
	wmEraseBkgnd  = 0x0014
	wmActivateApp = 0x001C
	wmSetCursor   = 0x0020
	wmKeyDown     = 0x0100
	wmSysKeyDown  = 0x0104
	wmSysCommand  = 0x0112
	wmTimer       = 0x0113
	wmMouseMove   = 0x0200
	wmLButtonDown = 0x0201
	wmRButtonDown = 0x0204
	wmMButtonDown = 0x0207
	wmMouseWheel  = 0x020A
	wmXButtonDown = 0x020B
	wmMouseHWheel = 0x020E
	wmDPIChanged  = 0x02E0
	wmApp         = 0x8000
)

// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 is the handle value -4.
var dpiPerMonitorV2 = ^uintptr(3)

type point struct{ X, Y int32 }

type rect struct{ Left, Top, Right, Bottom int32 }

func (r rect) w() int32 { return r.Right - r.Left }
func (r rect) h() int32 { return r.Bottom - r.Top }

type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type msg struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
	Private uint32
}

type paintStruct struct {
	HDC         uintptr
	Erase       int32
	Paint       rect
	Restore     int32
	IncUpdate   int32
	RGBReserved [32]byte
}

type bitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

// bitmapInfo is BITMAPINFO: the header plus one (unused for 32-bit BI_RGB) colour entry.
type bitmapInfo struct {
	Header bitmapInfoHeader
	Colors [1]uint32
}

type monitorInfo struct {
	Size    uint32
	Monitor rect
	Work    rect
	Flags   uint32
}

func utf16(s string) *uint16 {
	p, err := windows.UTF16PtrFromString(s)
	if err != nil {
		panic(err)
	}
	return p
}

// call runs a proc and returns its result. Like LazyProc.Call, its arguments may be pointers
// converted to uintptr in the call expression: uintptrescapes keeps them alive and in place.
//
//go:uintptrescapes
func call(p *windows.LazyProc, a ...uintptr) uintptr {
	r, _, _ := p.Call(a...)
	return r
}

func defWindowProc(hwnd, m, wp, lp uintptr) uintptr {
	return call(procDefWindowProcW, hwnd, m, wp, lp)
}

func postMessage(hwnd, m, wp, lp uintptr) {
	call(procPostMessageW, hwnd, m, wp, lp)
}

func setTimer(hwnd, id uintptr, ms uint32) {
	call(procSetTimer, hwnd, id, uintptr(ms), 0)
}

func killTimer(hwnd, id uintptr) {
	call(procKillTimer, hwnd, id)
}

func invalidate(hwnd uintptr) {
	call(procInvalidateRect, hwnd, 0, 0)
}

func clientRect(hwnd uintptr) rect {
	var r rect
	_, _, _ = procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	return r
}

func cursorPos() point {
	var p point
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	return p
}

func isWindow(hwnd uintptr) bool {
	return hwnd != 0 && call(procIsWindow, hwnd) != 0
}

// setDPIAware asks for real pixels: per-monitor v2 on Windows 10 1703+, system aware before that,
// nothing when neither exists.
func setDPIAware() {
	if procSetProcessDpiAwarenessContext.Find() == nil {
		if call(procSetProcessDpiAwarenessContext, dpiPerMonitorV2) != 0 {
			return
		}
	}
	if procSetProcessDPIAware.Find() == nil {
		call(procSetProcessDPIAware)
	}
}

// dpiOf is the DPI a window is drawn at (96 = 100 %).
func dpiOf(hwnd, hdc uintptr) int {
	if procGetDpiForWindow.Find() == nil {
		if d := int(call(procGetDpiForWindow, hwnd)); d > 0 {
			return d
		}
	}
	if d := int(call(procGetDeviceCaps, hdc, logPixelsY)); d > 0 {
		return d
	}
	return 96
}

var monitorRects []rect

var enumMonitorProc = windows.NewCallback(func(hmon, _, _, _ uintptr) uintptr {
	mi := monitorInfo{Size: uint32(unsafe.Sizeof(monitorInfo{}))}
	if r, _, _ := procGetMonitorInfoW.Call(hmon, uintptr(unsafe.Pointer(&mi))); r != 0 && mi.Monitor.w() > 0 && mi.Monitor.h() > 0 {
		monitorRects = append(monitorRects, mi.Monitor)
	}
	return 1
})

// monitors lists every monitor's rectangle in virtual screen pixels; the primary screen when the
// enumeration finds nothing.
func monitors() []rect {
	monitorRects = nil
	call(procEnumDisplayMonitors, 0, 0, enumMonitorProc, 0)
	if len(monitorRects) == 0 {
		w, h := int32(call(procGetSystemMetrics, smCXScreen)), int32(call(procGetSystemMetrics, smCYScreen))
		if w > 0 && h > 0 {
			monitorRects = []rect{{0, 0, w, h}}
		}
	}
	return monitorRects
}
