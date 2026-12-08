//go:build linux

package winapi

import (
	"bytes"
	"encoding/json"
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

// Koma captures the Linux desktop through the session's own screenshot tools
// instead of speaking a capture protocol directly, so it stays free of cgo and
// of X11/Wayland client libraries: scrot under X11, grim under Wayland.
//
// Both tools address a rectangle natively, so a capture comes back already
// sized to the requested rect. Geometry comes from the compositor the session
// actually runs: xrandr under X11, and the compositor's own query tool under
// Wayland (wlr-randr for wlroots, swaymsg, hyprctl, weston-info). When none of
// those answers, Koma captures the screen once and reads its own extent, so a
// single-monitor session still works with only grim installed.
//
// Screenshots and geometry alike report physical pixels, while the overlay
// window is sized in the session's logical units, so a scaled desktop also
// needs its scale factor: Koma reads it from GNOME's ~/.config/monitors.xml.
//
// Every entry point reports errLinuxCapture when the session lacks a usable
// tool, and the app then disables the affected feature instead of failing the
// whole capture.

var errLinuxCapture = errors.New("winapi: screenshot tools are unavailable on this desktop session")

const (
	// captureTimeout bounds one screenshot; PNG encoding of a 4K frame is the
	// slowest part of a tool capture.
	captureTimeout = 4 * time.Second
	// toolTimeout bounds a geometry query or a window probe.
	toolTimeout = 2 * time.Second
	// sdrWhiteNits is a fixed placeholder: Linux has no HDR desktop path, so
	// tone mapping never reads it.
	sdrWhiteNits = 200.0
)

// WindowInfo describes a visible top-level desktop window in physical pixels.
type WindowInfo struct {
	Handle       uintptr
	Title        string
	Bounds       image.Rectangle
	CornerRadius int // not detected on Linux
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
	displayServerOnce  sync.Once
	displayServerIsX11 bool

	waylandGeoMu   sync.Mutex
	waylandGeoList []Monitor
	waylandGeoAt   time.Time

	probeOnce sync.Once
	probeRect image.Rectangle
)

// displayServer reports whether the session is X11. A Wayland session also
// exports DISPLAY through XWayland, but those screens hold XWayland surfaces
// only, so grim is the only tool that can see a Wayland desktop.
func displayServer() (x11 bool) {
	displayServerOnce.Do(func() {
		displayServerIsX11 = strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) == "" &&
			(strings.TrimSpace(os.Getenv("DISPLAY")) != "" || hasTool("xdotool"))
	})
	return displayServerIsX11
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

// runCmd runs cmd and returns its trimmed stdout and stderr, killing it when
// timeout elapses.
func runCmd(timeout time.Duration, cmd *exec.Cmd) (string, string, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if timeout <= 0 {
		return strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String()), cmd.Run()
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	select {
	case err := <-done:
		return strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String()), err
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		return "", "", fmt.Errorf("%w: %s timed out after %s", errLinuxCapture, cmd.Path, timeout)
	}
}

// runTool runs name with argv and returns its trimmed stdout.
func runTool(timeout time.Duration, name string, argv ...string) (string, error) {
	if !hasTool(name) {
		return "", fmt.Errorf("%w: %s not found in PATH", errLinuxCapture, name)
	}
	out, errOut, err := runCmd(timeout, exec.Command(name, argv...))
	if err != nil {
		return "", fmt.Errorf("%w: %s %s: %v: %s", errLinuxCapture, name, strings.Join(argv, " "), err, errOut)
	}
	return out, nil
}

// captureToTemp asks name to write its screenshot into a temp PNG and returns
// the decoded pixels.
func captureToTemp(timeout time.Duration, name string, argv ...string) (*image.RGBA, error) {
	if !hasTool(name) {
		return nil, fmt.Errorf("%w: %s not found in PATH", errLinuxCapture, name)
	}
	f, err := os.CreateTemp("", "koma-capture-*.png")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errLinuxCapture, err)
	}
	path := f.Name()
	_ = f.Close()
	defer os.Remove(path)

	args := append(append([]string{}, argv...), path)
	_, errOut, err := runCmd(timeout, exec.Command(name, args...))
	if err != nil {
		return nil, fmt.Errorf("%w: %s %s: %v: %s", errLinuxCapture, name, strings.Join(argv, " "), err, errOut)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errLinuxCapture, err)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %s wrote an unreadable image: %v", errLinuxCapture, name, err)
	}
	return toOpaqueRGBA(img), nil
}

// toOpaqueRGBA copies img into a tightly packed *image.RGBA with alpha forced
// opaque, so downstream blend math never meets a half-transparent capture.
func toOpaqueRGBA(img image.Image) *image.RGBA {
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Src)
	for i := 3; i < len(dst.Pix); i += 4 {
		dst.Pix[i] = 255
	}
	return dst
}

// cropRect returns the rect part of full, whose top-left corner sits at
// origin in desktop coordinates (which may be negative on a left-extended
// virtual screen).
func cropRect(full *image.RGBA, origin image.Point, rect image.Rectangle) (*image.RGBA, error) {
	whole := image.Rect(origin.X, origin.Y, origin.X+full.Bounds().Dx(), origin.Y+full.Bounds().Dy())
	sub := rect.Canon().Intersect(whole)
	if sub.Dx() <= 0 || sub.Dy() <= 0 {
		return nil, fmt.Errorf("%w: rect %v misses the captured %v", errLinuxCapture, rect, whole)
	}
	dst := image.NewRGBA(image.Rect(0, 0, sub.Dx(), sub.Dy()))
	for y := 0; y < sub.Dy(); y++ {
		srcOff := (sub.Min.Y-origin.Y)*full.Stride + (sub.Min.X-origin.X)*4
		if srcOff < 0 || srcOff+sub.Dx()*4 > len(full.Pix) {
			return nil, fmt.Errorf("%w: capture is too small for %v", errLinuxCapture, rect)
		}
		dstOff := y * dst.Stride
		copy(dst.Pix[dstOff:dstOff+sub.Dx()*4], full.Pix[srcOff:srcOff+sub.Dx()*4])
	}
	return dst, nil
}

// captureFullScreen grabs whatever the session's tool can frame.
func captureFullScreen() (*image.RGBA, error) {
	switch {
	case displayServer() && hasTool("scrot"):
		return captureToTemp(captureTimeout, "scrot", "-z", "-o", "-F")
	case hasTool("grim"):
		return captureToTemp(captureTimeout, "grim")
	case hasTool("gnome-screenshot"):
		return captureToTemp(captureTimeout, "gnome-screenshot", "-f")
	}
	return nil, fmt.Errorf("%w: no screenshot tool found in PATH", errLinuxCapture)
}

// probeBounds captures the screen once and reads its extent, so a session with
// no geometry query tool still answers its own size.
func probeBounds() image.Rectangle {
	probeOnce.Do(func() {
		img, err := captureFullScreen()
		if err == nil && img != nil {
			probeRect = image.Rect(0, 0, img.Bounds().Dx(), img.Bounds().Dy())
		}
	})
	return probeRect
}

func ListMonitors() []Monitor {
	if displayServer() {
		var mons []Monitor
		if out, err := runTool(toolTimeout, "xrandr", "--query"); err == nil {
			mons = parseXrandrMonitors(out)
		}
		if len(mons) == 0 {
			if b := x11DisplayBounds(); !b.Empty() {
				mons = []Monitor{oneMonitor(1, "X11", b)}
			}
		}
		return mons
	}
	mons := waylandMonitorGeometry()
	if len(mons) == 0 {
		if b := probeBounds(); !b.Empty() {
			mons = []Monitor{oneMonitor(1, "wayland", b)}
		}
	}
	return sessionScaled(mons)
}

func oneMonitor(handle uintptr, name string, bounds image.Rectangle) Monitor {
	return Monitor{
		Handle: handle, DeviceName: name,
		Bounds: bounds, Work: bounds,
		DPI: 96, Scale: 1, Primary: true, SDRWhiteNits: sdrWhiteNits,
	}
}

var (
	sessionScaleOnce sync.Once
	sessionScaleVal  float64
)

// sessionScale reports the desktop's display scale, or 1 when nothing says
// otherwise. Geometry tools and screenshots alike answer in physical pixels,
// while the overlay window is sized in the session's logical units, so a scaled
// desktop needs the factor to land the overlay on screen. GNOME persists the
// scale it applied to each monitor in ~/.config/monitors.xml, the one source a
// capture tool never reports.
func sessionScale() float64 {
	sessionScaleOnce.Do(func() {
		if home := os.Getenv("HOME"); home != "" {
			if data, err := os.ReadFile(filepath.Join(home, ".config", "monitors.xml")); err == nil {
				sessionScaleVal = parseMonitorsScale(data)
			}
		}
	})
	if sessionScaleVal < 1 {
		return 1
	}
	return sessionScaleVal
}

// parseMonitorsScale reads the first "<scale>" entry of a monitors.xml dump.
// Fractional scaling reports a value such as 1.5, so the answer stays a float.
func parseMonitorsScale(data []byte) float64 {
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "<scale>") {
			continue
		}
		rest := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "<scale>"), "</scale>"))
		v, err := strconv.ParseFloat(rest, 64)
		if err != nil || v < 1 {
			continue
		}
		return v
	}
	return 1
}

// sessionScaled stamps the desktop scale onto every reported monitor, leaving
// geometry in physical pixels so cursor math keeps working unchanged.
func sessionScaled(mons []Monitor) []Monitor {
	s := sessionScale()
	if s <= 1 || len(mons) == 0 {
		return mons
	}
	for i := range mons {
		mons[i].Scale = s
		mons[i].DPI = int(96*s + 0.5)
	}
	return mons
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

// parseXrandrMonitors reads the "connected <WxH+X+Y>" lines of an xrandr
// --query dump. Each monitor's work area mirrors its bounds because xrandr does
// not report it and the overlay only needs the geometry to size its surface.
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
		bounds := image.Rect(x, y, x+w, y+h)
		mons = append(mons, Monitor{
			Handle: uintptr(len(mons) + 1), DeviceName: name,
			Bounds: bounds, Work: bounds,
			DPI: 96, Scale: 1, Primary: primary, SDRWhiteNits: sdrWhiteNits,
		})
		current = false
	}
	return mons
}

// xrandrScreenBounds reads xrandr's "Screen 0: <W>x<H>+<X>+<Y>" line, which
// spans every connected monitor in one coordinate space.
func xrandrScreenBounds() image.Rectangle {
	out, err := runTool(1500*time.Millisecond, "xrandr", "--query")
	if err != nil {
		return image.Rectangle{}
	}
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
	return image.Rectangle{}
}

// x11DisplayBounds is the whole virtual screen as xrandr (or xdotool) sees it.
func x11DisplayBounds() image.Rectangle {
	if b := xrandrScreenBounds(); !b.Empty() {
		return b
	}
	out, err := runTool(1500*time.Millisecond, "xdotool", "getdisplaygeometry")
	if err != nil {
		return image.Rectangle{}
	}
	var w, h int
	if _, err := fmt.Sscanf(out, "%d %d", &w, &h); err == nil && w > 0 && h > 0 {
		return image.Rect(0, 0, w, h)
	}
	return image.Rectangle{}
}

// x11GrabOrigin is the anchor of a full-screen scrot grab, i.e. the virtual
// screen's top-left corner.
func x11GrabOrigin() image.Point {
	if b := xrandrScreenBounds(); !b.Empty() {
		return b.Min
	}
	return image.Point{}
}

// waylandMonitorGeometry asks the compositor for its outputs, trying the tool
// each family ships, cached briefly so a hot-plug settles.
func waylandMonitorGeometry() []Monitor {
	waylandGeoMu.Lock()
	defer waylandGeoMu.Unlock()
	if waylandGeoList != nil && time.Since(waylandGeoAt) < 2*time.Second {
		return waylandGeoList
	}
	waylandGeoList = queryWaylandMonitors()
	waylandGeoAt = time.Now()
	return waylandGeoList
}

func queryWaylandMonitors() []Monitor {
	if out, err := runTool(toolTimeout, "wlr-randr", "--output"); err == nil {
		if m := parseWlrRandrOutputs(out); len(m) > 0 {
			return m
		}
	}
	if out, err := runTool(toolTimeout, "swaymsg", "-t", "outputs"); err == nil {
		if m := parseWaylandJSONOutputs(out); len(m) > 0 {
			return m
		}
	}
	if out, err := runTool(toolTimeout, "hyprctl", "monitors", "-j"); err == nil {
		if m := parseWaylandJSONOutputs(out); len(m) > 0 {
			return m
		}
	}
	if out, err := runTool(toolTimeout, "weston-info", "-t", "displays"); err == nil {
		if b := parseWestonDisplays(out); !b.Empty() {
			return []Monitor{oneMonitor(1, "weston-output-1", b)}
		}
	}
	return nil
}

// parseWlrRandrOutputs reads "wlr-randr --output" lines such as
// "HDMI-A-1 1920,0,1920x1080,144.00,true".
func parseWlrRandrOutputs(out string) []Monitor {
	var mons []Monitor
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		var x, y, w, h int
		if _, err := fmt.Sscanf(fields[1], "%d,%d,%dx%d", &x, &y, &w, &h); err != nil || w <= 0 || h <= 0 {
			continue
		}
		mons = append(mons, Monitor{
			Handle: uintptr(len(mons) + 1), DeviceName: fields[0],
			Bounds: image.Rect(x, y, x+w, y+h), Work: image.Rect(x, y, x+w, y+h),
			DPI: 96, Scale: 1, Primary: len(mons) == 0, SDRWhiteNits: sdrWhiteNits,
		})
	}
	return mons
}

// parseWaylandJSONOutputs reads swaymsg's and hyprctl's output lists.
func parseWaylandJSONOutputs(out string) []Monitor {
	var js []struct {
		Name     string `json:"name"`
		X        int    `json:"x"`
		Y        int    `json:"y"`
		Width    int    `json:"width"`
		Height   int    `json:"height"`
		Disabled bool   `json:"disabled"`
	}
	if err := json.Unmarshal([]byte(out), &js); err != nil {
		return nil
	}
	var mons []Monitor
	for _, o := range js {
		if o.Name == "" || o.Width <= 0 || o.Height <= 0 || o.Disabled {
			continue
		}
		mons = append(mons, Monitor{
			Handle: uintptr(len(mons) + 1), DeviceName: o.Name,
			Bounds: image.Rect(o.X, o.Y, o.X+o.Width, o.Y+o.Height),
			Work:   image.Rect(o.X, o.Y, o.X+o.Width, o.Y+o.Height),
			DPI:    96, Scale: 1, Primary: len(mons) == 0, SDRWhiteNits: sdrWhiteNits,
		})
	}
	return mons
}

// parseWestonDisplays reads weston-info's "displays: { <W>x<H> }" line.
func parseWestonDisplays(out string) image.Rectangle {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		i := strings.Index(line, "displays:")
		if i < 0 {
			continue
		}
		var w, h int
		if _, err := fmt.Sscanf(line[i:], "displays: { %dx%d", &w, &h); err == nil && w > 0 && h > 0 {
			return image.Rect(0, 0, w, h)
		}
	}
	return image.Rectangle{}
}

// VirtualDesktopBounds returns the combined geometry of all monitors in
// physical pixels, used by the overlay to size its full-bleed surface.
func VirtualDesktopBounds() image.Rectangle {
	if displayServer() {
		return x11DisplayBounds()
	}
	if b := unionMonitorBounds(waylandMonitorGeometry()); !b.Empty() {
		return b
	}
	return probeBounds()
}

// CaptureRect grabs rect straight from the desktop.
func CaptureRect(rect image.Rectangle) (*image.RGBA, error) {
	rect = rect.Canon()
	if rect.Dx() <= 0 || rect.Dy() <= 0 {
		return nil, fmt.Errorf("winapi: invalid capture rect %v", rect)
	}
	img, err := captureRegion(rect)
	if err != nil {
		return nil, err
	}
	return img, nil
}

// captureRegion asks the session's tool for rect, cropping it from a broader
// grab when the tool cannot address the rect itself.
func captureRegion(rect image.Rectangle) (*image.RGBA, error) {
	if displayServer() {
		if !hasTool("scrot") {
			return nil, fmt.Errorf("%w: scrot not found in PATH", errLinuxCapture)
		}
		// scrot addresses a rect directly, but its X,Y cannot be negative, so a
		// rect parked left of or above the origin is cropped from a full grab.
		if rect.Min.X >= 0 && rect.Min.Y >= 0 {
			img, err := captureToTemp(captureTimeout, "scrot", "-z", "-o", "-a",
				fmt.Sprintf("%d,%d,%d,%d", rect.Min.X, rect.Min.Y, rect.Dx(), rect.Dy()), "-F")
			if err == nil {
				return img, nil
			}
		}
		full, err := captureFullScreen()
		if err != nil {
			return nil, err
		}
		return cropRect(full, x11GrabOrigin(), rect)
	}
	if hasTool("grim") {
		img, err := captureToTemp(captureTimeout, "grim", "-g",
			fmt.Sprintf("%d,%d %dx%d", rect.Min.X, rect.Min.Y, rect.Dx(), rect.Dy()))
		if err == nil {
			return img, nil
		}
	}
	// Without a tool that addresses rects, take the monitor that holds the
	// rect's centre and crop it.
	if mons := waylandMonitorGeometry(); len(mons) > 0 {
		if m, ok := MonitorAtPoint(mons, image.Pt(rect.Min.X+rect.Dx()/2, rect.Min.Y+rect.Dy()/2)); ok {
			if img, err := captureMonitorImage(m); err == nil {
				return cropRect(img, m.Bounds.Min, rect)
			}
		}
	}
	return nil, fmt.Errorf("%w: no screenshot tool could address %v", errLinuxCapture, rect)
}

// CaptureRectAuto captures rect; Linux has no HDR desktop path.
func CaptureRectAuto(rect image.Rectangle) (*image.RGBA, error) {
	return CaptureRect(rect)
}

// CaptureMonitor freezes one monitor's contents.
func CaptureMonitor(m Monitor) (MonitorCapture, error) {
	img, err := captureMonitorImage(m)
	if err != nil {
		return MonitorCapture{}, err
	}
	return MonitorCapture{Monitor: m, Image: img}, nil
}

func captureMonitorImage(m Monitor) (*image.RGBA, error) {
	if displayServer() {
		full, err := captureFullScreen()
		if err != nil {
			return nil, err
		}
		return cropRect(full, x11GrabOrigin(), m.Bounds)
	}
	// grim can frame one output by name, which keeps multi-monitor Wayland
	// sessions exact even where a compositor frames only one output at a time.
	if m.DeviceName != "" && hasTool("grim") {
		img, err := captureToTemp(captureTimeout, "grim", "-o", m.DeviceName)
		if err == nil {
			return img, nil
		}
	}
	full, err := captureFullScreen()
	if err != nil {
		return nil, err
	}
	return cropRect(full, image.Point{}, m.Bounds)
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
			Monitor: oneMonitor(1, "virtual", b),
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
	return img, oneMonitor(1, "virtual", b), err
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
	out, err := runTool(toolTimeout, "xdotool", "search", "--onlyvisible", "--maxdepth", "2", "--name", "[^ ]")
	if err != nil {
		return nil
	}
	var wins []WindowInfo
	for _, id := range strings.Fields(out) {
		info, err := runTool(800*time.Millisecond, "xdotool", "getwindowname", id, "getwindowgeometry", "--shell", id)
		if err != nil {
			continue
		}
		w := parseXWindow(id, info)
		if w.Title == "" || w.Bounds.Dx() <= 0 {
			continue
		}
		wins = append(wins, w)
	}
	return wins
}

// parseXWindow reads "xdotool getwindowname <id> getwindowgeometry --shell <id>",
// which xdotool answers with the title and then X=/Y=/WIDTH=/HEIGHT= lines.
func parseXWindow(id, out string) WindowInfo {
	lines := strings.Split(out, "\n")
	var w, h, x, y int
	for _, line := range lines {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			continue
		}
		switch strings.ToUpper(strings.TrimSpace(k)) {
		case "X":
			x = n
		case "Y":
			y = n
		case "WIDTH":
			w = n
		case "HEIGHT":
			h = n
		}
	}
	if w < 24 || h < 24 {
		return WindowInfo{}
	}
	title := strings.TrimSpace(lines[0])
	if title == "" || title == "Program Manager" {
		return WindowInfo{}
	}
	return WindowInfo{
		Handle: uintptr(mustUint(id)),
		Title:  title,
		Bounds: image.Rect(x, y, x+w, y+h),
	}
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

func (*ElementProber) CollectShallow(uintptr, image.Rectangle) []SnapRect          { return nil }
func (*ElementProber) ProbePoint(uintptr, image.Rectangle, image.Point) []SnapRect { return nil }
func (*ElementProber) Close()                                                      {}

// TrimWorkingSet releases surplus memory back to the OS.
func TrimWorkingSet() {
	debug.FreeOSMemory()
}

const WheelDelta = 120

// ScreenGrabber re-captures one fixed rect repeatedly for the scroll stitcher.
type ScreenGrabber struct {
	rect   image.Rectangle
	closed bool
}

// NewScreenGrabber prepares repeated captures of rect.
func NewScreenGrabber(rect image.Rectangle) (*ScreenGrabber, error) {
	rect = rect.Canon()
	if rect.Dx() <= 0 || rect.Dy() <= 0 {
		return nil, fmt.Errorf("winapi: invalid grabber rect %v", rect)
	}
	if _, err := captureRegion(rect); err != nil {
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

// IsEscapePressed is always false on Linux: the CLI toolset cannot observe key
// state without taking the keyboard over, so the scroll loop relies on its
// pointer and timeout cancellation instead.
func IsEscapePressed() bool { return false }
