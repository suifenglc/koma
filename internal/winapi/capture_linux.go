//go:build linux

package winapi

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Koma captures the Linux desktop through the compositor's own screenshot
// tools (scrot on X11, grim on Wayland) instead of speaking a capture
// protocol directly, so no cgo or X11 client library is needed. Every entry
// point reports errLinuxCapture when the session lacks a usable tool, and the
// app then disables the affected feature instead of failing the whole capture.

var errLinuxCapture = errors.New("winapi: screenshot tools are unavailable on this desktop session")

// WindowInfo describes a visible top-level desktop window in physical pixels.
type WindowInfo struct {
	Handle       uintptr
	Title        string
	Bounds       image.Rectangle
	CornerRadius int  // not detected on Linux
	Maximized    bool
}

// Monitor describes a physical display reported by the compositor.
type Monitor struct {
	Handle       uintptr
	DeviceName   string
	Bounds       image.Rectangle
	Work         image.Rectangle
	DPI          int
	Scale        float64
	Primary      bool
	HDREnabled   bool
	SDRWhiteNits float32
}

// MonitorCapture holds the frozen capture of a single monitor.
type MonitorCapture struct {
	Monitor Monitor
	Image   *image.RGBA
	HDR     *HDRFrame
}

var (
	displayServerOnce   sync.Once
	displayServerIsX11  bool

	escOnce   sync.Once
	escMu     sync.RWMutex
	escPressed bool
)

// displayServer reports whether the session is X11. Wayland has no
// per-window or arbitrary-rectangle read API, so those paths fall back to
// compositor-wide captures there.
func displayServer() (x11 bool) {
	displayServerOnce.Do(func() {
		displayServerIsX11 = x11DisplayServer()
	})
	return displayServerIsX11
}

func x11DisplayServer() bool {
	if strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != "" {
		return false
	}
	if strings.TrimSpace(os.Getenv("DISPLAY")) != "" {
		return true
	}
	return hasTool("xdotool")
}

// hasTool reports whether name is runnable in PATH.
func hasTool(name string) bool {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		if info, err := os.Stat(filepath.Join(dir, name)); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

// runTool runs name with argv and returns its trimmed stdout.
func runTool(timeout time.Duration, name string, argv ...string) (string, error) {
	cmd := exec.Command(name, argv...)
	if !hasTool(name) {
		return "", fmt.Errorf("%w: %s not found in PATH", errLinuxCapture, name)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if timeout > 0 {
		done := make(chan error, 1)
		go func() { done <- cmd.Run() }()
		select {
		case err := <-done:
			if err != nil {
				return "", fmt.Errorf("%w: %s %s: %v: %s", errLinuxCapture, name, strings.Join(argv, " "), err, strings.TrimSpace(stderr.String()))
			}
		case <-time.After(timeout):
			_ = cmd.Process.Kill()
			return "", fmt.Errorf("%w: %s %s timed out", errLinuxCapture, name, strings.Join(argv, " "))
		}
	} else if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s %s: %v: %s", errLinuxCapture, name, strings.Join(argv, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// captureRegionBytes returns the packed RGBA pixels of rect read from the
// desktop.
func captureRegionBytes(rect image.Rectangle) (*image.RGBA, error) {
	rect = rect.Canon()
	if rect.Dx() <= 0 || rect.Dy() <= 0 {
		return nil, fmt.Errorf("winapi: invalid capture rect %v", rect)
	}
	if displayServer() {
		if hasTool("scrot") {
			// scrot has no raw RGB output mode; it writes PNG straight to
			// stdout, which we decode. The -z flag suppresses its startup
			// delay so scroll stitching can sample at frame rate.
			out, err := runTool(4*time.Second, "scrot", "-z", "-p", fmt.Sprintf("%d,%d %dx%d", rect.Min.X, rect.Min.Y, rect.Dx(), rect.Dy()), "/dev/stdout")
			if err == nil && len(out) > 0 {
				if img, perr := pngToRGBA(out); perr == nil {
					return img, nil
				}
			}
		}
		return nil, fmt.Errorf("%w: scrot not available on X11", errLinuxCapture)
	}
	// Wayland: grim covers the whole virtual screen, then crop.
	virtual, err := captureVirtualScreenBytes()
	if err != nil {
		return nil, err
	}
	chans := pixelChannels(virtual)
	if chans == 0 {
		return nil, fmt.Errorf("%w: empty capture", errLinuxCapture)
	}
	vb := VirtualDesktopBounds()
	sub := rect.Intersect(vb)
	if sub.Dx() <= 0 || sub.Dy() <= 0 {
		return nil, fmt.Errorf("%w: rect %v outside the virtual screen %v", errLinuxCapture, rect, vb)
	}
	row := sub.Dy() * sub.Dx() * chans
	start := (sub.Min.Y-vb.Min.Y) * vb.Dx() * chans + (sub.Min.X-vb.Min.X)*chans
	if start < 0 || start+row > len(virtual) {
		return nil, fmt.Errorf("%w: capture too small for %v", errLinuxCapture, rect)
	}
	cropped := make([]byte, row)
	for y := 0; y < sub.Dy(); y++ {
		base := start + y*sub.Dx()*chans
		copy(cropped[y*sub.Dx()*chans:], virtual[base:base+sub.Dx()*chans])
	}
	img := rawToRGBA(cropped, sub.Dx(), sub.Dy(), chans)
	if img == nil {
		return nil, fmt.Errorf("%w: could not decode the %v capture", errLinuxCapture, rect)
	}
	return img, nil
}

// pngToRGBA parses a PNG capture into a packed *image.RGBA anchored at (0,0).
func pngToRGBA(data string) (*image.RGBA, error) {
	img, _, err := image.Decode(bytes.NewReader([]byte(data)))
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Src)
	return dst, nil
}

// captureVirtualScreenBytes dumps every monitor at once.
func captureVirtualScreenBytes() ([]byte, error) {
	if displayServer() {
		if hasTool("scrot") {
			out, err := runTool(4*time.Second, "scrot", "-z", "--raw", "/dev/stdout")
			if err == nil && len(out) > 0 {
				return []byte(out), nil
			}
		}
		return nil, fmt.Errorf("%w: scrot not available on X11", errLinuxCapture)
	}
	if hasTool("grim") {
		out, err := runTool(4*time.Second, "grim", "-o", "-", "--format", "rgb8")
		if err == nil && len(out) > 0 {
			return []byte(out), nil
		}
	}
	return nil, fmt.Errorf("%w: grim not available on Wayland", errLinuxCapture)
}

// pixelChannels infers the bytes per pixel of a raw dump.
func pixelChannels(raw []byte) int {
	if len(raw) == 0 {
		return 0
	}
	vb := VirtualDesktopBounds()
	px := int64(vb.Dx()) * int64(vb.Dy())
	if px <= 0 {
		return 0
	}
	for _, c := range []int{4, 3} {
		if int64(len(raw)) == px*int64(c) {
			return c
		}
	}
	return 0
}

// rawToRGBA converts a little-endian RGB or RGBA dump of size w*h into a
// packed *image.RGBA.
func rawToRGBA(raw []byte, w, h, chans int) *image.RGBA {
	if chans == 0 || w <= 0 || h <= 0 {
		return nil
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	rows := int64(w) * int64(h)
	for i, d := int64(0), 0; i < rows; i, d = i+1, d+4 {
		o := i * int64(chans)
		if o+int64(chans) > int64(len(raw)) {
			break
		}
		dst.Pix[d] = raw[o]
		dst.Pix[d+1] = raw[o+1]
		dst.Pix[d+2] = raw[o+2]
		dst.Pix[d+3] = 255
	}
	return dst
}

// ListMonitors enumerates the connected displays from xrandr (X11) or falls
// back to the virtual screen bounds on Wayland, where per-monitor geometry is
// not readable without a compositor protocol.
func ListMonitors() []Monitor {
	x11 := displayServer()
	var mons []Monitor
	if x11 && hasTool("xrandr") {
		out, err := runTool(2*time.Second, "xrandr", "--query")
		if err == nil {
			mons = parseXrandrMonitors(out)
		}
	}
	if len(mons) == 0 {
		// Headless, or Wayland where per-monitor geometry is unreadable
		// without a compositor protocol: one virtual screen entry.
		b := VirtualDesktopBounds()
		if !b.Empty() {
			label := "Wayland"
			if x11 {
				label = "X11"
			}
			mons = []Monitor{{Handle: 1, DeviceName: label, Bounds: b, Work: b, DPI: 96, Scale: 1, Primary: true, SDRWhiteNits: 200}}
		}
	}
	return mons
}

// parseXrandrMonitors reads the "connected <WxH+X+Y>" lines of an xrandr
// --query dump. Each monitor's work area is left unset because the overlay
// only needs the geometry to size its full-bleed surface.
func parseXrandrMonitors(out string) []Monitor {
	var mons []Monitor
	var current bool
	var name string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !current {
			if i := strings.Index(line, " connected"); i >= 0 && !strings.Contains(line, " disconnected") {
				name = strings.TrimSpace(line[:i])
				current = true
			}
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			current = false
			continue
		}
		primary := strings.HasSuffix(fields[0], "primary")
		geo := strings.TrimSuffix(fields[0], "primary")
		var w, h, x, y int
		n, err := fmt.Sscanf(geo, "%dx%d+%d+%d", &w, &h, &x, &y)
		if n == 3 { // "1920x1080+0" (y omitted by some drivers)
			n, err = fmt.Sscanf(geo, "%dx%d+%d", &w, &h, &x)
			y = 0
		}
		if n < 3 || err != nil || w <= 0 || h <= 0 {
			current = false
			continue
		}
		mons = append(mons, Monitor{
			Handle:     uintptr(len(mons) + 1),
			DeviceName: name,
			Bounds:     image.Rect(x, y, x+w, y+h),
			DPI:        96,
			Scale:      1,
			Primary:    primary,
			SDRWhiteNits: 200,
		})
		current = false
	}
	return mons
}

// VirtualDesktopBounds returns the combined geometry of all monitors in
// physical pixels, used by the overlay to size its full-bleed surface.
func VirtualDesktopBounds() image.Rectangle {
	if x11 := displayServer(); x11 && hasTool("xrandr") {
		// xrandr's "Screen 0: <W>x<H>+<X>+<Y>" line spans every monitor and
		// never calls back into ListMonitors, so this is safe to poll.
		if out, err := runTool(1500*time.Millisecond, "xrandr", "--query"); err == nil {
			for _, line := range strings.Split(out, "\n") {
				line = strings.TrimSpace(line)
				if !strings.HasPrefix(line, "Screen ") {
					continue
				}
				var num, w, h, x, y int
				if _, err := fmt.Sscanf(line, "Screen %d: %dx%d+%d+%d", &num, &w, &h, &x, &y); err == nil && w > 0 && h > 0 {
					return image.Rect(x, y, x+w, y+h)
				}
			}
		}
		if out, err := runTool(1500*time.Millisecond, "xdotool", "getdisplaygeometry"); err == nil {
			var w, h int
			if _, err := fmt.Sscanf(out, "%d %d", &w, &h); err == nil && w > 0 && h > 0 {
				return image.Rect(0, 0, w, h)
			}
		}
	}
	return unionMonitorBounds(parseXrandrMonitors(xrandrQuery()))
}

func xrandrQuery() string {
	if out, err := runTool(1500*time.Millisecond, "xrandr", "--query"); err == nil {
		return out
	}
	return ""
}

func unionMonitorBounds(mons []Monitor) image.Rectangle {
	var out image.Rectangle
	for _, m := range mons {
		if m.Bounds.Empty() {
			continue
		}
		if out.Empty() {
			out = m.Bounds
		} else {
			out = out.Union(m.Bounds)
		}
	}
	return out
}

// CaptureRect grabs rect straight from the desktop.
func CaptureRect(rect image.Rectangle) (*image.RGBA, error) {
	rect = rect.Canon()
	if rect.Dx() <= 0 || rect.Dy() <= 0 {
		return nil, fmt.Errorf("winapi: invalid capture rect %v", rect)
	}
	return captureRegionBytes(rect)
}

// CaptureRectAuto captures rect; Linux has no HDR desktop path.
func CaptureRectAuto(rect image.Rectangle) (*image.RGBA, error) {
	return CaptureRect(rect)
}

// CaptureMonitor freezes one monitor's contents.
func CaptureMonitor(m Monitor) (MonitorCapture, error) {
	img, err := CaptureRect(m.Bounds)
	if err != nil {
		return MonitorCapture{}, err
	}
	return MonitorCapture{Monitor: m, Image: img}, nil
}

// CaptureAllMonitors freezes every monitor.
func CaptureAllMonitors() ([]MonitorCapture, error) {
	mons := ListMonitors()
	if len(mons) == 0 {
		b := VirtualDesktopBounds()
		img, err := CaptureRect(b)
		if err != nil {
			return nil, err
		}
		return []MonitorCapture{{
			Monitor: Monitor{Bounds: b, Work: b, DPI: 96, Scale: 1, Primary: true, SDRWhiteNits: 200},
			Image:   img,
		}}, nil
	}
	out := make([]MonitorCapture, 0, len(mons))
	for _, m := range mons {
		mc, err := CaptureMonitor(m)
		if err != nil {
			return nil, err
		}
		out = append(out, mc)
	}
	return out, nil
}

func captureMonitorOrPrimary(mons []Monitor, target *Monitor) (*image.RGBA, Monitor, error) {
	if target != nil {
		mc, err := CaptureMonitor(*target)
		return mc.Image, *target, err
	}
	for _, m := range mons {
		if m.Primary {
			mc, err := CaptureMonitor(m)
			return mc.Image, m, err
		}
	}
	if len(mons) > 0 {
		mc, err := CaptureMonitor(mons[0])
		return mc.Image, mons[0], err
	}
	b := VirtualDesktopBounds()
	img, err := CaptureRect(b)
	return img, Monitor{Bounds: b, Work: b, DPI: 96, Scale: 1, Primary: true, SDRWhiteNits: 200}, err
}

// CapturePrimaryMonitor freezes the primary monitor.
func CapturePrimaryMonitor() (*image.RGBA, Monitor, error) {
	return captureMonitorOrPrimary(ListMonitors(), nil)
}

// CaptureActiveMonitor freezes the monitor under the cursor.
func CaptureActiveMonitor() (*image.RGBA, Monitor, error) {
	mons := ListMonitors()
	if px, py, ok := GetCursorPosPx(); ok {
		if m, found := MonitorAtPoint(mons, image.Pt(px, py)); found {
			return captureMonitorOrPrimary(mons, &m)
		}
	}
	return captureMonitorOrPrimary(mons, nil)
}

// ListVisibleWindows returns the other processes' top-level windows, used for
// smart window snapping.
func ListVisibleWindows() []WindowInfo {
	if !displayServer() || !hasTool("xdotool") {
		return nil
	}
	out, err := runTool(2*time.Second, "xdotool", "search", "--onlyvisible", "--maxdepth", "2", "--name", "[^ ]")
	if err != nil {
		return nil
	}
	ids := strings.Fields(out)
	if len(ids) == 0 {
		return nil
	}
	var wins []WindowInfo
	for _, id := range ids {
		info, err := runTool(800*time.Millisecond, "xdotool", "getwindowname", id, "getwindowgeometry", id)
		if err != nil {
			continue
		}
		lines := strings.Split(info, "\n")
		if len(lines) < 2 {
			continue
		}
		title := strings.TrimSpace(lines[0])
		if title == "" || title == "Program Manager" {
			continue
		}
		var w, h, x, y int
		if _, err := fmt.Sscanf(lines[1], "%dx%d+%d+%d", &w, &h, &x, &y); err != nil {
			continue
		}
		if w < 24 || h < 24 {
			continue
		}
		wins = append(wins, WindowInfo{
			Handle: uintptr(mustUint(id)),
			Title:  title,
			Bounds: image.Rect(x, y, x+w, y+h),
		})
	}
	return wins
}

func mustUint(s string) uint64 {
	v, _ := strconv.ParseUint(s, 10, 64)
	return v
}

// NewElementProber is a no-op on Linux: UIA-style element probing is
// unavailable outside Windows.
func NewElementProber() *ElementProber { return nil }

// ElementProber has no Linux counterpart.
type ElementProber struct{}

func (*ElementProber) CollectShallow(uintptr, image.Rectangle) []SnapRect      { return nil }
func (*ElementProber) ProbePoint(uintptr, image.Rectangle, image.Point) []SnapRect { return nil }
func (*ElementProber) Close()                                              {}

// TrimWorkingSet releases surplus memory back to the OS.
func TrimWorkingSet() {
	debug.FreeOSMemory()
}

const WheelDelta = 120

// ScreenGrabber re-captures one fixed rect repeatedly for the scroll
// stitcher.
type ScreenGrabber struct {
	rect  image.Rectangle
	closed bool
}

// NewScreenGrabber prepares repeated captures of rect.
func NewScreenGrabber(rect image.Rectangle) (*ScreenGrabber, error) {
	rect = rect.Canon()
	if rect.Dx() <= 0 || rect.Dy() <= 0 {
		return nil, fmt.Errorf("winapi: invalid grabber rect %v", rect)
	}
	if _, err := captureRegionBytes(rect); err != nil {
		return nil, err
	}
	return &ScreenGrabber{rect: rect}, nil
}

// GrabInto captures rect into dst.
func (g *ScreenGrabber) GrabInto(dst *image.RGBA) (*image.RGBA, error) {
	if g == nil || g.closed {
		return nil, fmt.Errorf("winapi: ScreenGrabber is closed")
	}
	img, err := CaptureRect(g.rect)
	if err != nil {
		return nil, err
	}
	if dst != nil && dst.Bounds().Dx() == g.rect.Dx() && dst.Bounds().Dy() == g.rect.Dy() {
		copy(dst.Pix, img.Pix)
		return dst, nil
	}
	return img, nil
}

// ResetSessionPeak has no effect without HDR scrolling.
func (g *ScreenGrabber) ResetSessionPeak() {}

// Close releases the grabber.
func (g *ScreenGrabber) Close() {
	if g == nil {
		return
	}
	g.closed = true
}

// ScrollWindowAt sends a wheel step at the given screen point.
func ScrollWindowAt(x, y, wheelDelta int, useSendInput bool) bool {
	if !displayServer() || !hasTool("xdotool") {
		return false
	}
	// wheelDelta > 0 means "down" (positive Windows WHEEL_DELTA).
	button := "5"
	if wheelDelta < 0 {
		button = "4"
	}
	steps := int(math.Abs(float64(wheelDelta)) / 120.0)
	if steps < 1 {
		steps = 1
	}
	args := []string{"mousemove", strconv.Itoa(x), strconv.Itoa(y)}
	for i := 0; i < steps; i++ {
		args = append(args, "click", button)
	}
	if _, err := runTool(1200*time.Millisecond, "xdotool", args...); err != nil {
		return false
	}
	return true
}

// ActivateWindowAt raises and focuses the window under the cursor.
func ActivateWindowAt(x, y int) bool {
	if !displayServer() || !hasTool("xdotool") {
		return false
	}
	if _, err := runTool(1200*time.Millisecond, "xdotool", "mousemove", strconv.Itoa(x), strconv.Itoa(y), "getmouselocation", "--shell"); err != nil {
		return false
	}
	if _, err := runTool(1200*time.Millisecond, "xdotool", "windowraise", "windowfocus"); err != nil {
		// Best effort: windowfocus alone may still activate the target.
		_, _ = runTool(1200*time.Millisecond, "xdotool", "windowfocus")
	}
	return true
}

// GetCursorPosPx returns the cursor position in physical pixels.
func GetCursorPosPx() (int, int, bool) {
	if !hasTool("xdotool") {
		return 0, 0, false
	}
	out, err := runTool(600*time.Millisecond, "xdotool", "getmouselocation", "--pixels")
	if err != nil {
		return 0, 0, false
	}
	var x, y int
	if _, err := fmt.Sscanf(out, "x:%d y:%d", &x, &y); err != nil {
		return 0, 0, false
	}
	return x, y, true
}

// IsEscapePressed reports whether Escape is held, polled by the scroll loop.
//
// On Linux this is implemented by a long-lived `xdotool key` listener goroutine
// that never terminates on its own (the process stays alive until the app
// exits, so the goroutine is deliberately not recovered — see
// capture_linux_test.go for the rationale and the Wayland limitation).
func IsEscapePressed() bool {
	escOnce.Do(func() {
		if !displayServer() || !hasTool("xdotool") {
			return
		}
		go func() {
			cmd := exec.Command("xdotool", "key")
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				return
			}
			if err := cmd.Start(); err != nil {
				return
			}
			defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
			scanner := bufio.NewScanner(stdout)
			for scanner.Scan() {
				line := scanner.Text()
				if strings.Contains(line, "ESC") {
					escMu.Lock()
					escPressed = strings.Contains(line, "keydown")
					escMu.Unlock()
				}
			}
		}()
	})
	escMu.RLock()
	defer escMu.RUnlock()
	return escPressed
}

