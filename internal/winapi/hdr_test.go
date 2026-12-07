package winapi

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/png"
	"math"
	"testing"
)

func makeSyntheticHDRFrame(w, h int, sdrWhiteNits float32, fn func(x, y int) (r, g, b float32)) *HDRFrame {
	pix := make([]uint16, w*h*4)
	one := Float32ToHalfBits(1.0)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r, g, b := fn(x, y)
			off := (y*w + x) * 4
			pix[off+0] = Float32ToHalfBits(r)
			pix[off+1] = Float32ToHalfBits(g)
			pix[off+2] = Float32ToHalfBits(b)
			pix[off+3] = one
		}
	}
	return &HDRFrame{
		Width:        w,
		Height:       h,
		SDRWhiteNits: sdrWhiteNits,
		Float16:      pix,
	}
}

func TestHalfFloatRoundTrip(t *testing.T) {
	initHDRLUTs()
	samples := []float32{0, 0.001, 0.25, 0.5, 1.0, 3.0, 12.5, 50.0, -0.25}
	for _, v := range samples {
		h := Float32ToHalfBits(v)
		got := halfToFloatLUT[h]
		tol := float32(math.Max(0.001, math.Abs(float64(v))*0.002))
		if float32(math.Abs(float64(got-v))) > tol {
			t.Errorf("half roundtrip %.4f -> 0x%04x -> %.4f (tol %.4f)", v, h, got, tol)
		}
	}
	// NaN / -Inf clamp safely to 0, +Inf clamps safely to finite 125.0
	if got := halfToFloatLUT[0x7E00]; got != 0 {
		t.Errorf("NaN half expected 0, got %v", got)
	}
	if got := halfToFloatLUT[0xFC00]; got != 0 {
		t.Errorf("-Inf half expected 0, got %v", got)
	}
	if got := halfToFloatLUT[0x7C00]; got != 125.0 {
		t.Errorf("+Inf half expected 125.0, got %v", got)
	}
}

func TestToneMapPureSDRDesktopOnHDRMonitorIsExact(t *testing.T) {
	// Simulate Windows HDR with SDR brightness set to 240 nits (scRGB SDR white = 3.0).
	// A pure SDR desktop should bypass shoulder compression so SDR white stays 255, not gray.
	const sdrNits = 240.0
	const sdrScale = sdrNits / 80.0 // 3.0
	frame := makeSyntheticHDRFrame(4, 1, sdrNits, func(x, _ int) (float32, float32, float32) {
		switch x {
		case 0:
			return 0, 0, 0 // black
		case 1:
			return 0.214 * sdrScale, 0.214 * sdrScale, 0.214 * sdrScale // ~50% sRGB (~127)
		case 2:
			return 1.0 * sdrScale, 0, 0 // pure sRGB red
		default:
			return 1.0 * sdrScale, 1.0 * sdrScale, 1.0 * sdrScale // pure SDR white
		}
	})

	img := ToneMapHDRToSDR(frame)
	if img == nil {
		t.Fatalf("ToneMapHDRToSDR returned nil")
	}

	// Pixel 0: pure black
	if r, g, b := img.Pix[0], img.Pix[1], img.Pix[2]; r != 0 || g != 0 || b != 0 {
		t.Errorf("black pixel = (%d,%d,%d), want (0,0,0)", r, g, b)
	}
	// Pixel 1: mid gray ~127
	if g := img.Pix[4]; g < 125 || g > 129 {
		t.Errorf("mid gray pixel = %d, want 127卤2", g)
	}
	// Pixel 2: pure red (255, 0, 0)
	if r, g, b := img.Pix[8], img.Pix[9], img.Pix[10]; r != 255 || g != 0 || b != 0 {
		t.Errorf("red pixel = (%d,%d,%d), want (255,0,0)", r, g, b)
	}
	// Pixel 3: exact pure SDR white (255, 255, 255)
	if r, g, b := img.Pix[12], img.Pix[13], img.Pix[14]; r != 255 || g != 255 || b != 255 {
		t.Errorf("SDR white pixel = (%d,%d,%d), want (255,255,255)", r, g, b)
	}
}

func TestToneMapMixedHDRHighlightsPreservesSDRWhiteAndGradient(t *testing.T) {
	// Windows HDR at 240 nits SDR white + HDR highlights up to 960 nits (4x SDR white).
	const sdrNits = 240.0
	const sdrScale = sdrNits / 80.0 // 3.0
	nitsLevels := []float32{0, 60, 180, 240, 480, 720, 960}
	frame := makeSyntheticHDRFrame(len(nitsLevels), 1, sdrNits, func(x, _ int) (float32, float32, float32) {
		v := nitsLevels[x] / 80.0
		return v, v, v
	})

	img := ToneMapHDRToSDR(frame)
	if img == nil {
		t.Fatalf("ToneMapHDRToSDR returned nil")
	}

	// Verify strict monotonic highlight progression (no early clipping to flat 255 at 240/480 nits)
	// and crisp bright SDR white (~240+, never washed-out gray <225).
	prev := -1
	for x, nits := range nitsLevels {
		v := int(img.Pix[x*4])
		if v <= prev {
			t.Errorf("expected strictly increasing tone-mapped value at %.0f nits: got %d <= prev %d", nits, v, prev)
		}
		prev = v
	}
	sdrWhiteVal := img.Pix[3*4]
	if sdrWhiteVal < 235 || sdrWhiteVal > 250 {
		t.Errorf("SDR white (240 nits) on HDR frame = %d, want crisp bright white in [235, 250]", sdrWhiteVal)
	}
	if peakVal := img.Pix[(len(nitsLevels)-1)*4]; peakVal != 255 {
		t.Errorf("peak highlight (960 nits) = %d, want 255", peakVal)
	}
	_ = sdrScale
}

func TestEncodeHDRPNGValid16BitBT2020PQCICP(t *testing.T) {
	// Build a 16x8 HDR frame containing 0 nits, 80 nits, 240 nits, and 1000 nits bands.
	frame := makeSyntheticHDRFrame(16, 8, 240.0, func(x, _ int) (float32, float32, float32) {
		switch {
		case x < 4:
			return 0, 0, 0
		case x < 8:
			return 1.0, 1.0, 1.0 // 80 nits
		case x < 12:
			return 3.0, 3.0, 3.0 // 240 nits
		default:
			return 12.5, 12.5, 12.5 // 1000 nits
		}
	})

	crop := image.Rect(2, 1, 14, 7)
	raw, err := EncodeHDRPNG(frame, crop)
	if err != nil {
		t.Fatalf("EncodeHDRPNG failed: %v", err)
	}

	// 1. Verify PNG decodes cleanly via stdlib as 16-bit image with exact cropped dimensions.
	decoded, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("png.Decode failed: %v", err)
	}
	if got := decoded.Bounds(); got.Dx() != 12 || got.Dy() != 6 {
		t.Fatalf("decoded bounds = %v, want 12x6", got)
	}
	// Check PQ 16-bit values increase monotonically across 0 -> 80 -> 240 -> 1000 nits.
	r0, _, _, _ := decoded.At(0, 0).RGBA()  // orig x=2 (0 nits)
	r1, _, _, _ := decoded.At(3, 0).RGBA()  // orig x=5 (80 nits, PQ ~0.486 -> ~31800)
	r2, _, _, _ := decoded.At(7, 0).RGBA()  // orig x=9 (240 nits, PQ ~0.601 -> ~39400)
	r3, _, _, _ := decoded.At(11, 0).RGBA() // orig x=13 (1000 nits, PQ ~0.752 -> ~49300)
	if !(r0 == 0 && r0 < r1 && r1 < r2 && r2 < r3 && r3 > 48000 && r3 < 51000) {
		t.Fatalf("unexpected 16-bit PQ ramp: 0nit=%d 80nit=%d 240nit=%d 1000nit=%d", r0, r1, r2, r3)
	}

	// 2. Verify cICP chunk immediately follows IHDR with BT.2020 (9), PQ (16), RGB (0), Full (1) and valid CRC.
	const ihdrEnd = 8 + 25
	if len(raw) < ihdrEnd+16 {
		t.Fatalf("PNG too short for cICP chunk")
	}
	cLen := binary.BigEndian.Uint32(raw[ihdrEnd : ihdrEnd+4])
	cType := string(raw[ihdrEnd+4 : ihdrEnd+8])
	cData := raw[ihdrEnd+8 : ihdrEnd+12]
	cCRC := binary.BigEndian.Uint32(raw[ihdrEnd+12 : ihdrEnd+16])
	wantCRC := crc32.ChecksumIEEE(raw[ihdrEnd+4 : ihdrEnd+12])
	if cLen != 4 || cType != "cICP" || !bytes.Equal(cData, []byte{9, 16, 0, 1}) || cCRC != wantCRC {
		t.Fatalf("invalid cICP chunk: len=%d type=%q data=%v crc=0x%08x want=0x%08x", cLen, cType, cData, cCRC, wantCRC)
	}
}

func TestToneMapHDRToSDRIntoReusesBufferExactMatch(t *testing.T) {
	frame := makeSyntheticHDRFrame(160, 120, 240.0, func(x, y int) (float32, float32, float32) {
		v := float32((x*3+y*5)&0xFF) / 255.0 * 5.0
		return v, v * 0.85, v * 0.7
	})
	want := ToneMapHDRToSDR(frame)
	dst := image.NewRGBA(image.Rect(0, 0, 160, 120))
	got := ToneMapHDRToSDRInto(frame, dst)
	if got != dst {
		t.Fatalf("expected ToneMapHDRToSDRInto to reuse caller-supplied dst buffer")
	}
	if !bytes.Equal(got.Pix, want.Pix) {
		t.Fatalf("ToneMapHDRToSDRInto pixels differ from ToneMapHDRToSDR")
	}
}

func TestToneMapHDRToSDRWithFixedPeakPreventsWhitePumpingAndSubImageDst(t *testing.T) {
	// Frame with SDR white (1.0 normalized) + a bright 4x HDR highlight entering the viewport.
	// With fixedPeak=1.0 (locked from an SDR-start scroll session), SDR whites stay exact 255
	// instead of pumping down to ~243.
	frame := makeSyntheticHDRFrame(64, 32, 240.0, func(x, y int) (float32, float32, float32) {
		sdrWhite := float32(240.0 / 80.0) // 3.0 in scRGB = 1.0 normalized SDR white
		if x >= 32 {
			return sdrWhite * 4.0, sdrWhite * 4.0, sdrWhite * 4.0
		}
		return sdrWhite, sdrWhite, sdrWhite
	})
	// Pass a non-packed SubImage anchored at (0,0) to verify ToneMapHDRToSDRWithPeakInto
	// allocates a clean packed buffer instead of writing past row stride.
	parent := image.NewRGBA(image.Rect(0, 0, 128, 64))
	sub := parent.SubImage(image.Rect(0, 0, 64, 32)).(*image.RGBA)
	out := ToneMapHDRToSDRWithPeakInto(frame, sub, 1.0)
	if out == sub {
		t.Fatalf("expected non-packed SubImage dst not to be reused directly")
	}
	c := out.RGBAAt(4, 4)
	if c.R != 255 || c.G != 255 || c.B != 255 {
		t.Fatalf("expected locked fixedPeak=1.0 to keep SDR white at 255, got %+v", c)
	}
}

func TestIsHDRFrameAllBlackAndIsRGBAAllBlack(t *testing.T) {
	// Pure black HDR frame with opaque alpha=1.0 must still be detected as all-black.
	blackHDR := makeSyntheticHDRFrame(96, 64, 240.0, func(_, _ int) (float32, float32, float32) {
		return 0, 0, 0
	})
	if !IsHDRFrameAllBlack(blackHDR) {
		t.Fatalf("expected all-zero HDR frame (alpha=1) to report IsHDRFrameAllBlack=true")
	}

	// Negative / NaN / sub-threshold noise must also count as black.
	noisyBlackHDR := makeSyntheticHDRFrame(32, 32, 240.0, func(x, _ int) (float32, float32, float32) {
		if x%2 == 0 {
			return -0.05, 0, 0.0001
		}
		return float32(math.NaN()), -0.0, 0
	})
	if !IsHDRFrameAllBlack(noisyBlackHDR) {
		t.Fatalf("expected negative/NaN/sub-threshold HDR frame to report IsHDRFrameAllBlack=true")
	}

	// A single visible pixel tucked in the bottom-right corner (off strided grid) must NOT be all-black.
	tinySpotHDR := makeSyntheticHDRFrame(97, 65, 240.0, func(x, y int) (float32, float32, float32) {
		if x == 96 && y == 64 {
			return 0.5, 0.5, 0.5
		}
		return 0, 0, 0
	})
	if IsHDRFrameAllBlack(tinySpotHDR) {
		t.Fatalf("expected HDR frame with single non-black corner pixel to report IsHDRFrameAllBlack=false")
	}

	// Pure black RGBA (with alpha=255) -> all-black; single 1-LSB pixel -> non-black.
	blackImg := image.NewRGBA(image.Rect(0, 0, 97, 65))
	for i := 3; i < len(blackImg.Pix); i += 4 {
		blackImg.Pix[i] = 255
	}
	if !IsRGBAAllBlack(blackImg) {
		t.Fatalf("expected opaque all-black RGBA to report IsRGBAAllBlack=true")
	}
	blackImg.Pix[(64*97+96)*4] = 1
	if IsRGBAAllBlack(blackImg) {
		t.Fatalf("expected RGBA with single non-black corner pixel to report IsRGBAAllBlack=false")
	}
}

func TestSelectMonitorCaptureBlackFrameFallbacks(t *testing.T) {
	makeSolidRGBA := func(r, g, b uint8) *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, 16, 16))
		for i := 0; i < len(img.Pix); i += 4 {
			img.Pix[i+0], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = r, g, b, 255
		}
		return img
	}
	nonBlackHDR := makeSyntheticHDRFrame(16, 16, 240.0, func(_, _ int) (float32, float32, float32) {
		return 2.0, 2.0, 2.0
	})
	blackHDR := makeSyntheticHDRFrame(16, 16, 240.0, func(_, _ int) (float32, float32, float32) {
		return 0, 0, 0
	})
	nonBlackGDI := makeSolidRGBA(64, 128, 255)
	blackGDI := makeSolidRGBA(0, 0, 0)

	hdrMon := Monitor{DeviceName: `\\.\DISPLAY1`, Bounds: image.Rect(0, 0, 16, 16), HDREnabled: true, SDRWhiteNits: 240}
	sdrMon := Monitor{DeviceName: `\\.\DISPLAY1`, Bounds: image.Rect(0, 0, 16, 16), HDREnabled: false, SDRWhiteNits: 80}

	// 1. Healthy HDR capture stays on DXGI HDR without calling GDI.
	gdiCalls := 0
	mc, err := selectMonitorCapture(hdrMon,
		func(Monitor) (*HDRFrame, error) { return nonBlackHDR, nil },
		func(image.Rectangle) (*image.RGBA, error) { gdiCalls++; return nonBlackGDI, nil },
		nil,
	)
	if err != nil || mc.HDR == nil || IsRGBAAllBlack(mc.Image) || gdiCalls != 0 {
		t.Fatalf("healthy HDR: err=%v hdr=%v black=%v gdiCalls=%d", err, mc.HDR != nil, IsRGBAAllBlack(mc.Image), gdiCalls)
	}

	// 2. All-black DXGI HDR frame (e.g. fullscreen game DirectFlip/MPO) falls back to non-black GDI.
	mc, err = selectMonitorCapture(hdrMon,
		func(Monitor) (*HDRFrame, error) { return blackHDR, nil },
		func(image.Rectangle) (*image.RGBA, error) { return nonBlackGDI, nil },
		nil,
	)
	if err != nil || mc.HDR != nil || IsRGBAAllBlack(mc.Image) {
		t.Fatalf("black HDR -> GDI rescue failed: err=%v hdr=%v black=%v", err, mc.HDR != nil, IsRGBAAllBlack(mc.Image))
	}

	// 3. DXGI all-black error falls back cleanly to GDI.
	mc, err = selectMonitorCapture(hdrMon,
		func(Monitor) (*HDRFrame, error) { return nil, errDXGIAllBlack },
		func(image.Rectangle) (*image.RGBA, error) { return nonBlackGDI, nil },
		nil,
	)
	if err != nil || mc.HDR != nil || IsRGBAAllBlack(mc.Image) {
		t.Fatalf("errDXGIAllBlack -> GDI rescue failed: err=%v hdr=%v black=%v", err, mc.HDR != nil, IsRGBAAllBlack(mc.Image))
	}

	// 4. Genuine pure-black screen (both DXGI and GDI are black) still succeeds cleanly.
	mc, err = selectMonitorCapture(hdrMon,
		func(Monitor) (*HDRFrame, error) { return blackHDR, nil },
		func(image.Rectangle) (*image.RGBA, error) { return blackGDI, nil },
		nil,
	)
	if err != nil || mc.Image == nil {
		t.Fatalf("genuine black HDR screen should succeed cleanly: err=%v img=%v", err, mc.Image != nil)
	}

	// 5. Healthy SDR capture stays on GDI without calling DXGI.
	dxgiCalls := 0
	mc, err = selectMonitorCapture(sdrMon,
		nil,
		func(image.Rectangle) (*image.RGBA, error) { return nonBlackGDI, nil },
		func(Monitor) (*image.RGBA, error) { dxgiCalls++; return nonBlackGDI, nil },
	)
	if err != nil || IsRGBAAllBlack(mc.Image) || dxgiCalls != 0 {
		t.Fatalf("healthy SDR: err=%v black=%v dxgiCalls=%d", err, IsRGBAAllBlack(mc.Image), dxgiCalls)
	}

	// 6. All-black GDI capture on SDR monitor falls back to DXGI BGRA rescue.
	mc, err = selectMonitorCapture(sdrMon,
		nil,
		func(image.Rectangle) (*image.RGBA, error) { return blackGDI, nil },
		func(Monitor) (*image.RGBA, error) { return nonBlackGDI, nil },
	)
	if err != nil || IsRGBAAllBlack(mc.Image) {
		t.Fatalf("black SDR GDI -> DXGI rescue failed: err=%v black=%v", err, IsRGBAAllBlack(mc.Image))
	}
}

func BenchmarkToneMapHDRToSDR_4K(b *testing.B) {
	frame := makeSyntheticHDRFrame(3840, 2160, 240.0, func(x, y int) (float32, float32, float32) {
		v := float32((x+y)&0xFF) / 255.0 * 6.0 // mixed SDR + 480-nit HDR highlights
		return v, v * 0.9, v * 0.8
	})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = ToneMapHDRToSDR(frame)
	}
}

func BenchmarkEncodeHDRPNG_1080p(b *testing.B) {
	frame := makeSyntheticHDRFrame(1920, 1080, 240.0, func(x, y int) (float32, float32, float32) {
		v := float32((x+y)&0xFF) / 255.0 * 10.0
		return v, v * 0.85, v * 0.7
	})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := EncodeHDRPNG(frame, image.Rectangle{}); err != nil {
			b.Fatal(err)
		}
	}
}

