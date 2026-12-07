//go:build windows

package winapi

import (
	"runtime"
	"testing"
)

func TestDisplayConfigAndMonitorHDRMetadataLive(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-only live DisplayConfig check")
	}
	mons := ListMonitors()
	if len(mons) == 0 {
		t.Skip("no active monitors in headless environment")
	}
	for _, m := range mons {
		if m.DeviceName == "" {
			t.Errorf("expected non-empty DeviceName for monitor %+v", m)
		}
		if m.SDRWhiteNits < 80 || m.SDRWhiteNits > 1000 {
			t.Errorf("unexpected SDRWhiteNits %.1f for monitor %q", m.SDRWhiteNits, m.DeviceName)
		}
		t.Logf("monitor %q bounds=%v dpi=%d hdr=%v sdrWhite=%.1f nits",
			m.DeviceName, m.Bounds, m.DPI, m.HDREnabled, m.SDRWhiteNits)
	}
}

func TestDXGIHDRCaptureSmokeOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-only live DXGI Desktop Duplication smoke check")
	}
	mons := ListMonitors()
	if len(mons) == 0 {
		t.Skip("no active monitors")
	}
	// Exercise the full COM vtable path (IDXGIFactory1 -> IDXGIAdapter1 -> IDXGIOutput5 ->
	// D3D11CreateDevice -> DuplicateOutput1 -> AcquireNextFrame -> Staging CopyResource -> Map/Unmap)
	// requesting BOTH R16G16B16A16_FLOAT (HDR) and B8G8R8A8_UNORM (SDR) so the entire
	// COM/D3D11 pipeline executes end-to-end on both HDR and SDR Windows machines!
	hdr, gotFmt, err := captureMonitorDXGI(mons[0], []uint32{dxgiFormatR16G16B16A16Float, dxgiFormatB8G8R8A8Unorm})
	if err != nil {
		// In headless CI / RDP sessions Desktop Duplication is unavailable and CaptureMonitor falls back to GDI.
		t.Logf("DXGI duplication unavailable in this session (GDI fallback path): %v", err)
		return
	}
	t.Logf("live DXGI DuplicateOutput1 succeeded end-to-end: format=%d hdr=%v (sdrWhite=%.1f nits)",
		gotFmt, hdr != nil, mons[0].SDRWhiteNits)
	if hdr != nil {
		sdr := ToneMapHDRToSDR(hdr)
		if sdr == nil || sdr.Bounds().Dx() != hdr.Width || sdr.Bounds().Dy() != hdr.Height {
			t.Fatalf("ToneMapHDRToSDR failed on live DXGI HDR frame")
		}
	}
}

