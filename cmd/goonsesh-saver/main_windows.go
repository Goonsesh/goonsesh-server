//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	className = "WindowsScreenSaverClass" // what scrnsave.lib calls it; tools look for it
	title     = "Goonsesh"

	timerChange = 1 // the next photo is due
	timerParent = 2 // preview: is the dialog still there?

	wmFrameReady = wmApp + 1 // a loader goroutine finished; the result is in screen.ready

	// retryEvery is how soon a screen without a photo looks at the folder again.
	retryEvery = 5 * time.Second
	// loadTries is how many photos one change tries before giving up until the next one (a photo
	// can vanish between listing and opening, or be broken).
	loadTries = 4
)

// Windows calls the window procedure on the thread that made the window: keep main on one thread.
func init() { runtime.LockOSThread() }

func main() {
	args := ParseArgs(os.Args[1:])
	switch args.Mode {
	case ModeNone:
		return
	case ModeConfig:
		setDPIAware()
		owner := args.HWND
		if !isWindow(owner) {
			owner = 0
		}
		_, _ = windows.MessageBox(windows.HWND(owner), utf16(configText), utf16(configTitle), mbOK|mbIconInfo)
		return
	}

	exeDir := ""
	if exe, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exe)
	}
	cfgDir, _ := os.UserConfigDir()
	the = &app{
		dir:     ResolveDir(os.Getenv(dirEnv), exeDir, cfgDir),
		picker:  NewPicker(time.Now().UnixNano()),
		screens: map[uintptr]*screen{},
	}

	var err error
	if args.Mode == ModePreview {
		err = the.runPreview(args.HWND)
	} else {
		err = the.runSaver()
	}
	if err != nil {
		os.Exit(1)
	}
}

// the is the running saver; the window procedure reaches it from here.
var the *app

type app struct {
	dir     string
	preview bool
	parent  uintptr // preview: the dialog's little monitor

	picker  *Picker
	screens map[uintptr]*screen // by window; touched only on the UI thread

	quitting   bool
	mouseStart point
	mouseSeen  bool
}

// screen is one window: a monitor in /s, the dialog's preview in /p.
type screen struct {
	id   int
	hwnd uintptr
	w, h int

	cur     *Frame // what is shown; nil = black (empty or not loaded yet)
	empty   bool   // the folder had no photos: show the hint
	loading bool
	again   bool // the size changed while loading: load once more

	mu    sync.Mutex
	ready *loadResult // handed over from the loader goroutine
}

type loadResult struct {
	frame *Frame
	empty bool
}

var wndProcPtr = windows.NewCallback(wndProc)

func (a *app) register(cursor uintptr) error {
	hinst := call(procGetModuleHandleW, 0)
	wc := wndClassEx{
		Style:      csHRedraw | csVRedraw,
		WndProc:    wndProcPtr,
		Instance:   hinst,
		Cursor:     cursor,
		Background: call(procGetStockObject, blackBrush),
		ClassName:  utf16(className),
	}
	wc.Size = uint32(unsafe.Sizeof(wc))
	if r, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return err
	}
	return nil
}

func (a *app) create(exStyle, style uint32, x, y, w, h int32, parent uintptr) uintptr {
	hinst := call(procGetModuleHandleW, 0)
	return call(procCreateWindowExW, uintptr(exStyle),
		uintptr(unsafe.Pointer(utf16(className))), uintptr(unsafe.Pointer(utf16(title))),
		uintptr(style), uintptr(x), uintptr(y), uintptr(w), uintptr(h), parent, 0, hinst, 0)
}

// runSaver is /s: one topmost borderless window per monitor, no cursor, gone at the first input.
func (a *app) runSaver() error {
	setDPIAware()
	if err := a.register(0); err != nil {
		return err
	}
	a.mouseStart = cursorPos()

	var order []*screen
	for i, m := range monitors() {
		hwnd := a.create(wsExTopmost|wsExToolWindow, wsPopup, m.Left, m.Top, m.w(), m.h(), 0)
		if hwnd == 0 {
			continue
		}
		s := &screen{id: i, hwnd: hwnd, w: int(m.w()), h: int(m.h())}
		a.screens[hwnd] = s
		order = append(order, s)
	}
	if len(order) == 0 {
		return errors.New("no window")
	}

	call(procShowCursor, 0)
	for _, s := range order {
		call(procShowWindow, s.hwnd, swShow)
		call(procUpdateWindow, s.hwnd)
		a.load(s)
	}
	call(procSetForegroundWindow, order[0].hwnd)
	call(procSetFocus, order[0].hwnd)
	loop()
	return nil
}

// runPreview is /p: a child window filling the dialog's little monitor, until the dialog goes.
func (a *app) runPreview(parent uintptr) error {
	if !isWindow(parent) {
		return errors.New("no parent window")
	}
	a.preview = true
	a.parent = parent
	if err := a.register(call(procLoadCursorW, 0, idcArrow)); err != nil {
		return err
	}
	r := clientRect(parent)
	hwnd := a.create(0, wsChild|wsVisible, 0, 0, r.w(), r.h(), parent)
	if hwnd == 0 {
		return errors.New("no window")
	}
	s := &screen{hwnd: hwnd, w: int(r.w()), h: int(r.h())}
	a.screens[hwnd] = s
	a.load(s)
	setTimer(hwnd, timerParent, 1000)
	loop()
	return nil
}

func loop() {
	var m msg
	for {
		r := int32(call(procGetMessageW, uintptr(unsafe.Pointer(&m)), 0, 0, 0))
		if r <= 0 { // 0 = WM_QUIT, -1 = error
			return
		}
		call(procTranslateMessage, uintptr(unsafe.Pointer(&m)))
		call(procDispatchMessageW, uintptr(unsafe.Pointer(&m)))
	}
}

func (a *app) quit() {
	if a.quitting {
		return
	}
	a.quitting = true
	call(procPostQuitMessage, 0)
}

func wndProc(hwnd, m, wp, lp uintptr) uintptr {
	a := the
	if a == nil {
		return defWindowProc(hwnd, m, wp, lp)
	}
	s := a.screens[hwnd]

	switch m {
	case wmPaint:
		if s != nil {
			a.paint(s)
			return 0
		}
	case wmEraseBkgnd:
		if s != nil {
			return 1 // WM_PAINT covers every pixel
		}
	case wmTimer:
		switch wp {
		case timerChange:
			killTimer(hwnd, timerChange)
			if s != nil {
				a.load(s)
			}
			return 0
		case timerParent:
			if !isWindow(a.parent) {
				a.quit()
			}
			return 0
		}
	case wmFrameReady:
		if s != nil {
			a.swap(s)
		}
		return 0
	case wmSize:
		w, h := int(lp&0xFFFF), int((lp>>16)&0xFFFF)
		if s != nil && w > 0 && h > 0 && (w != s.w || h != s.h) {
			s.w, s.h = w, h
			a.load(s)
		}
	case wmDestroy:
		a.quit()
		return 0
	case wmDPIChanged:
		if !a.preview {
			return 0 // the window already covers its monitor in real pixels; keep it
		}
	}

	if a.preview {
		return defWindowProc(hwnd, m, wp, lp)
	}

	switch m {
	case wmSetCursor:
		call(procSetCursor, 0)
		return 1
	case wmActivateApp:
		if wp == 0 {
			a.quit()
		}
	case wmSysCommand:
		if wp&0xFFF0 == scScreenSave {
			return 0 // already running
		}
	case wmKeyDown, wmSysKeyDown, wmLButtonDown, wmRButtonDown, wmMButtonDown, wmXButtonDown,
		wmMouseWheel, wmMouseHWheel:
		a.quit()
		return 0
	case wmMouseMove:
		// Windows sends one as the windows appear; only real movement counts.
		if !a.mouseSeen {
			a.mouseSeen = true
			return 0
		}
		p := cursorPos()
		if MovedFar(a.mouseStart.X, a.mouseStart.Y, p.X, p.Y) {
			a.quit()
		}
		return 0
	}
	return defWindowProc(hwnd, m, wp, lp)
}

// load prepares the next photo for s off the UI thread; swap shows it when it is ready.
func (a *app) load(s *screen) {
	if s.loading {
		s.again = true
		return
	}
	s.loading = true
	w, h, hwnd := s.w, s.h, s.hwnd
	go func() {
		res := a.next(w, h)
		s.mu.Lock()
		s.ready = &res
		s.mu.Unlock()
		postMessage(hwnd, wmFrameReady, 0, 0)
	}()
}

// next lists the folder afresh and decodes the bag's next photo at w×h.
func (a *app) next(w, h int) loadResult {
	for try := 0; try < loadTries; try++ {
		paths := ListPhotos(a.dir)
		if len(paths) == 0 {
			return loadResult{empty: true}
		}
		a.picker.SetSequence(ReadSequence(a.dir))
		if f, err := LoadFrame(a.picker.Pick(paths), w, h); err == nil {
			return loadResult{frame: f}
		}
	}
	return loadResult{} // nothing usable right now: keep what is shown
}

func (a *app) swap(s *screen) {
	s.mu.Lock()
	res := s.ready
	s.ready = nil
	s.mu.Unlock()
	s.loading = false
	if res == nil {
		return
	}
	switch {
	case res.empty:
		s.cur, s.empty = nil, true
		a.picker.Shown(s.id, "")
		invalidate(s.hwnd)
	case res.frame != nil:
		s.cur, s.empty = res.frame, false
		a.picker.Shown(s.id, res.frame.Path)
		invalidate(s.hwnd)
	}
	if s.again {
		s.again = false
		a.load(s)
		return
	}
	every := ReadSettings(a.dir)
	if s.cur == nil {
		every = min(every, retryEvery)
	}
	setTimer(s.hwnd, timerChange, uint32(every/time.Millisecond))
}

func (a *app) paint(s *screen) {
	var ps paintStruct
	hdc := call(procBeginPaint, s.hwnd, uintptr(unsafe.Pointer(&ps)))
	defer call(procEndPaint, s.hwnd, uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	rc := clientRect(s.hwnd)

	if f := s.cur; f != nil && len(f.Pix) == 4*f.W*f.H && len(f.Pix) > 0 {
		bi := bitmapInfo{Header: bitmapInfoHeader{
			Width:       int32(f.W),
			Height:      -int32(f.H), // top-down rows
			Planes:      1,
			BitCount:    32,
			Compression: biRGB,
		}}
		bi.Header.Size = uint32(unsafe.Sizeof(bi.Header))
		call(procSetStretchBltMode, hdc, colorOnColor)
		_, _, _ = procStretchDIBits.Call(hdc,
			0, 0, uintptr(rc.w()), uintptr(rc.h()),
			0, 0, uintptr(f.W), uintptr(f.H),
			uintptr(unsafe.Pointer(&f.Pix[0])), uintptr(unsafe.Pointer(&bi)),
			dibRGBColors, srcCopy)
		return
	}

	call(procFillRect, hdc, uintptr(unsafe.Pointer(&rc)), call(procGetStockObject, blackBrush))
	if s.empty {
		a.drawHint(s, hdc, rc)
	}
}

// drawHint writes the "no photos yet" line, small and grey, in the middle (wrapped in the preview).
func (a *app) drawHint(s *screen, hdc uintptr, rc rect) {
	px := int32(16 * dpiOf(s.hwnd, hdc) / 96)
	margin := int32(24)
	if a.preview {
		px = min(max(rc.h()/10, 8), 14)
		margin = 6
	}
	font := call(procCreateFontW, uintptr(-px), 0, 0, 0, fwNormal, 0, 0, 0, defaultCharset, 0, 0,
		clearTypeQuality, ffSwiss, uintptr(unsafe.Pointer(utf16("Segoe UI"))))
	if font != 0 {
		old := call(procSelectObject, hdc, font)
		defer call(procDeleteObject, font)
		defer call(procSelectObject, hdc, old)
	}
	call(procSetTextColor, hdc, 0x808080)
	call(procSetBkMode, hdc, bkTransparent)

	text := utf16(emptyText)
	box := rect{Left: rc.Left + margin, Right: rc.Right - margin}
	if box.w() <= 0 {
		return
	}
	// Measure the wrapped height, then centre the box vertically.
	m := box
	call(procDrawTextW, hdc, uintptr(unsafe.Pointer(text)), ^uintptr(0), uintptr(unsafe.Pointer(&m)),
		dtCenter|dtWordBreak|dtNoPrefix|dtCalcRect)
	box.Top = rc.Top + (rc.h()-m.h())/2
	box.Bottom = box.Top + m.h()
	call(procDrawTextW, hdc, uintptr(unsafe.Pointer(text)), ^uintptr(0), uintptr(unsafe.Pointer(&box)),
		dtCenter|dtWordBreak|dtNoPrefix)
}
