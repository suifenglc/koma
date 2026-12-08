//go:build linux

package winapi

import (
	"errors"
	"image"
	"image/color"
	"testing"
)

const xrandrDump = `Screen 0: minimum 320 x 200, current 3840x1080, maximum 32767x32767
  eDP-1 connected primary 1920x1080+0+0 (normal left aligned x normal y)
  	1920x1080+16+9  59.9*   60.0  
  HDMI-1 connected 1920x1080+1920+0
  	1920x1080+0+0  60.0*
  VGA-1 disconnected
`

// TestParseXrandrMonitors verifies the X11 monitor geometry reader skips
// disconnected outputs and reports each connected one in physical pixels.
func TestParseXrandrMonitors(t *testing.T) {
	mons := parseXrandrMonitors(xrandrDump)
	if len(mons) != 2 {
		t.Fatalf("monitors = %d, want 2 (%+v)", len(mons), mons)
	}
	if mons[0].DeviceName != "eDP-1" || !mons[0].Primary || mons[0].Handle == 0 {
		t.Errorf("primary monitor = %+v", mons[0])
	}
	if mons[0].Bounds != image.Rect(0, 0, 1920, 1080) {
		t.Errorf("primary bounds = %v, want (0,0)-(1920,1080)", mons[0].Bounds)
	}
	if mons[1].Bounds != image.Rect(1920, 0, 3840, 1080) {
		t.Errorf("secondary bounds = %v, want (1920,0)-(3840,1080)", mons[1].Bounds)
	}
	// The work area mirrors the bounds on X11: the overlay only needs a
	// non-empty rect to size its full-bleed surface.
	if mons[0].Work.Empty() {
		t.Errorf("primary work area = empty, want a usable rect")
	}
}

// TestParseWlrRandrOutputs verifies the wlroots geometry reader handles negative
// offsets, which left-extended monitor layouts produce.
func TestParseWlrRandrOutputs(t *testing.T) {
	out := "HDMI-A-1 1920,0,1920x1080,144.00,true\neDP-1 -5120,0,2560x1440,60.00,true\n"
	mons := parseWlrRandrOutputs(out)
	if len(mons) != 2 {
		t.Fatalf("monitors = %d, want 2 (%+v)", len(mons), mons)
	}
	if mons[0].DeviceName != "HDMI-A-1" || !mons[0].Primary {
		t.Errorf("first monitor = %+v, want HDMI-A-1 primary", mons[0])
	}
	if mons[1].Bounds != image.Rect(-5120, 0, -2560, 1440) {
		t.Errorf("negative offset bounds = %v, want (-5120,0)-(-2560,1440)", mons[1].Bounds)
	}
	if got := unionMonitorBounds(mons); got != image.Rect(-5120, 0, 3840, 1440) {
		t.Errorf("union = %v, want (-5120,0)-(3840,1440)", got)
	}
}

const swayOutputs = `[
  {
    "name": "HDMI-A-1",
    "x": 0,
    "y": 0,
    "width": 1920,
    "height": 1080,
    "active": true,
    "disabled": false,
    "current_mode": { "width": 1920, "height": 1080 }
  },
  {
    "name": "DP-1",
    "x": 1920,
    "y": 0,
    "width": 2560,
    "height": 1440,
    "active": false,
    "disabled": true
  }
]
`

const hyprMonitors = `[
  { "id": 1, "name": "eDP-1", "x": 0, "y": 0, "width": 1920, "height": 1080 },
  { "id": 2, "name": "DP-1", "x": 1920, "y": 0, "width": 2560, "height": 1440 }
]
`

// TestParseWaylandJSONOutputs verifies the swaymsg and hyprctl readers share
// one parser and drop outputs the compositor marked disabled.
func TestParseWaylandJSONOutputs(t *testing.T) {
	mons := parseWaylandJSONOutputs(swayOutputs)
	if len(mons) != 1 {
		t.Fatalf("sway outputs = %d, want 1 (%+v)", len(mons), mons)
	}
	if mons[0].DeviceName != "HDMI-A-1" || mons[0].Bounds != image.Rect(0, 0, 1920, 1080) {
		t.Errorf("sway monitor = %+v", mons[0])
	}
	if !mons[0].Primary {
		t.Errorf("single output should be primary")
	}

	two := parseWaylandJSONOutputs(hyprMonitors)
	if len(two) != 2 {
		t.Fatalf("hyprctl monitors = %d, want 2", len(two))
	}
	if two[1].DeviceName != "DP-1" || two[1].Bounds != image.Rect(1920, 0, 4480, 1440) {
		t.Errorf("hyprctl second monitor = %+v", two[1])
	}
	if two[0].Primary && two[1].Primary {
		t.Errorf("more than one primary monitor")
	}

	if m := parseWaylandJSONOutputs("not json"); m != nil {
		t.Errorf("bad payload = %+v, want nil", m)
	}
}

// TestParseWestonDisplays verifies the weston geometry reader.
func TestParseWestonDisplays(t *testing.T) {
	out := "[20260101 12:00:00.000000] displays: { 1920x1080 } # 0\n"
	if got := parseWestonDisplays(out); got != image.Rect(0, 0, 1920, 1080) {
		t.Errorf("weston bounds = %v, want (0,0)-(1920,1080)", got)
	}
	if got := parseWestonDisplays("nothing useful here\n"); !got.Empty() {
		t.Errorf("no display line: bounds = %v, want empty", got)
	}
}

// TestParseXWindow verifies the xdotool window probe reads the shell geometry
// form, which is the only form that reports monitor-aware coordinates.
func TestParseXWindow(t *testing.T) {
	out := "Koma - Studio\nX=120\nY=64\nWIDTH=1024\nHEIGHT=768\nSCREEN=0\n"
	w := parseXWindow("20971571", out)
	if w.Handle != 20971571 {
		t.Errorf("handle = %d, want 20971571", w.Handle)
	}
	if w.Title != "Koma - Studio" {
		t.Errorf("title = %q", w.Title)
	}
	if w.Bounds != image.Rect(120, 64, 1144, 832) {
		t.Errorf("bounds = %v, want (120,64)-(1144,832)", w.Bounds)
	}
}

// TestParseXWindowRejectsJunk guards against a window that reports no usable
// geometry or an empty title, both of which would confuse the snap matcher.
func TestParseXWindowRejectsJunk(t *testing.T) {
	if w := parseXWindow("42", "X=10\nY=10\nWIDTH=8\nHEIGHT=8\n"); w.Title != "" {
		t.Errorf("tiny window: %+v, want rejected", w)
	}
	if w := parseXWindow("42", "Program Manager\nX=0\nY=0\nWIDTH=100\nHEIGHT=100\n"); w.Title != "" {
		t.Errorf("Program Manager: %+v, want rejected", w)
	}
}

// TestCropRect verifies the crop helper honours a negative capture origin, as
// left-extended X11 virtual screens produce.
func TestCropRect(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 4, 3))
	src.SetRGBA(3, 1, color.RGBA{255, 255, 255, 255})
	got, err := cropRect(src, image.Pt(-1, 0), image.Rect(-1, 0, 3, 2))
	if err != nil {
		t.Fatalf("cropRect error = %v", err)
	}
	if got.Bounds() != image.Rect(0, 0, 4, 2) {
		t.Fatalf("cropped bounds = %v, want (0,0)-(4,2)", got.Bounds())
	}
	white := color.RGBA{255, 255, 255, 255}
	black := color.RGBA{0, 0, 0, 255}
	if got.RGBAAt(3, 1) != white {
		t.Errorf("pixel(3,1) = %v, want white", got.RGBAAt(3, 1))
	}
	if got.RGBAAt(0, 0) != black {
		t.Errorf("pixel(0,0) = %v, want black", got.RGBAAt(0, 0))
	}
}

// TestCropRectRejectsMisses guards against a rect that falls outside the
// captured screen.
func TestCropRectRejectsMisses(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for _, r := range []image.Rectangle{
		image.Rect(5, 5, 9, 9),
		image.Rect(-3, -3, -1, -1),
		image.Rectangle{},
	} {
		if _, err := cropRect(src, image.Point{}, r); err == nil {
			t.Errorf("rect %v: cropRect succeeded, want error", r)
		}
	}
}

// TestToOpaqueRGBA verifies a capture is normalised to packed opaque pixels, so
// the studio's blend math never meets a transparent channel.
func TestToOpaqueRGBA(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 2, 1))
	src.SetRGBA(0, 0, color.RGBA{10, 20, 30, 41})
	dst := toOpaqueRGBA(src)
	if dst.Bounds() != image.Rect(0, 0, 2, 1) {
		t.Fatalf("bounds = %v", dst.Bounds())
	}
	if c := dst.RGBAAt(0, 0); c.R != 10 || c.G != 20 || c.B != 30 || c.A != 255 {
		t.Errorf("pixel = (%d,%d,%d,%d), want (10,20,30,255)", c.R, c.G, c.B, c.A)
	}
}

// TestListMonitorsNeverNegative verifies every reported monitor owns a valid
// handle and a non-empty rect, or that a headless run reports none at all.
func TestListMonitorsNeverNegative(t *testing.T) {
	for i, m := range ListMonitors() {
		if m.Handle == 0 {
			t.Errorf("monitor %d: Handle = 0", i)
		}
		if m.Bounds.Dx() <= 0 || m.Bounds.Dy() <= 0 {
			t.Errorf("monitor %d: invalid bounds %v", i, m.Bounds)
		}
		if m.Scale <= 0 {
			t.Errorf("monitor %d: Scale = %v", i, m.Scale)
		}
	}
}

// TestParseMonitorsScale reads the scale GNOME persisted for its monitors, so a
// scaled Wayland session places the overlay in the session's logical units.
func TestParseMonitorsScale(t *testing.T) {
	dump := `<?xml version="1.0" encoding="UTF-8"?>
<monitors version="2">
  <monitor>
    <vendor>DEL</vendor>
    <product>0x1234</product>
    <width>1920</width>
    <height>1080</height>
    <rate>59.81</rate>
    <scale>2</scale>
    <transform>1</transform>
    <primary>1</primary>
    <monitorspec>1920x1080@59.81</monitorspec>
  </monitor>
</monitors>
`
	if got := parseMonitorsScale([]byte(dump)); got != 2 {
		t.Errorf("int scale = %v, want 2", got)
	}
	if got := parseMonitorsScale([]byte("<scale>1.5</scale>")); got != 1.5 {
		t.Errorf("fractional scale = %v, want 1.5", got)
	}
	if got := parseMonitorsScale([]byte("<monitors/></monitors>")); got != 1 {
		t.Errorf("absent scale = %v, want 1", got)
	}
	if got := parseMonitorsScale(nil); got != 1 {
		t.Errorf("empty dump = %v, want 1", got)
	}
}

// TestCaptureRectRejectsEmptyRect ensures the capture path validates its
// geometry before spawning a screenshot tool.
func TestCaptureRectRejectsEmptyRect(t *testing.T) {
	for _, r := range []image.Rectangle{
		image.Rectangle{},
		image.Rect(10, 10, 10, 20),
		image.Rect(10, 10, 5, 20),
	} {
		if img, err := CaptureRect(r); err == nil {
			t.Errorf("rect %v: CaptureRect = %+v, want error", r, img)
		}
	}
}

// TestCaptureRectReportsMissingTools keeps capture failures recognisable as a
// missing-tool error, so the app can disable the feature instead of surfacing a
// raw tool message.
func TestCaptureRectReportsMissingTools(t *testing.T) {
	img, err := CaptureRect(image.Rect(0, 0, 64, 64))
	if err == nil {
		if img == nil {
			t.Fatal("capture succeeded with a nil image")
		}
		t.Skip("screenshot tools are present in this session")
	}
	if !errors.Is(err, errLinuxCapture) {
		t.Errorf("error = %v, want errors.Is(err, errLinuxCapture)", err)
	}
}

// TestNewScreenGrabberRejectsEmptyRect keeps the scroll path from spawning a
// capture tool for a degenerate rect.
func TestNewScreenGrabberRejectsEmptyRect(t *testing.T) {
	if g, err := NewScreenGrabber(image.Rect(1, 1, 1, 5)); err == nil {
		t.Errorf("empty grabber rect: got %v, want error", g)
	}
}

// TestIsEscapePressedIsAlwaysFalse records the Linux limitation: the CLI toolset
// cannot observe key state, so the scroll loop falls back to pointer and
// timeout cancellation.
func TestIsEscapePressedIsAlwaysFalse(t *testing.T) {
	if IsEscapePressed() {
		t.Error("IsEscapePressed = true on Linux, want false")
	}
}

// TestElementProberIsNil verifies Linux reports element probing as unavailable
// rather than returning a prober that pretends to work.
func TestElementProberIsNil(t *testing.T) {
	if p := NewElementProber(); p != nil {
		t.Errorf("NewElementProber = %v, want nil", p)
	}
}
