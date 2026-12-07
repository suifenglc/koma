//go:build !windows && !linux

package winapi

import (
	"errors"
	"image"
)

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

type MonitorCapture struct {
	Monitor Monitor
	Image   *image.RGBA
	HDR     *HDRFrame
}

type WindowInfo struct {
	Handle       uintptr
	Title        string
	Bounds       image.Rectangle
	CornerRadius int
	Maximized    bool
}

func ListMonitors() []Monitor                       { return nil }
func VirtualDesktopBounds() image.Rectangle         { return image.Rectangle{} }
func CaptureRect(image.Rectangle) (*image.RGBA, error)     { return nil, errors.New("unsupported platform") }
func CaptureRectAuto(image.Rectangle) (*image.RGBA, error) { return nil, errors.New("unsupported platform") }
func CaptureMonitor(Monitor) (MonitorCapture, error) {
	return MonitorCapture{}, errors.New("unsupported platform")
}
func CaptureAllMonitors() ([]MonitorCapture, error) { return nil, errors.New("unsupported platform") }
func CapturePrimaryMonitor() (*image.RGBA, Monitor, error) {
	return nil, Monitor{}, errors.New("unsupported platform")
}
func CaptureActiveMonitor() (*image.RGBA, Monitor, error) {
	return nil, Monitor{}, errors.New("unsupported platform")
}
func ListVisibleWindows() []WindowInfo                             { return nil }
func EnumChildWindowRects(uintptr, image.Rectangle) []SnapRect     { return nil }
func NewElementProber() *ElementProber                             { return nil }

type ElementProber struct{}

func (*ElementProber) CollectShallow(uintptr, image.Rectangle) []SnapRect             { return nil }
func (*ElementProber) ProbePoint(uintptr, image.Rectangle, image.Point) []SnapRect    { return nil }
func (*ElementProber) Close()                                                         {}
func TrimWorkingSet()                  {}

const WheelDelta = 120

type ScreenGrabber struct{}

func NewScreenGrabber(image.Rectangle) (*ScreenGrabber, error) {
	return nil, errors.New("unsupported platform")
}
func (*ScreenGrabber) GrabInto(*image.RGBA) (*image.RGBA, error) {
	return nil, errors.New("unsupported platform")
}
func (*ScreenGrabber) ResetSessionPeak() {}
func (*ScreenGrabber) Close()            {}
func ScrollWindowAt(int, int, int, bool) bool                { return false }
func ActivateWindowAt(int, int) bool                         { return false }
func GetCursorPosPx() (int, int, bool)                       { return 0, 0, false }
func IsEscapePressed() bool                                  { return false }
