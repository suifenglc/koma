package winapi

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"math"
	"runtime"
	"sync"
)

// errDXGIAllBlack reports a GPU desktop capture that returned an all-black
// frame, which selectMonitorCapture rescues with a software (GDI) capture.
// It is shared so the cross-platform fallback policy is testable everywhere.
var errDXGIAllBlack = errors.New("winapi: desktop surface remained all-black")

// HDRFrame holds a raw Windows scRGB linear floating-point desktop capture
// (DXGI_FORMAT_R16G16B16A16_FLOAT, where 1.0 = 80 nits in BT.709 primaries).
type HDRFrame struct {
	Width        int
	Height       int
	SDRWhiteNits float32  // Windows "SDR content brightness" in nits (default 80..480)
	Float16      []uint16 // 4 IEEE-754 binary16 channels per pixel (R, G, B, A)
}

func clampCropRect(bounds, r image.Rectangle) image.Rectangle {
	if r.Empty() {
		return bounds
	}
	return r.Canon().Intersect(bounds)
}

// Crop extracts a compact sub-region from the HDRFrame.
func (f *HDRFrame) Crop(r image.Rectangle) *HDRFrame {
	if f == nil || f.Width <= 0 || f.Height <= 0 || len(f.Float16) < f.Width*f.Height*4 {
		return nil
	}
	r = clampCropRect(image.Rect(0, 0, f.Width, f.Height), r)
	w, h := r.Dx(), r.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	out := make([]uint16, w*h*4)
	rowElems, srcStride := w*4, f.Width*4
	for y := range h {
		srcOff := (r.Min.Y+y)*srcStride + r.Min.X*4
		copy(out[y*rowElems:(y+1)*rowElems], f.Float16[srcOff:srcOff+rowElems])
	}
	return &HDRFrame{Width: w, Height: h, SDRWhiteNits: f.SDRWhiteNits, Float16: out}
}

var (
	hdrLUTOnce       sync.Once
	halfToFloatLUT   [65536]float32
	linearToSRGB8LUT [8193]uint8
)

func initHDRLUTs() {
	hdrLUTOnce.Do(func() {
		for i := range 65536 {
			halfToFloatLUT[i] = halfBitsToFloat32(uint16(i))
		}
		const maxIdx = len(linearToSRGB8LUT) - 1
		for i := range len(linearToSRGB8LUT) {
			x := float64(i) / float64(maxIdx)
			s := 12.92 * x
			if x > 0.0031308 {
				s = 1.055*math.Pow(x, 1.0/2.4) - 0.055
			}
			linearToSRGB8LUT[i] = uint8(min(255, max(0, int(math.Round(s*255.0)))))
		}
	})
}

func halfBitsToFloat32(h uint16) float32 {
	sign := uint32(h>>15) & 1
	exp := uint32(h>>10) & 0x1F
	frac := uint32(h) & 0x03FF
	switch exp {
	case 0:
		if frac == 0 {
			return 0
		}
		v := float32(frac) * (1.0 / (16384.0 * 1024.0))
		if sign != 0 {
			return -v
		}
		return v
	case 31:
		if frac != 0 || sign != 0 {
			return 0
		}
		return 125.0 // +Inf -> 10000 nits in scRGB
	default:
		return math.Float32frombits((sign << 31) | ((exp + 112) << 23) | (frac << 13))
	}
}

// Float32ToHalfBits encodes a float32 into IEEE-754 binary16.
func Float32ToHalfBits(f float32) uint16 {
	if math.IsNaN(float64(f)) {
		return 0x7E00
	}
	bits := math.Float32bits(f)
	sign := uint16((bits >> 16) & 0x8000)
	exp := int((bits>>23)&0xFF) - 127
	frac := bits & 0x007FFFFF

	if exp < -24 {
		return sign
	}
	if exp < -14 {
		mant := frac | 0x00800000
		shift := uint(-14 - exp + 13)
		return sign | uint16((mant+(1<<(shift-1)))>>shift)
	}
	if exp > 15 {
		return sign | 0x7C00
	}
	halfExp := uint16(exp+15) << 10
	halfFrac := uint16((frac + 0x00001000) >> 13)
	if halfFrac >= 0x0400 {
		halfFrac = 0
		halfExp += 0x0400
	}
	return sign | halfExp | halfFrac
}

func effectiveSDRWhiteNits(nits float32) float32 {
	if nits < 80 || nits > 1000 || math.IsNaN(float64(nits)) || math.IsInf(float64(nits), 0) {
		return 80.0
	}
	return nits
}

func hdrBlackThreshold(sdrWhiteNits float32) float32 {
	return float32(0.00015) * effectiveSDRWhiteNits(sdrWhiteNits) / 80.0
}

// hasNonBlackPixels runs a fast 32x32 strided probe followed by an exact full scan.
func hasNonBlackPixels(w, h int, probe func(x, y int) bool, scanRow func(y int) bool) bool {
	if w <= 0 || h <= 0 {
		return false
	}
	stepX, stepY := max(1, w/32), max(1, h/32)
	for y := stepY / 2; y < h; y += stepY {
		for x := stepX / 2; x < w; x += stepX {
			if probe(x, y) {
				return true
			}
		}
	}
	for y := range h {
		if scanRow(y) {
			return true
		}
	}
	return false
}

// IsHDRFrameAllBlack reports whether every pixel in frame maps to pure black.
func IsHDRFrameAllBlack(frame *HDRFrame) bool {
	if frame == nil || frame.Width <= 0 || frame.Height <= 0 || len(frame.Float16) < frame.Width*frame.Height*4 {
		return true
	}
	initHDRLUTs()
	thresh := hdrBlackThreshold(frame.SDRWhiteNits)
	src, w, h := frame.Float16, frame.Width, frame.Height
	rowElems := w * 4
	isLit := func(s []uint16, off int) bool {
		return halfToFloatLUT[s[off]] > thresh || halfToFloatLUT[s[off+1]] > thresh || halfToFloatLUT[s[off+2]] > thresh
	}
	return !hasNonBlackPixels(w, h,
		func(x, y int) bool { return isLit(src, y*rowElems+x*4) },
		func(y int) bool {
			row := src[y*rowElems : (y+1)*rowElems]
			for off := 0; off < rowElems; off += 4 {
				if isLit(row, off) {
					return true
				}
			}
			return false
		},
	)
}

// IsRGBAAllBlack reports whether every pixel in img has RGB == (0, 0, 0), ignoring alpha.
func IsRGBAAllBlack(img *image.RGBA) bool {
	if img == nil || img.Bounds().Empty() {
		return true
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	stride, pix := img.Stride, img.Pix
	if stride < w*4 || len(pix) < (h-1)*stride+w*4 {
		return true
	}
	rowBytes := w * 4
	return !hasNonBlackPixels(w, h,
		func(x, y int) bool {
			o := y*stride + x*4
			return pix[o]|pix[o+1]|pix[o+2] != 0
		},
		func(y int) bool {
			row := pix[y*stride : y*stride+rowBytes]
			for off := 0; off < rowBytes; off += 4 {
				if row[off]|row[off+1]|row[off+2] != 0 {
					return true
				}
			}
			return false
		},
	)
}

func reusePackedRGBA(dst *image.RGBA, w, h int) *image.RGBA {
	if dst != nil && dst.Bounds().Dx() == w && dst.Bounds().Dy() == h &&
		dst.Bounds().Min == (image.Point{}) && dst.Stride == w*4 && len(dst.Pix) >= w*h*4 {
		return dst
	}
	return image.NewRGBA(image.Rect(0, 0, w, h))
}

func copyBGRAToRGBA(dst, src []byte) {
	for i := 0; i < len(dst); i += 4 {
		dst[i+0] = src[i+2]
		dst[i+1] = src[i+1]
		dst[i+2] = src[i+0]
		dst[i+3] = 255
	}
}

// selectMonitorCapture orchestrates HDR/SDR capture with automatic black-frame cross-fallback.
func selectMonitorCapture(
	m Monitor,
	captureHDR func(Monitor) (*HDRFrame, error),
	captureGDI func(image.Rectangle) (*image.RGBA, error),
	captureSDRDXGI func(Monitor) (*image.RGBA, error),
) (MonitorCapture, error) {
	if m.HDREnabled {
		var blackHDR *HDRFrame
		if captureHDR != nil {
			if hdrFrame, err := captureHDR(m); err == nil && hdrFrame != nil {
				if !IsHDRFrameAllBlack(hdrFrame) {
					if sdr := ToneMapHDRToSDR(hdrFrame); sdr != nil {
						return MonitorCapture{Monitor: m, Image: sdr, HDR: hdrFrame}, nil
					}
				} else {
					blackHDR = hdrFrame
				}
			}
		}
		if img, err := captureGDI(m.Bounds); err == nil && img != nil {
			if !IsRGBAAllBlack(img) || blackHDR == nil {
				return MonitorCapture{Monitor: m, Image: img}, nil
			}
		} else if blackHDR == nil {
			return MonitorCapture{}, err
		}
		if sdr := ToneMapHDRToSDR(blackHDR); sdr != nil {
			return MonitorCapture{Monitor: m, Image: sdr, HDR: blackHDR}, nil
		}
		return MonitorCapture{}, fmt.Errorf("winapi: failed to capture HDR monitor %q", m.DeviceName)
	}

	img, err := captureGDI(m.Bounds)
	if err != nil {
		if captureSDRDXGI != nil {
			if dxImg, derr := captureSDRDXGI(m); derr == nil && dxImg != nil {
				return MonitorCapture{Monitor: m, Image: dxImg}, nil
			}
		}
		return MonitorCapture{}, err
	}
	if IsRGBAAllBlack(img) && captureSDRDXGI != nil {
		if dxImg, derr := captureSDRDXGI(m); derr == nil && dxImg != nil && !IsRGBAAllBlack(dxImg) {
			return MonitorCapture{Monitor: m, Image: dxImg}, nil
		}
	}
	return MonitorCapture{Monitor: m, Image: img}, nil
}

func ToneMapHDRToSDR(frame *HDRFrame) *image.RGBA {
	return ToneMapHDRToSDRWithPeakInto(frame, nil, 0)
}

func ToneMapHDRToSDRInto(frame *HDRFrame, dst *image.RGBA) *image.RGBA {
	return ToneMapHDRToSDRWithPeakInto(frame, dst, 0)
}

// DetectHDRPeak returns the normalized peak RGB value relative to SDR white, clamped to [1.0, 25.0].
func DetectHDRPeak(frame *HDRFrame) float32 {
	if frame == nil || frame.Width <= 0 || frame.Height <= 0 || len(frame.Float16) < frame.Width*frame.Height*4 {
		return 1.0
	}
	initHDRLUTs()
	invSDR := float32(80.0) / effectiveSDRWhiteNits(frame.SDRWhiteNits)
	src := frame.Float16
	step := 1
	if frame.Width*frame.Height > 512*512 {
		step = 2
	}
	maxPeak := float32(1.0)
	for y := 0; y < frame.Height; y += step {
		row := y * frame.Width * 4
		for x := 0; x < frame.Width; x += step {
			off := row + x*4
			m := max(halfToFloatLUT[src[off]], halfToFloatLUT[src[off+1]], halfToFloatLUT[src[off+2]]) * invSDR
			maxPeak = max(maxPeak, m)
		}
	}
	return min(float32(25.0), maxPeak)
}

// ToneMapHDRToSDRWithPeakInto converts frame into dst using either fixedPeak (>0)
// or automatic per-frame peak detection (fixedPeak <= 0).
func ToneMapHDRToSDRWithPeakInto(frame *HDRFrame, dst *image.RGBA, fixedPeak float32) *image.RGBA {
	if frame == nil || frame.Width <= 0 || frame.Height <= 0 || len(frame.Float16) < frame.Width*frame.Height*4 {
		return nil
	}
	initHDRLUTs()

	invSDR := float32(80.0) / effectiveSDRWhiteNits(frame.SDRWhiteNits)
	maxPeak := fixedPeak
	if maxPeak <= 0 || math.IsNaN(float64(maxPeak)) || math.IsInf(float64(maxPeak), 0) {
		maxPeak = DetectHDRPeak(frame)
	} else {
		maxPeak = min(float32(25.0), max(float32(1.0), maxPeak))
	}

	const pureSDRThreshold float32 = 1.005
	useShoulder := maxPeak > pureSDRThreshold
	var knee, headroom, shoulderK float32
	if useShoulder {
		blend := min(float32(1.0), (maxPeak-pureSDRThreshold)/(2.0-pureSDRThreshold))
		knee = 1.0 - 0.22*blend
		headroom = 1.0 - knee
		if excess := maxPeak - knee; excess <= headroom {
			useShoulder = false
		} else {
			shoulderK = 1.0 - headroom/excess
		}
	}

	w, h := frame.Width, frame.Height
	dst = reusePackedRGBA(dst, w, h)
	src, pix := frame.Float16, dst.Pix
	const lutScale = float32(len(linearToSRGB8LUT) - 1)

	parallelRows(w*h, h, func(yStart, yEnd int) {
		rowStride := w * 4
		for y := yStart; y < yEnd; y++ {
			rowOff := y * rowStride
			srcRow := src[rowOff : rowOff+rowStride : rowOff+rowStride]
			pixRow := pix[rowOff : rowOff+rowStride : rowOff+rowStride]
			for off := 0; off < rowStride; off += 4 {
				r := halfToFloatLUT[srcRow[off+0]] * invSDR
				g := halfToFloatLUT[srcRow[off+1]] * invSDR
				b := halfToFloatLUT[srcRow[off+2]] * invSDR

				// Soft-desaturate wide-gamut negative BT.709 components while preserving luminance.
				if minC := min(r, g, b); minC < 0 {
					luma := 0.2126*r + 0.7152*g + 0.0722*b
					if luma <= 0 {
						r, g, b = 0, 0, 0
					} else if denom := luma - minC; denom > 1e-6 {
						t := luma / denom
						r = max(float32(0), luma+(r-luma)*t)
						g = max(float32(0), luma+(g-luma)*t)
						b = max(float32(0), luma+(b-luma)*t)
					} else {
						r, g, b = max(float32(0), r), max(float32(0), g), max(float32(0), b)
					}
				}

				if useShoulder {
					if m := max(r, g, b); m > knee {
						mapped := float32(1.0)
						if m < maxPeak {
							t := m - knee
							mapped = knee + headroom*t/(headroom+t*shoulderK)
						}
						scale := mapped / m
						r, g, b = r*scale, g*scale, b*scale
					}
				}

				pixRow[off+0] = linearToSRGB8LUT[int(min(float32(1), max(float32(0), r))*lutScale+0.5)]
				pixRow[off+1] = linearToSRGB8LUT[int(min(float32(1), max(float32(0), g))*lutScale+0.5)]
				pixRow[off+2] = linearToSRGB8LUT[int(min(float32(1), max(float32(0), b))*lutScale+0.5)]
				pixRow[off+3] = 255
			}
		}
	})
	return dst
}

func parallelRows(totalPix, height int, fn func(yStart, yEnd int)) {
	workers := 1
	if totalPix >= 256*256 && height >= 16 {
		workers = max(1, min(8, min(runtime.GOMAXPROCS(0), height)))
	}
	if workers <= 1 {
		fn(0, height)
		return
	}
	var wg sync.WaitGroup
	wg.Add(workers)
	for wi := range workers {
		y0, y1 := wi*height/workers, (wi+1)*height/workers
		go func(a, b int) {
			defer wg.Done()
			fn(a, b)
		}(y0, y1)
	}
	wg.Wait()
}

// SMPTE ST.2084 (PQ) OETF constants.
const (
	pqM1 = 2610.0 / 16384.0
	pqM2 = 2523.0 / 4096.0 * 128.0
	pqC1 = 3424.0 / 4096.0
	pqC2 = 2413.0 / 4096.0 * 32.0
	pqC3 = 2392.0 / 4096.0 * 32.0
)

func linearNitsToPQ16(nits float64) uint16 {
	if nits <= 0 || math.IsNaN(nits) {
		return 0
	}
	l := nits / 10000.0
	if l >= 1.0 {
		return 65535
	}
	lp := math.Pow(l, pqM1)
	v := math.Pow((pqC1+pqC2*lp)/(1.0+pqC3*lp), pqM2)
	return uint16(min(65535, max(0, int(math.Round(v*65535.0)))))
}

// EncodeHDRPNG encodes an HDRFrame as a lossless 16-bit HDR PNG with a BT.2020 + PQ cICP chunk.
func EncodeHDRPNG(frame *HDRFrame, crop image.Rectangle) ([]byte, error) {
	if frame == nil || frame.Width <= 0 || frame.Height <= 0 || len(frame.Float16) < frame.Width*frame.Height*4 {
		return nil, fmt.Errorf("winapi: invalid HDR frame")
	}
	initHDRLUTs()
	crop = clampCropRect(image.Rect(0, 0, frame.Width, frame.Height), crop)
	w, h := crop.Dx(), crop.Dy()
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("winapi: empty HDR crop rect %v", crop)
	}

	rowBytes := 1 + w*6
	filtered := make([]byte, h*rowBytes)
	src, srcStride := frame.Float16, frame.Width*4

	parallelRows(w*h, h, func(yStart, yEnd int) {
		for y := yStart; y < yEnd; y++ {
			srcOff0 := (crop.Min.Y+y)*srcStride + crop.Min.X*4
			srcRow := src[srcOff0 : srcOff0+w*4 : srcOff0+w*4]
			dstRow := filtered[y*rowBytes : (y+1)*rowBytes : (y+1)*rowBytes]
			dstRow[0] = 1 // PNG Sub filter (bpp = 6)
			var prev [6]byte
			for x := range w {
				so := x * 4
				r709 := float64(halfToFloatLUT[srcRow[so+0]])
				g709 := float64(halfToFloatLUT[srcRow[so+1]])
				b709 := float64(halfToFloatLUT[srcRow[so+2]])

				// ITU-R BT.709 linear -> BT.2020 linear (D65), scaled by 80 nits.
				rq := linearNitsToPQ16((0.6274039*r709 + 0.3292830*g709 + 0.0433131*b709) * 80.0)
				gq := linearNitsToPQ16((0.0690973*r709 + 0.9195404*g709 + 0.0113623*b709) * 80.0)
				bq := linearNitsToPQ16((0.0163914*r709 + 0.0880133*g709 + 0.8955953*b709) * 80.0)

				cur := [6]byte{byte(rq >> 8), byte(rq), byte(gq >> 8), byte(gq), byte(bq >> 8), byte(bq)}
				do := 1 + x*6
				for k := range 6 {
					dstRow[do+k] = cur[k] - prev[k]
				}
				prev = cur
			}
		}
	})

	var idat bytes.Buffer
	idat.Grow(len(filtered) / 3)
	zw, err := zlib.NewWriterLevel(&idat, zlib.BestSpeed)
	if err != nil {
		return nil, err
	}
	if _, err := zw.Write(filtered); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}

	idatBytes := idat.Bytes()
	var out bytes.Buffer
	out.Grow(8 + 25 + 16 + 12 + len(idatBytes) + 12)
	out.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'})

	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], uint32(w))
	binary.BigEndian.PutUint32(ihdr[4:8], uint32(h))
	ihdr[8], ihdr[9] = 16, 2 // 16-bit Truecolor RGB
	writePNGChunk(&out, "IHDR", ihdr[:])
	writePNGChunk(&out, "cICP", []byte{9, 16, 0, 1}) // BT.2020 + PQ ST.2084 + Full range
	writePNGChunk(&out, "IDAT", idatBytes)
	writePNGChunk(&out, "IEND", nil)
	return out.Bytes(), nil
}

func writePNGChunk(buf *bytes.Buffer, typ string, data []byte) {
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(data)))
	buf.Write(lenBuf[:])
	crc := crc32.NewIEEE()
	_, _ = crc.Write([]byte(typ))
	_, _ = crc.Write(data)
	buf.WriteString(typ)
	buf.Write(data)
	binary.BigEndian.PutUint32(lenBuf[:], crc.Sum32())
	buf.Write(lenBuf[:])
}
