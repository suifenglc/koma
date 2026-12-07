//go:build linux

package winapi

import (
	"image"
	"testing"
)

// TestRawToRGBA verifies the raw RGB/RGBA -> *image.RGBA converter used by the
// X11 (scrot --raw) and Wayland (grim --format rgb8) capture paths.
func TestRawToRGBA(t *testing.T) {
	w, h := 3, 2
	cases := []struct {
		name string
		raw  []byte
		ch   int
	}{
		{
			name: "rgb",
			raw:  []byte{10, 20, 30, 40, 50, 60, 70, 80, 90, 100, 110, 120},
			ch:   3,
		},
		{
			name: "rgba",
			raw:  []byte{1, 2, 3, 255, 4, 5, 6, 0, 7, 8, 9, 1, 10, 11, 12, 254},
			ch:   4,
		},
	}
	for _, tc := range cases {
		img := rawToRGBA(tc.raw, w, h, tc.ch)
		if img == nil {
			t.Fatalf("%s: rawToRGBA returned nil", tc.name)
		}
		if img.Bounds() != image.Rect(0, 0, w, h) {
			t.Errorf("%s: bounds = %v, want %v", tc.name, img.Bounds(), image.Rect(0, 0, w, h))
		}
		c := img.RGBAAt(1, 1)
		if tc.ch == 3 {
			if c.R != 70 || c.G != 80 || c.B != 90 {
				t.Errorf("%s: pixel(1,1) = (%d,%d,%d), want (70,80,90)", tc.name, c.R, c.G, c.B)
			}
		} else {
			if c.R != 7 || c.G != 8 || c.B != 9 {
				t.Errorf("%s: pixel(1,1) = (%d,%d,%d), want (7,8,9)", tc.name, c.R, c.G, c.B)
			}
		}
		// Alpha must always be forced opaque so downstream blend math is stable.
		if c.A != 255 {
			t.Errorf("%s: alpha = %d, want 255", tc.name, c.A)
		}
	}
}

// TestPixelChannels infers the byte stride of a raw capture by the virtual
// screen size, and reports 0 for a capture that does not match.
func TestPixelChannels(t *testing.T) {
	// VirtualDesktopBounds falls back to a single synthetic monitor on
	// headless runs, but any non-empty rect yields a well-defined pixel
	// count; assert the arithmetic rather than the concrete geometry.
	b := VirtualDesktopBounds()
	if b.Empty() {
		// No display in the test environment: the helper must still answer
		// 0 instead of panicking on an empty rect.
		if ch := pixelChannels(make([]byte, 64)); ch != 0 {
			t.Fatalf("empty bounds: pixelChannels = %d, want 0", ch)
		}
		return
	}
	pix := int64(b.Dx()) * int64(b.Dy())
	if ch := pixelChannels(make([]byte, pix*3)); ch != 3 {
		t.Errorf("rgb payload: pixelChannels = %d, want 3", ch)
	}
	if ch := pixelChannels(make([]byte, pix*4)); ch != 4 {
		t.Errorf("rgba payload: pixelChannels = %d, want 4", ch)
	}
	if ch := pixelChannels(make([]byte, pix*2)); ch != 0 {
		t.Errorf("short payload: pixelChannels = %d, want 0", ch)
	}
	if ch := pixelChannels(nil); ch != 0 {
		t.Errorf("nil payload: pixelChannels = %d, want 0", ch)
	}
}

// TestRawToRGBARejectsBadInput guards the nil/short-buffer and zero-stride
// paths that a truncated capture from a slow tool would hit.
func TestRawToRGBARejectsBadInput(t *testing.T) {
	if img := rawToRGBA([]byte{1, 2, 3}, 4, 4, 0); img != nil {
		t.Fatalf("chans=0: rawToRGBA = %+v, want nil", img)
	}
	if img := rawToRGBA(nil, 0, 0, 3); img != nil {
		t.Fatalf("empty dims: rawToRGBA = %+v, want nil", img)
	}
	// A short payload is copied as far as it reaches; the remaining rows stay
	// black rather than aborting the whole capture.
	img := rawToRGBA([]byte{1, 2, 3}, 2, 2, 3)
	if img == nil {
		t.Fatal("short payload: rawToRGBA = nil, want partial image")
	}
	if c := img.RGBAAt(0, 0); c.R != 1 || c.G != 2 || c.B != 3 {
		t.Errorf("short payload: pixel(0,0) = (%d,%d,%d), want (1,2,3)", c.R, c.G, c.B)
	}
	if c := img.RGBAAt(1, 1); c.R != 0 || c.G != 0 || c.B != 0 {
		t.Errorf("short payload: pixel(1,1) = (%d,%d,%d), want (0,0,0)", c.R, c.G, c.B)
	}
}

// TestListMonitorsNeverNegative verifies the monitor list is always usable for
// the overlay, and that every entry owns a valid Handle and non-empty Bounds.
func TestListMonitorsNeverNegative(t *testing.T) {
	mons := ListMonitors()
	if len(mons) == 0 {
		// Headless containers legitimately have no display; the caller
		// falls back to VirtualDesktopBounds, so an empty list is fine.
		t.Skip("no monitors in this environment")
	}
	for i, m := range mons {
		if m.Handle == 0 {
			t.Errorf("monitor %d: Handle = 0", i)
		}
		if m.Bounds.Dx() <= 0 || m.Bounds.Dy() <= 0 {
			t.Errorf("monitor %d: invalid bounds %v", i, m.Bounds)
		}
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
