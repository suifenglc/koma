//go:build windows

package winapi

import (
	"errors"
	"fmt"
	"image"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	errHDRNoFrameYet = errors.New("winapi: HDR initial frame not ready yet")

	dxgiDLL  = windows.NewLazySystemDLL("dxgi.dll")
	d3d11DLL = windows.NewLazySystemDLL("d3d11.dll")

	procGetDisplayConfigBufferSizes = user32.NewProc("GetDisplayConfigBufferSizes")
	procQueryDisplayConfig          = user32.NewProc("QueryDisplayConfig")
	procDisplayConfigGetDeviceInfo  = user32.NewProc("DisplayConfigGetDeviceInfo")
	procSetThreadDpiAwarenessCtx    = user32.NewProc("SetThreadDpiAwarenessContext")
	procCreateDXGIFactory1          = dxgiDLL.NewProc("CreateDXGIFactory1")
	procD3D11CreateDevice           = d3d11DLL.NewProc("D3D11CreateDevice")
)

const (
	qdcOnlyActivePaths               = 0x00000002
	dcDeviceInfoGetSourceName        = 1
	dcDeviceInfoGetAdvancedColorInfo = 9
	dcDeviceInfoGetSDRWhiteLevel     = 11
	dcDeviceInfoGetAdvancedColor2    = 15
	dcAdvancedColorModeHDR           = 2

	d3dDriverTypeUnknown  = 0
	d3d11CreateDeviceBGRA = 0x20
	d3d11SDKVersion       = 7
	d3d11UsageStaging     = 3
	d3d11CPUAccessRead    = 0x20000
	d3d11MapRead          = 1

	dxgiFormatR16G16B16A16Float = 10
	dxgiFormatB8G8R8A8Unorm     = 87

	dxgiErrorNotFound    = 0x887A0002
	dxgiErrorAccessLost  = 0x887A0026
	dxgiErrorWaitTimeout = 0x887A0027

	vtFactoryEnumAdapters1  = 12
	vtAdapterEnumOutputs    = 7
	vtOutputGetDesc         = 7
	vtOutput5DuplicateOut1  = 26
	vtDuplAcquireNextFrame  = 8
	vtDuplReleaseFrame      = 14
	vtDeviceCreateTexture2D = 5
	vtTex2DGetDesc          = 10
	vtCtxMap                = 14
	vtCtxUnmap              = 15
	vtCtxCopyResource       = 47

	// ((DPI_AWARENESS_CONTEXT)-4)
	dpiAwarenessContextPerMonitorAwareV2 = ^uintptr(3)
)

var (
	iidIDXGIFactory1   = windows.GUID{Data1: 0x770AAE78, Data2: 0xF26F, Data3: 0x4DBA, Data4: [8]byte{0xA8, 0x29, 0x25, 0x3C, 0x83, 0xD1, 0xB3, 0x87}}
	iidIDXGIOutput5    = windows.GUID{Data1: 0x80A07424, Data2: 0xAB52, Data3: 0x42EB, Data4: [8]byte{0x83, 0x3C, 0x0C, 0x42, 0xFD, 0x28, 0x2D, 0x98}}
	iidID3D11Texture2D = windows.GUID{Data1: 0x6F15AAF2, Data2: 0xD208, Data3: 0x4E89, Data4: [8]byte{0x9A, 0xB4, 0x48, 0x95, 0x35, 0xD3, 0x4F, 0x9C}}
)

type luid struct {
	LowPart  uint32
	HighPart int32
}

type dcRational struct{ Numerator, Denominator uint32 }

type dcPathSourceInfo struct {
	AdapterID   luid
	ID          uint32
	ModeInfoIdx uint32
	StatusFlags uint32
}

type dcPathTargetInfo struct {
	AdapterID        luid
	ID               uint32
	ModeInfoIdx      uint32
	OutputTechnology uint32
	Rotation         uint32
	Scaling          uint32
	RefreshRate      dcRational
	ScanLineOrdering uint32
	TargetAvailable  int32
	StatusFlags      uint32
}

type dcPathInfo struct {
	SourceInfo dcPathSourceInfo
	TargetInfo dcPathTargetInfo
	Flags      uint32
}

type dcModeInfo struct {
	InfoType  uint32
	ID        uint32
	AdapterID luid
	Union     [48]byte
}

type dcDeviceInfoHeader struct {
	Type      int32
	Size      uint32
	AdapterID luid
	ID        uint32
}

type dcSourceDeviceName struct {
	Header            dcDeviceInfoHeader
	ViewGdiDeviceName [32]uint16
}

type dcGetAdvancedColorInfo struct {
	Header              dcDeviceInfoHeader
	Value               uint32
	ColorEncoding       uint32
	BitsPerColorChannel uint32
}

type dcGetAdvancedColorInfo2 struct {
	Header              dcDeviceInfoHeader
	Value               uint32
	ColorEncoding       uint32
	BitsPerColorChannel uint32
	ActiveColorMode     uint32
}

type dcSDRWhiteLevel struct {
	Header        dcDeviceInfoHeader
	SDRWhiteLevel uint32
}

type monitorHDRInfo struct {
	HDREnabled   bool
	SDRWhiteNits float32
}

func queryDisplayConfigInfo[T any](infoType int32, adapter luid, id uint32) (T, bool) {
	var v T
	hdr := (*dcDeviceInfoHeader)(unsafe.Pointer(&v))
	*hdr = dcDeviceInfoHeader{Type: infoType, Size: uint32(unsafe.Sizeof(v)), AdapterID: adapter, ID: id}
	r, _, _ := procDisplayConfigGetDeviceInfo.Call(uintptr(unsafe.Pointer(&v)))
	return v, r == 0
}

// queryMonitorsHDRInfo queries Windows DisplayConfig for every active display path.
func queryMonitorsHDRInfo() map[string]monitorHDRInfo {
	var numPaths, numModes uint32
	if r, _, _ := procGetDisplayConfigBufferSizes.Call(qdcOnlyActivePaths, uintptr(unsafe.Pointer(&numPaths)), uintptr(unsafe.Pointer(&numModes))); r != 0 || numPaths == 0 {
		return nil
	}
	paths := make([]dcPathInfo, numPaths)
	modes := make([]dcModeInfo, max(numModes, 1))
	if r, _, _ := procQueryDisplayConfig.Call(qdcOnlyActivePaths,
		uintptr(unsafe.Pointer(&numPaths)), uintptr(unsafe.Pointer(&paths[0])),
		uintptr(unsafe.Pointer(&numModes)), uintptr(unsafe.Pointer(&modes[0])), 0); r != 0 {
		return nil
	}

	out := make(map[string]monitorHDRInfo, numPaths)
	for _, p := range paths[:numPaths] {
		srcName, ok := queryDisplayConfigInfo[dcSourceDeviceName](dcDeviceInfoGetSourceName, p.SourceInfo.AdapterID, p.SourceInfo.ID)
		if !ok {
			continue
		}
		devName := strings.ToUpper(windows.UTF16ToString(srcName.ViewGdiDeviceName[:]))
		if devName == "" {
			continue
		}

		hdrOn := false
		// Prefer Win11 24H2+ GET_ADVANCED_COLOR_INFO_2 so WCG (ACM) is never misclassified as HDR.
		if adv2, ok := queryDisplayConfigInfo[dcGetAdvancedColorInfo2](dcDeviceInfoGetAdvancedColor2, p.TargetInfo.AdapterID, p.TargetInfo.ID); ok {
			hdrOn = adv2.ActiveColorMode == dcAdvancedColorModeHDR
		} else if adv, ok := queryDisplayConfigInfo[dcGetAdvancedColorInfo](dcDeviceInfoGetAdvancedColorInfo, p.TargetInfo.AdapterID, p.TargetInfo.ID); ok {
			hdrOn = (adv.Value & 0x2) != 0
		}

		sdrNits := float32(80.0)
		if sdr, ok := queryDisplayConfigInfo[dcSDRWhiteLevel](dcDeviceInfoGetSDRWhiteLevel, p.TargetInfo.AdapterID, p.TargetInfo.ID); ok && sdr.SDRWhiteLevel > 0 {
			sdrNits = effectiveSDRWhiteNits(float32(sdr.SDRWhiteLevel) / 1000.0 * 80.0)
		}
		out[devName] = monitorHDRInfo{HDREnabled: hdrOn, SDRWhiteNits: sdrNits}
	}
	return out
}

type dxgiOutputDesc struct {
	DeviceName         [32]uint16
	DesktopCoordinates winRect
	AttachedToDesktop  int32
	Rotation           uint32
	Monitor            uintptr
}

type dxgiOutDuplPointerPos struct{ X, Y, Visible int32 }

type dxgiOutDuplFrameInfo struct {
	LastPresentTime           int64
	LastMouseUpdateTime       int64
	AccumulatedFrames         uint32
	RectsCoalesced            int32
	ProtectedContentMaskedOut int32
	PointerPosition           dxgiOutDuplPointerPos
	TotalMetadataBufferSize   uint32
	PointerShapeBufferSize    uint32
}

type d3d11Texture2DDesc struct {
	Width, Height, MipLevels, ArraySize, Format uint32
	SampleCount, SampleQuality                  uint32
	Usage, BindFlags, CPUAccessFlags, MiscFlags uint32
}

type d3d11MappedSubresource struct {
	Data       uintptr
	RowPitch   uint32
	DepthPitch uint32
}

func createOutputDuplication(out5, device *comObj, formats []uint32) (*comObj, uint32) {
	return out5.getObj(vtOutput5DuplicateOut1, uintptr(unsafe.Pointer(device)), 0, uintptr(len(formats)), uintptr(unsafe.Pointer(&formats[0])))
}

// openDXGIDuplication locates the DXGI adapter/output owning mon, creates a D3D11 device on it,
// and attaches an IDXGIOutputDuplication with the requested formats.
// Caller must lock the OS thread with Per-Monitor DPI v2 awareness before calling.
func openDXGIDuplication(mon Monitor, formats []uint32) (device, ctx, out5, dupl *comObj, err error) {
	if mon.Handle == 0 && mon.DeviceName == "" {
		return nil, nil, nil, nil, fmt.Errorf("winapi: missing monitor handle/device name for DXGI capture")
	}
	if len(formats) == 0 {
		return nil, nil, nil, nil, fmt.Errorf("winapi: no DXGI formats requested")
	}

	var factory *comObj
	if hr, _, _ := procCreateDXGIFactory1.Call(uintptr(unsafe.Pointer(&iidIDXGIFactory1)), uintptr(unsafe.Pointer(&factory))); int32(uint32(hr)) < 0 || factory == nil {
		return nil, nil, nil, nil, fmt.Errorf("winapi: CreateDXGIFactory1 failed: 0x%08X", uint32(hr))
	}
	defer factory.release()

	targetDev := strings.ToUpper(mon.DeviceName)
	var matchedAdapter, matchedOutput *comObj
	for ai := uintptr(0); matchedOutput == nil; ai++ {
		adapter, hr := factory.getObj(vtFactoryEnumAdapters1, ai)
		if hr == dxgiErrorNotFound || int32(hr) < 0 || adapter == nil {
			break
		}
		for oi := uintptr(0); ; oi++ {
			output, ro := adapter.getObj(vtAdapterEnumOutputs, oi)
			if ro == dxgiErrorNotFound || int32(ro) < 0 || output == nil {
				break
			}
			var desc dxgiOutputDesc
			if int32(output.call(vtOutputGetDesc, uintptr(unsafe.Pointer(&desc)))) >= 0 {
				devName := strings.ToUpper(windows.UTF16ToString(desc.DeviceName[:]))
				if (mon.Handle != 0 && desc.Monitor == mon.Handle) || (targetDev != "" && devName == targetDev) {
					matchedAdapter, matchedOutput = adapter, output
					break
				}
			}
			output.release()
		}
		if matchedOutput == nil {
			adapter.release()
		}
	}
	if matchedAdapter == nil || matchedOutput == nil {
		return nil, nil, nil, nil, fmt.Errorf("winapi: DXGI output not found for monitor %q", mon.DeviceName)
	}
	defer matchedAdapter.release()
	defer matchedOutput.release()

	out5, qhr := matchedOutput.queryInterface(&iidIDXGIOutput5)
	if int32(qhr) < 0 || out5 == nil {
		return nil, nil, nil, nil, fmt.Errorf("winapi: QueryInterface(IDXGIOutput5) failed: 0x%08X", qhr)
	}

	if hr, _, _ := procD3D11CreateDevice.Call(
		uintptr(unsafe.Pointer(matchedAdapter)), d3dDriverTypeUnknown, 0, d3d11CreateDeviceBGRA,
		0, 0, d3d11SDKVersion, uintptr(unsafe.Pointer(&device)), 0, uintptr(unsafe.Pointer(&ctx)),
	); int32(uint32(hr)) < 0 || device == nil || ctx == nil {
		ctx.release()
		device.release()
		out5.release()
		return nil, nil, nil, nil, fmt.Errorf("winapi: D3D11CreateDevice failed: 0x%08X", uint32(hr))
	}

	dupl, rd := createOutputDuplication(out5, device, formats)
	if int32(rd) < 0 || dupl == nil {
		ctx.release()
		device.release()
		out5.release()
		return nil, nil, nil, nil, fmt.Errorf("winapi: DuplicateOutput1 failed: 0x%08X", rd)
	}
	return device, ctx, out5, dupl, nil
}

func withPerMonitorDPIv2(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if procSetThreadDpiAwarenessCtx.Find() == nil {
		if prev, _, _ := procSetThreadDpiAwarenessCtx.Call(dpiAwarenessContextPerMonitorAwareV2); prev != 0 {
			defer procSetThreadDpiAwarenessCtx.Call(prev)
		}
	}
	fn()
}

func copyResourceToStaging(device, ctx, res *comObj, staging **comObj, desc *d3d11Texture2DDesc) error {
	srcTex, thr := res.queryInterface(&iidID3D11Texture2D)
	if int32(thr) < 0 || srcTex == nil {
		return fmt.Errorf("winapi: QueryInterface(ID3D11Texture2D) failed: 0x%08X", thr)
	}
	defer srcTex.release()

	var curDesc d3d11Texture2DDesc
	srcTex.call(vtTex2DGetDesc, uintptr(unsafe.Pointer(&curDesc)))
	if curDesc.Width == 0 || curDesc.Height == 0 {
		return fmt.Errorf("winapi: empty DXGI desktop surface (%dx%d)", curDesc.Width, curDesc.Height)
	}
	if *staging == nil || curDesc.Width != desc.Width || curDesc.Height != desc.Height || curDesc.Format != desc.Format {
		(*staging).release()
		*staging = nil
		stDesc := d3d11Texture2DDesc{
			Width: curDesc.Width, Height: curDesc.Height, MipLevels: 1, ArraySize: 1,
			Format: curDesc.Format, SampleCount: 1, Usage: d3d11UsageStaging, CPUAccessFlags: d3d11CPUAccessRead,
		}
		st, rc := device.getObj(vtDeviceCreateTexture2D, uintptr(unsafe.Pointer(&stDesc)), 0)
		if int32(rc) < 0 || st == nil {
			return fmt.Errorf("winapi: CreateTexture2D(staging) failed: 0x%08X", rc)
		}
		*staging, *desc = st, curDesc
	}
	ctx.call(vtCtxCopyResource, uintptr(unsafe.Pointer(*staging)), uintptr(unsafe.Pointer(srcTex)))
	return nil
}

func mappedFloat16HasNonBlack(basePtr unsafe.Pointer, w, h int, rowPitch uint32, sdrWhiteNits float32) bool {
	initHDRLUTs()
	thresh := hdrBlackThreshold(sdrWhiteNits)
	rowElems := w * 4
	isLit := func(row []uint16, off int) bool {
		return halfToFloatLUT[row[off]] > thresh || halfToFloatLUT[row[off+1]] > thresh || halfToFloatLUT[row[off+2]] > thresh
	}
	rowSlice := func(y int) []uint16 {
		return unsafe.Slice((*uint16)(unsafe.Add(basePtr, uintptr(y)*uintptr(rowPitch))), rowElems)
	}
	return hasNonBlackPixels(w, h,
		func(x, y int) bool { return isLit(rowSlice(y), x*4) },
		func(y int) bool {
			row := rowSlice(y)
			for off := 0; off < rowElems; off += 4 {
				if isLit(row, off) {
					return true
				}
			}
			return false
		},
	)
}

func mappedBGRAHasNonBlack(basePtr unsafe.Pointer, w, h int, rowPitch uint32) bool {
	rowBytes := w * 4
	rowSlice := func(y int) []byte {
		return unsafe.Slice((*byte)(unsafe.Add(basePtr, uintptr(y)*uintptr(rowPitch))), rowBytes)
	}
	return hasNonBlackPixels(w, h,
		func(x, y int) bool {
			row := rowSlice(y)
			o := x * 4
			return row[o]|row[o+1]|row[o+2] != 0
		},
		func(y int) bool {
			row := rowSlice(y)
			for off := 0; off < rowBytes; off += 4 {
				if row[off]|row[off+1]|row[off+2] != 0 {
					return true
				}
			}
			return false
		},
	)
}

func extractMappedDXGIFrame(basePtr unsafe.Pointer, desc d3d11Texture2DDesc, rowPitch uint32, sdrWhiteNits float32) (*HDRFrame, *image.RGBA, error) {
	w, h := int(desc.Width), int(desc.Height)
	switch desc.Format {
	case dxgiFormatR16G16B16A16Float:
		rowElems := w * 4
		if rowPitch < uint32(rowElems*2) || rowPitch%2 != 0 {
			return nil, nil, fmt.Errorf("winapi: unexpected RowPitch %d < %d", rowPitch, rowElems*2)
		}
		out := make([]uint16, w*h*4)
		for y := range h {
			srcRow := unsafe.Slice((*uint16)(unsafe.Add(basePtr, uintptr(y)*uintptr(rowPitch))), rowElems)
			copy(out[y*rowElems:(y+1)*rowElems], srcRow)
		}
		return &HDRFrame{Width: w, Height: h, SDRWhiteNits: effectiveSDRWhiteNits(sdrWhiteNits), Float16: out}, nil, nil

	case dxgiFormatB8G8R8A8Unorm:
		rowBytes := w * 4
		if rowPitch < uint32(rowBytes) {
			return nil, nil, fmt.Errorf("winapi: unexpected BGRA RowPitch %d < %d", rowPitch, rowBytes)
		}
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := range h {
			srcRow := unsafe.Slice((*byte)(unsafe.Add(basePtr, uintptr(y)*uintptr(rowPitch))), rowBytes)
			copyBGRAToRGBA(dst.Pix[y*dst.Stride:y*dst.Stride+rowBytes], srcRow)
		}
		return nil, dst, nil
	default:
		return nil, nil, nil
	}
}

func captureMonitorHDRDXGI(mon Monitor) (*HDRFrame, error) {
	hdr, _, _, err := captureMonitorDXGIEx(mon, []uint32{dxgiFormatR16G16B16A16Float, dxgiFormatB8G8R8A8Unorm})
	return hdr, err
}

func captureMonitorSDRDXGI(mon Monitor) (*image.RGBA, error) {
	_, sdr, _, err := captureMonitorDXGIEx(mon, []uint32{dxgiFormatB8G8R8A8Unorm})
	return sdr, err
}

func captureMonitorDXGI(mon Monitor, formats []uint32) (*HDRFrame, uint32, error) {
	hdr, _, gotFmt, err := captureMonitorDXGIEx(mon, formats)
	return hdr, gotFmt, err
}

func captureMonitorDXGIEx(mon Monitor, formats []uint32) (hdrOut *HDRFrame, sdrOut *image.RGBA, gotFmt uint32, err error) {
	withPerMonitorDPIv2(func() {
		device, ctx, out5, dupl, openErr := openDXGIDuplication(mon, formats)
		if openErr != nil {
			err = openErr
			return
		}
		defer device.release()
		defer ctx.release()
		defer out5.release()
		var stagingTex *comObj
		var desc d3d11Texture2DDesc
		defer func() {
			stagingTex.release()
			dupl.release()
		}()

		recreateDupl := func() bool {
			dupl.release()
			stagingTex.release()
			dupl, stagingTex = nil, nil
			time.Sleep(25 * time.Millisecond)
			next, rNext := createOutputDuplication(out5, device, formats)
			if int32(rNext) < 0 || next == nil {
				return false
			}
			dupl = next
			return true
		}

		deadline := time.Now().Add(480 * time.Millisecond)
		duplRecreates, blackPresented := 0, 0
		sawAnyFrame, hasFallback := false, false
		var fallbackHDR *HDRFrame
		var fallbackSDR *image.RGBA
		var fallbackFmt uint32

		retFallbackOr := func(f uint32, e error) {
			if hasFallback {
				hdrOut, sdrOut, gotFmt, err = fallbackHDR, fallbackSDR, fallbackFmt, nil
			} else {
				hdrOut, sdrOut, gotFmt, err = nil, nil, f, e
			}
		}

		for attempt := range 16 {
			rem := time.Until(deadline)
			if attempt > 0 && rem <= 0 {
				break
			}
			timeoutMs := uintptr(min(int64(80), max(int64(16), rem.Milliseconds())))
			if hasFallback {
				timeoutMs = 25
			} else if attempt == 0 {
				timeoutMs = 120
			}

			var frameInfo dxgiOutDuplFrameInfo
			res, raCode := dupl.getObj(vtDuplAcquireNextFrame, timeoutMs, uintptr(unsafe.Pointer(&frameInfo)))
			if raCode == dxgiErrorWaitTimeout {
				if hasFallback {
					retFallbackOr(0, nil)
					return
				}
				continue
			}
			if raCode == dxgiErrorAccessLost && duplRecreates < 2 && time.Now().Before(deadline) && recreateDupl() {
				duplRecreates++
				blackPresented = 0
				continue
			}
			if int32(raCode) < 0 || res == nil {
				retFallbackOr(0, fmt.Errorf("winapi: AcquireNextFrame failed: 0x%08X", raCode))
				return
			}

			copyErr := copyResourceToStaging(device, ctx, res, &stagingTex, &desc)
			res.release()
			dupl.call(vtDuplReleaseFrame)
			if copyErr != nil {
				retFallbackOr(desc.Format, copyErr)
				return
			}
			sawAnyFrame = true

			var mapped d3d11MappedSubresource
			if rm := ctx.call(vtCtxMap, uintptr(unsafe.Pointer(stagingTex)), 0, d3d11MapRead, 0, uintptr(unsafe.Pointer(&mapped))); int32(rm) < 0 || mapped.Data == 0 {
				retFallbackOr(desc.Format, fmt.Errorf("winapi: ID3D11DeviceContext::Map failed: 0x%08X", rm))
				return
			}

			basePtr := *(*unsafe.Pointer)(unsafe.Pointer(&mapped.Data))
			w, h := int(desc.Width), int(desc.Height)
			nonBlack := false
			switch desc.Format {
			case dxgiFormatR16G16B16A16Float:
				if mapped.RowPitch >= uint32(w*8) && mapped.RowPitch%2 == 0 {
					nonBlack = mappedFloat16HasNonBlack(basePtr, w, h, mapped.RowPitch, mon.SDRWhiteNits)
				}
			case dxgiFormatB8G8R8A8Unorm:
				if mapped.RowPitch >= uint32(w*4) {
					nonBlack = mappedBGRAHasNonBlack(basePtr, w, h, mapped.RowPitch)
				}
			default:
				ctx.call(vtCtxUnmap, uintptr(unsafe.Pointer(stagingTex)), 0)
				gotFmt = desc.Format
				return
			}

			isPresented := frameInfo.LastPresentTime != 0 || frameInfo.AccumulatedFrames > 0
			if nonBlack {
				hOut, sOut, extErr := extractMappedDXGIFrame(basePtr, desc, mapped.RowPitch, mon.SDRWhiteNits)
				ctx.call(vtCtxUnmap, uintptr(unsafe.Pointer(stagingTex)), 0)
				if extErr != nil || isPresented || attempt >= 1 {
					hdrOut, sdrOut, gotFmt, err = hOut, sOut, desc.Format, extErr
					return
				}
				fallbackHDR, fallbackSDR, fallbackFmt, hasFallback = hOut, sOut, desc.Format, true
				continue
			}

			ctx.call(vtCtxUnmap, uintptr(unsafe.Pointer(stagingTex)), 0)
			if hasFallback {
				retFallbackOr(0, nil)
				return
			}
			if isPresented {
				blackPresented++
				if blackPresented >= 2 && frameInfo.ProtectedContentMaskedOut == 0 && duplRecreates < 1 && time.Now().Before(deadline) && recreateDupl() {
					duplRecreates++
					blackPresented = 0
					continue
				}
			}
			time.Sleep(12 * time.Millisecond)
		}

		if hasFallback {
			retFallbackOr(0, nil)
		} else if sawAnyFrame {
			gotFmt, err = desc.Format, errDXGIAllBlack
		} else {
			err = fmt.Errorf("winapi: AcquireNextFrame timed out")
		}
	})
	return hdrOut, sdrOut, gotFmt, err
}

// dxgiHDRGrabber holds a persistent DXGI Desktop Duplication session for live HDR scrolling capture.
type dxgiHDRGrabber struct {
	mu          sync.Mutex
	mon         Monitor
	relRect     image.Rectangle
	device      *comObj
	ctx         *comObj
	dupl        *comObj
	stagingTex  *comObj
	texDesc     d3d11Texture2DDesc
	cropFloat16 []uint16
	lastPix     []byte
	sessionPeak float32
	haveFrame   bool
	closed      bool
}

func (g *dxgiHDRGrabber) ResetPeak() {
	g.mu.Lock()
	g.sessionPeak = 0
	g.mu.Unlock()
}

func newDXGIHDRGrabber(mon Monitor, physRect image.Rectangle) (*dxgiHDRGrabber, error) {
	inter := physRect.Canon().Intersect(mon.Bounds)
	if inter != physRect.Canon() || inter.Empty() {
		return nil, fmt.Errorf("winapi: grabber rect %v not contained in HDR monitor %v", physRect, mon.Bounds)
	}
	relRect := inter.Sub(mon.Bounds.Min)

	var device, ctx, dupl *comObj
	var err error
	withPerMonitorDPIv2(func() {
		var out5 *comObj
		device, ctx, out5, dupl, err = openDXGIDuplication(mon, []uint32{dxgiFormatR16G16B16A16Float, dxgiFormatB8G8R8A8Unorm})
		out5.release()
	})
	if err != nil {
		return nil, err
	}

	w, h := relRect.Dx(), relRect.Dy()
	mon.SDRWhiteNits = effectiveSDRWhiteNits(mon.SDRWhiteNits)
	return &dxgiHDRGrabber{
		mon: mon, relRect: relRect, device: device, ctx: ctx, dupl: dupl,
		cropFloat16: make([]uint16, w*h*4),
		lastPix:     make([]byte, w*h*4),
	}, nil
}

func (g *dxgiHDRGrabber) GrabInto(dst *image.RGBA) (*image.RGBA, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed || g.dupl == nil {
		return nil, fmt.Errorf("winapi: dxgiHDRGrabber is closed")
	}

	w, h := g.relRect.Dx(), g.relRect.Dy()
	dst = reusePackedRGBA(dst, w, h)

	maxAttempts, timeoutMs := 1, uintptr(0)
	if !g.haveFrame {
		maxAttempts, timeoutMs = 3, 100
	}
	gotNew, gotPresented := false, false
	for range maxAttempts {
		var frameInfo dxgiOutDuplFrameInfo
		res, ra := g.dupl.getObj(vtDuplAcquireNextFrame, timeoutMs, uintptr(unsafe.Pointer(&frameInfo)))
		if ra == dxgiErrorWaitTimeout {
			if g.haveFrame {
				copy(dst.Pix, g.lastPix)
				return dst, nil
			}
			if gotNew {
				break
			}
			timeoutMs = 40
			continue
		}
		if int32(ra) < 0 || res == nil {
			if gotNew {
				break
			}
			return nil, fmt.Errorf("winapi: AcquireNextFrame failed: 0x%08X", ra)
		}
		copyErr := copyResourceToStaging(g.device, g.ctx, res, &g.stagingTex, &g.texDesc)
		res.release()
		g.dupl.call(vtDuplReleaseFrame)
		if copyErr != nil {
			return nil, copyErr
		}
		gotNew = true
		if frameInfo.LastPresentTime != 0 || frameInfo.AccumulatedFrames > 0 {
			gotPresented = true
			break
		}
		if g.haveFrame {
			break
		}
		timeoutMs = 40
	}

	if !gotNew {
		if g.haveFrame {
			copy(dst.Pix, g.lastPix)
			return dst, nil
		}
		return nil, errHDRNoFrameYet
	}

	var mapped d3d11MappedSubresource
	if rm := g.ctx.call(vtCtxMap, uintptr(unsafe.Pointer(g.stagingTex)), 0, d3d11MapRead, 0, uintptr(unsafe.Pointer(&mapped))); int32(rm) < 0 || mapped.Data == 0 {
		return nil, fmt.Errorf("winapi: ID3D11DeviceContext::Map failed: 0x%08X", rm)
	}
	defer g.ctx.call(vtCtxUnmap, uintptr(unsafe.Pointer(g.stagingTex)), 0)

	texW, texH := int(g.texDesc.Width), int(g.texDesc.Height)
	if g.relRect.Max.X > texW || g.relRect.Max.Y > texH {
		return nil, fmt.Errorf("winapi: HDR subrect %v exceeds surface %dx%d", g.relRect, texW, texH)
	}
	basePtr := *(*unsafe.Pointer)(unsafe.Pointer(&mapped.Data))

	switch g.texDesc.Format {
	case dxgiFormatR16G16B16A16Float:
		if minPitch := uint32(g.relRect.Max.X) * 8; mapped.RowPitch < minPitch || mapped.RowPitch%2 != 0 {
			return nil, fmt.Errorf("winapi: unexpected HDR RowPitch %d < %d", mapped.RowPitch, minPitch)
		}
		rowElems, minXBytes := w*4, uintptr(g.relRect.Min.X)*8
		for y := range h {
			srcRow := unsafe.Slice((*uint16)(unsafe.Add(basePtr, uintptr(g.relRect.Min.Y+y)*uintptr(mapped.RowPitch)+minXBytes)), rowElems)
			copy(g.cropFloat16[y*rowElems:(y+1)*rowElems], srcRow)
		}
		frame := &HDRFrame{Width: w, Height: h, SDRWhiteNits: g.mon.SDRWhiteNits, Float16: g.cropFloat16}
		if !g.haveFrame && !gotPresented && IsHDRFrameAllBlack(frame) {
			return nil, errHDRNoFrameYet
		}
		if g.sessionPeak <= 0 {
			g.sessionPeak = DetectHDRPeak(frame)
		}
		ToneMapHDRToSDRWithPeakInto(frame, dst, g.sessionPeak)

	case dxgiFormatB8G8R8A8Unorm:
		if minPitch := uint32(g.relRect.Max.X) * 4; mapped.RowPitch < minPitch {
			return nil, fmt.Errorf("winapi: unexpected BGRA RowPitch %d < %d", mapped.RowPitch, minPitch)
		}
		rowBytes, minXBytes := w*4, uintptr(g.relRect.Min.X)*4
		for y := range h {
			srcRow := unsafe.Slice((*byte)(unsafe.Add(basePtr, uintptr(g.relRect.Min.Y+y)*uintptr(mapped.RowPitch)+minXBytes)), rowBytes)
			copyBGRAToRGBA(dst.Pix[y*dst.Stride:y*dst.Stride+rowBytes], srcRow)
		}
		if !g.haveFrame && !gotPresented && IsRGBAAllBlack(dst) {
			return nil, errHDRNoFrameYet
		}

	default:
		return nil, fmt.Errorf("winapi: unsupported DXGI scroll format %d", g.texDesc.Format)
	}

	copy(g.lastPix, dst.Pix)
	g.haveFrame = true
	return dst, nil
}

func (g *dxgiHDRGrabber) Close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return
	}
	g.closed = true
	g.stagingTex.release()
	g.dupl.release()
	g.ctx.release()
	g.device.release()
	g.stagingTex, g.dupl, g.ctx, g.device = nil, nil, nil, nil
	g.cropFloat16, g.lastPix = nil, nil
}
