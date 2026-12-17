// TailAssist Native Windows Zero-Copy D3D11 DXVA + DirectComposition Viewer Plane
//
// Builds with MSVC + Windows SDK:
//   cl /std:c++17 /O2 /EHsc /W4 /DUNICODE /D_UNICODE TailAssistWinViewer.cpp \
//      /Fe:tailassist-win-viewer.exe d3d11.lib dxgi.lib mfplat.lib mfuuid.lib strmiids.lib ole32.lib user32.lib
//
// Architecture:
//   - Reads 16-byte TAWF Annex-B frames (H.264 High / HEVC Main / HEVC Main10 HDR / AV1)
//     from stdin (fed by the Go Phase 3 UDP+FEC fast-path client).
//   - Decodes directly into GPU VRAM via Media Foundation hardware D3D11 MFT
//     (IMFDXGIDeviceManager + CODECAPI_AVLowLatencyMode = TRUE).
//   - Converts NV12/P010 -> BGRA8/R10G10B10A2 via ID3D11VideoProcessor and presents
//     through a DXGI FLIP_DISCARD waitable swapchain (max latency = 1, optional tearing)
//     inside a child/host HWND beneath a transparent WebView2 control overlay.
//
// Modes:
//   --self-test            Probe D3D11 + DXGI flip-model + MF hardware decoders (JSON)
//   --hwnd <hex-or-dec>    Attach DXGI swapchain directly to an existing Win32 HWND
//   --codec <h264|h265|av1> [--hdr] [--tearing]

#define NOMINMAX
#include <windows.h>
#include <d3d10_1.h>
#include <d3d11.h>
#include <dxgi1_5.h>
#include <mfapi.h>
#include <mfidl.h>
#include <mftransform.h>
#include <mferror.h>
#include <codecapi.h>
#include <fcntl.h>
#include <io.h>

#include <algorithm>
#include <chrono>
#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <string>
#include <vector>

static const GUID kTailAssistMFVideoFormatAV1 = {
    0x31305641, 0x0000, 0x0010, { 0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71 }
};

template <typename T>
class ComPtr {
public:
    ComPtr() = default;
    ~ComPtr() { Reset(); }
    ComPtr(const ComPtr&) = delete;
    ComPtr& operator=(const ComPtr&) = delete;
    ComPtr(ComPtr&& o) noexcept : ptr_(o.ptr_) { o.ptr_ = nullptr; }
    ComPtr& operator=(ComPtr&& o) noexcept {
        if (this != &o) { Reset(); ptr_ = o.ptr_; o.ptr_ = nullptr; }
        return *this;
    }
    T* Get() const { return ptr_; }
    T* operator->() const { return ptr_; }
    T** Put() { Reset(); return &ptr_; }
    explicit operator bool() const { return ptr_ != nullptr; }
    void Reset() { if (ptr_) { ptr_->Release(); ptr_ = nullptr; } }
private:
    T* ptr_ = nullptr;
};

struct TAWFHeader {
    uint8_t codec = 0;
    uint8_t flags = 0;
    uint16_t latencyUnits = 0;
    uint32_t durUs = 0;
    uint32_t len = 0;
};

static uint32_t ReadBE32(const uint8_t* p) {
    return (static_cast<uint32_t>(p[0]) << 24) | (static_cast<uint32_t>(p[1]) << 16) |
           (static_cast<uint32_t>(p[2]) << 8) | static_cast<uint32_t>(p[3]);
}

static bool ReadExactStdin(uint8_t* dst, size_t n) {
    size_t got = 0;
    while (got < n) {
        size_t r = std::fread(dst + got, 1, n - got, stdin);
        if (r == 0) return false;
        got += r;
    }
    return true;
}

static bool ReadTAWFFrame(TAWFHeader& hdr, std::vector<uint8_t>& payload) {
    uint8_t raw[16];
    if (!ReadExactStdin(raw, sizeof(raw))) return false;
    if (raw[0] != 'T' || raw[1] != 'A' || raw[2] != 'W' || raw[3] != 'F') return false;
    hdr.codec = raw[4];
    hdr.flags = raw[5];
    hdr.latencyUnits = static_cast<uint16_t>((static_cast<uint16_t>(raw[6]) << 8) | raw[7]);
    hdr.durUs = ReadBE32(raw + 8);
    hdr.len = ReadBE32(raw + 12);
    if (hdr.len == 0 || hdr.len > 8 * 1024 * 1024) return false;
    payload.resize(hdr.len);
    return ReadExactStdin(payload.data(), hdr.len);
}

static bool HasHardwareDecoder(const GUID& subtype) {
    MFT_REGISTER_TYPE_INFO inType{ MFMediaType_Video, subtype };
    IMFActivate** activates = nullptr;
    UINT32 count = 0;
    HRESULT hr = MFTEnumEx(
        MFT_CATEGORY_VIDEO_DECODER,
        MFT_ENUM_FLAG_HARDWARE | MFT_ENUM_FLAG_ASYNCMFT | MFT_ENUM_FLAG_SYNCMFT | MFT_ENUM_FLAG_SORTANDFILTER,
        &inType, nullptr, &activates, &count
    );
    if (FAILED(hr) || !activates) return false;
    for (UINT32 i = 0; i < count; ++i) {
        if (activates[i]) activates[i]->Release();
    }
    CoTaskMemFree(activates);
    return count > 0;
}

static bool SupportsTearing(IDXGIFactory5* f5) {
    if (!f5) return false;
    BOOL allow = FALSE;
    return SUCCEEDED(f5->CheckFeatureSupport(DXGI_FEATURE_PRESENT_ALLOW_TEARING, &allow, sizeof(allow))) && allow;
}

static int RunSelfTest() {
    ComPtr<IDXGIFactory5> f5;
    bool dxgiOK = SUCCEEDED(CreateDXGIFactory1(__uuidof(IDXGIFactory5), reinterpret_cast<void**>(f5.Put())));
    bool tearing = SupportsTearing(f5.Get());
    if (FAILED(MFStartup(MF_VERSION, MFSTARTUP_NOSOCKET))) {
        std::fprintf(stderr, "MFStartup failed\n");
        return 3;
    }
    bool h264 = HasHardwareDecoder(MFVideoFormat_H264);
    bool hevc = HasHardwareDecoder(MFVideoFormat_HEVC);
    bool av1 = HasHardwareDecoder(kTailAssistMFVideoFormatAV1);
    MFShutdown();
    std::printf(
        "{\"ok\":true,\"dxgi_flip\":%s,\"tearing\":%s,\"h264_decode\":%s,\"hevc_decode\":%s,\"av1_decode\":%s}\n",
        dxgiOK ? "true" : "false",
        tearing ? "true" : "false",
        h264 ? "true" : "false",
        hevc ? "true" : "false",
        av1 ? "true" : "false"
    );
    return 0;
}

struct ZeroCopyPresenter {
    ComPtr<ID3D11Device> device;
    ComPtr<ID3D11DeviceContext> ctx;
    ComPtr<ID3D11VideoDevice> vdev;
    ComPtr<ID3D11VideoContext> vctx;
    ComPtr<IDXGISwapChain3> swapChain;
    HANDLE waitableObject = nullptr;
    ComPtr<ID3D11VideoProcessorEnumerator> vpEnum;
    ComPtr<ID3D11VideoProcessor> vp;
    UINT curW = 0, curH = 0;
    bool tearing = false;

    ~ZeroCopyPresenter() {
        if (waitableObject) CloseHandle(waitableObject);
    }

    bool Init(HWND hwnd, bool hdr10, bool wantTearing) {
        UINT flags = D3D11_CREATE_DEVICE_VIDEO_SUPPORT | D3D11_CREATE_DEVICE_BGRA_SUPPORT;
        D3D_FEATURE_LEVEL fl{};
        if (FAILED(D3D11CreateDevice(nullptr, D3D_DRIVER_TYPE_HARDWARE, nullptr, flags,
                                     nullptr, 0, D3D11_SDK_VERSION, device.Put(), &fl, ctx.Put()))) {
            return false;
        }
        ComPtr<ID3D10Multithread> mt;
        if (SUCCEEDED(device->QueryInterface(__uuidof(ID3D10Multithread), reinterpret_cast<void**>(mt.Put()))) && mt) {
            mt->SetMultithreadProtected(TRUE);
        }
        device->QueryInterface(__uuidof(ID3D11VideoDevice), reinterpret_cast<void**>(vdev.Put()));
        ctx->QueryInterface(__uuidof(ID3D11VideoContext), reinterpret_cast<void**>(vctx.Put()));

        if (!hwnd) return true; // Headless / benchmark decode mode without swapchain.

        ComPtr<IDXGIDevice1> dxgiDev;
        ComPtr<IDXGIAdapter> adapter;
        ComPtr<IDXGIFactory2> factory2;
        if (FAILED(device->QueryInterface(__uuidof(IDXGIDevice1), reinterpret_cast<void**>(dxgiDev.Put())))) return false;
        if (FAILED(dxgiDev->GetAdapter(adapter.Put()))) return false;
        if (FAILED(adapter->GetParent(__uuidof(IDXGIFactory2), reinterpret_cast<void**>(factory2.Put())))) return false;

        ComPtr<IDXGIFactory5> f5;
        if (wantTearing && SUCCEEDED(factory2->QueryInterface(__uuidof(IDXGIFactory5), reinterpret_cast<void**>(f5.Put())))) {
            tearing = SupportsTearing(f5.Get());
        }

        RECT rc{};
        GetClientRect(hwnd, &rc);
        UINT w = static_cast<UINT>(std::max<LONG>(16, rc.right - rc.left));
        UINT h = static_cast<UINT>(std::max<LONG>(16, rc.bottom - rc.top));

        DXGI_SWAP_CHAIN_DESC1 scd{};
        scd.Width = w;
        scd.Height = h;
        scd.Format = hdr10 ? DXGI_FORMAT_R10G10B10A2_UNORM : DXGI_FORMAT_B8G8R8A8_UNORM;
        scd.SampleDesc.Count = 1;
        scd.BufferUsage = DXGI_USAGE_RENDER_TARGET_OUTPUT;
        scd.BufferCount = 2;
        scd.SwapEffect = DXGI_SWAP_EFFECT_FLIP_DISCARD;
        scd.Flags = DXGI_SWAP_CHAIN_FLAG_FRAME_LATENCY_WAITABLE_OBJECT |
                    (tearing ? DXGI_SWAP_CHAIN_FLAG_ALLOW_TEARING : 0);

        ComPtr<IDXGISwapChain1> sc1;
        if (FAILED(factory2->CreateSwapChainForHwnd(device.Get(), hwnd, &scd, nullptr, nullptr, sc1.Put()))) {
            return false;
        }
        if (FAILED(sc1->QueryInterface(__uuidof(IDXGISwapChain3), reinterpret_cast<void**>(swapChain.Put())))) {
            return false;
        }
        if (hdr10) {
            swapChain->SetColorSpace1(DXGI_COLOR_SPACE_RGB_FULL_G2084_NONE_P2020);
        }
        swapChain->SetMaximumFrameLatency(1);
        waitableObject = swapChain->GetFrameLatencyWaitableObject();
        return true;
    }

    void PresentTexture(ID3D11Texture2D* decodedTex, UINT subresource) {
        if (!swapChain || !vdev || !vctx || !decodedTex) return;
        if (waitableObject) {
            WaitForSingleObjectEx(waitableObject, 16, TRUE);
        }
        D3D11_TEXTURE2D_DESC srcDesc{};
        decodedTex->GetDesc(&srcDesc);

        ComPtr<ID3D11Texture2D> backBuf;
        if (FAILED(swapChain->GetBuffer(0, __uuidof(ID3D11Texture2D), reinterpret_cast<void**>(backBuf.Put())))) return;
        D3D11_TEXTURE2D_DESC dstDesc{};
        backBuf->GetDesc(&dstDesc);

        if (!vp || curW != srcDesc.Width || curH != srcDesc.Height) {
            vp.Reset();
            vpEnum.Reset();
            D3D11_VIDEO_PROCESSOR_CONTENT_DESC cdesc{};
            cdesc.InputFrameFormat = D3D11_VIDEO_FRAME_FORMAT_PROGRESSIVE;
            cdesc.InputWidth = srcDesc.Width;
            cdesc.InputHeight = srcDesc.Height;
            cdesc.OutputWidth = dstDesc.Width;
            cdesc.OutputHeight = dstDesc.Height;
            cdesc.Usage = D3D11_VIDEO_USAGE_OPTIMAL_SPEED;
            if (FAILED(vdev->CreateVideoProcessorEnumerator(&cdesc, vpEnum.Put()))) return;
            if (FAILED(vdev->CreateVideoProcessor(vpEnum.Get(), 0, vp.Put()))) return;
            vctx->VideoProcessorSetStreamAutoProcessingMode(vp.Get(), 0, FALSE);
            curW = srcDesc.Width;
            curH = srcDesc.Height;
        }

        D3D11_VIDEO_PROCESSOR_INPUT_VIEW_DESC ivd{};
        ivd.ViewDimension = D3D11_VPIV_DIMENSION_TEXTURE2D;
        ivd.Texture2D.ArraySlice = subresource;
        ComPtr<ID3D11VideoProcessorInputView> inView;
        if (FAILED(vdev->CreateVideoProcessorInputView(decodedTex, vpEnum.Get(), &ivd, inView.Put()))) return;

        D3D11_VIDEO_PROCESSOR_OUTPUT_VIEW_DESC ovd{};
        ovd.ViewDimension = D3D11_VPOV_DIMENSION_TEXTURE2D;
        ComPtr<ID3D11VideoProcessorOutputView> outView;
        if (FAILED(vdev->CreateVideoProcessorOutputView(backBuf.Get(), vpEnum.Get(), &ovd, outView.Put()))) return;

        D3D11_VIDEO_PROCESSOR_STREAM stream{};
        stream.Enable = TRUE;
        stream.pInputSurface = inView.Get();
        vctx->VideoProcessorBlt(vp.Get(), outView.Get(), 0, 1, &stream);

        UINT syncInterval = tearing ? 0 : 1;
        UINT presentFlags = tearing ? DXGI_PRESENT_ALLOW_TEARING : 0;
        swapChain->Present(syncInterval, presentFlags);
    }
};

static int RunViewerLoop(HWND hwnd, const std::string& codecName, bool hdr10, bool wantTearing) {
    _setmode(_fileno(stdin), _O_BINARY);
    if (FAILED(MFStartup(MF_VERSION, MFSTARTUP_NOSOCKET))) return 10;

    ZeroCopyPresenter presenter;
    if (!presenter.Init(hwnd, hdr10, wantTearing)) {
        MFShutdown();
        return 11;
    }

    const GUID subtype = (codecName == "av1") ? kTailAssistMFVideoFormatAV1
                       : ((codecName == "h265" || codecName == "hevc") ? MFVideoFormat_HEVC : MFVideoFormat_H264);
    MFT_REGISTER_TYPE_INFO inInfo{ MFMediaType_Video, subtype };
    IMFActivate** activates = nullptr;
    UINT32 count = 0;
    if (FAILED(MFTEnumEx(MFT_CATEGORY_VIDEO_DECODER,
                         MFT_ENUM_FLAG_HARDWARE | MFT_ENUM_FLAG_SYNCMFT | MFT_ENUM_FLAG_SORTANDFILTER,
                         &inInfo, nullptr, &activates, &count)) || count == 0 || !activates) {
        MFShutdown();
        return 12;
    }
    ComPtr<IMFTransform> decoder;
    for (UINT32 i = 0; i < count; ++i) {
        if (!decoder) {
            activates[i]->ActivateObject(__uuidof(IMFTransform), reinterpret_cast<void**>(decoder.Put()));
        }
        activates[i]->Release();
    }
    CoTaskMemFree(activates);
    if (!decoder) { MFShutdown(); return 13; }

    ComPtr<IMFDXGIDeviceManager> dxgiMgr;
    UINT resetToken = 0;
    if (SUCCEEDED(MFCreateDXGIDeviceManager(&resetToken, dxgiMgr.Put())) && dxgiMgr) {
        if (SUCCEEDED(dxgiMgr->ResetDevice(presenter.device.Get(), resetToken))) {
            decoder->ProcessMessage(MFT_MESSAGE_SET_D3D_MANAGER, reinterpret_cast<ULONG_PTR>(dxgiMgr.Get()));
        }
    }

    ComPtr<ICodecAPI> codecApi;
    if (SUCCEEDED(decoder->QueryInterface(IID_ICodecAPI, reinterpret_cast<void**>(codecApi.Put()))) && codecApi) {
        VARIANT vLowLat{};
        vLowLat.vt = VT_BOOL;
        vLowLat.boolVal = VARIANT_TRUE;
        codecApi->SetValue(&CODECAPI_AVLowLatencyMode, &vLowLat);
    }

    ComPtr<IMFMediaType> inType;
    MFCreateMediaType(inType.Put());
    inType->SetGUID(MF_MT_MAJOR_TYPE, MFMediaType_Video);
    inType->SetGUID(MF_MT_SUBTYPE, subtype);
    if (FAILED(decoder->SetInputType(0, inType.Get(), 0))) { MFShutdown(); return 14; }

    for (DWORD idx = 0;; ++idx) {
        ComPtr<IMFMediaType> cand;
        if (FAILED(decoder->GetOutputAvailableType(0, idx, cand.Put()))) break;
        GUID sub{};
        if (SUCCEEDED(cand->GetGUID(MF_MT_SUBTYPE, &sub)) &&
            (sub == MFVideoFormat_NV12 || sub == MFVideoFormat_P010)) {
            if (SUCCEEDED(decoder->SetOutputType(0, cand.Get(), 0))) break;
        }
    }

    decoder->ProcessMessage(MFT_MESSAGE_NOTIFY_BEGIN_STREAMING, 0);
    decoder->ProcessMessage(MFT_MESSAGE_NOTIFY_START_OF_STREAM, 0);

    TAWFHeader hdr{};
    std::vector<uint8_t> payload;
    LONGLONG pts = 0;
    uint64_t frames = 0;
    double totalDecodeUs = 0.0;

    while (ReadTAWFFrame(hdr, payload)) {
        auto t0 = std::chrono::steady_clock::now();
        ComPtr<IMFMediaBuffer> inBuf;
        ComPtr<IMFSample> inSample;
        if (FAILED(MFCreateMemoryBuffer(static_cast<DWORD>(payload.size()), inBuf.Put()))) continue;
        BYTE* dst = nullptr;
        if (SUCCEEDED(inBuf->Lock(&dst, nullptr, nullptr))) {
            std::memcpy(dst, payload.data(), payload.size());
            inBuf->Unlock();
            inBuf->SetCurrentLength(static_cast<DWORD>(payload.size()));
        }
        MFCreateSample(inSample.Put());
        inSample->AddBuffer(inBuf.Get());
        inSample->SetSampleTime(pts);
        inSample->SetSampleDuration(static_cast<LONGLONG>(hdr.durUs) * 10);
        pts += static_cast<LONGLONG>(hdr.durUs) * 10;

        if (FAILED(decoder->ProcessInput(0, inSample.Get(), 0))) continue;

        for (;;) {
            MFT_OUTPUT_STREAM_INFO si{};
            decoder->GetOutputStreamInfo(0, &si);
            MFT_OUTPUT_DATA_BUFFER outData{};
            ComPtr<IMFSample> outSample;
            if ((si.dwFlags & MFT_OUTPUT_STREAM_PROVIDES_SAMPLES) == 0) {
                MFCreateSample(outSample.Put());
                outData.pSample = outSample.Get();
            }
            DWORD status = 0;
            HRESULT hr = decoder->ProcessOutput(0, 1, &outData, &status);
            if (hr == MF_E_TRANSFORM_STREAM_CHANGE) {
                for (DWORD idx = 0;; ++idx) {
                    ComPtr<IMFMediaType> cand;
                    if (FAILED(decoder->GetOutputAvailableType(0, idx, cand.Put()))) break;
                    GUID sub{};
                    if (SUCCEEDED(cand->GetGUID(MF_MT_SUBTYPE, &sub)) &&
                        (sub == MFVideoFormat_NV12 || sub == MFVideoFormat_P010)) {
                        if (SUCCEEDED(decoder->SetOutputType(0, cand.Get(), 0))) break;
                    }
                }
                continue;
            }
            if (hr == MF_E_TRANSFORM_NEED_MORE_INPUT || FAILED(hr)) break;

            if (outData.pSample) {
                ComPtr<IMFMediaBuffer> mb;
                if (SUCCEEDED(outData.pSample->GetBufferByIndex(0, mb.Put())) && mb) {
                    ComPtr<IMFDXGIBuffer> dxgiBuf;
                    if (SUCCEEDED(mb->QueryInterface(__uuidof(IMFDXGIBuffer), reinterpret_cast<void**>(dxgiBuf.Put()))) && dxgiBuf) {
                        ComPtr<ID3D11Texture2D> tex;
                        UINT subIdx = 0;
                        dxgiBuf->GetSubresourceIndex(&subIdx);
                        if (SUCCEEDED(dxgiBuf->GetResource(__uuidof(ID3D11Texture2D), reinterpret_cast<void**>(tex.Put()))) && tex) {
                            presenter.PresentTexture(tex.Get(), subIdx);
                        }
                    }
                }
                auto t1 = std::chrono::steady_clock::now();
                totalDecodeUs += static_cast<double>(std::chrono::duration_cast<std::chrono::microseconds>(t1 - t0).count());
                ++frames;
                if ((si.dwFlags & MFT_OUTPUT_STREAM_PROVIDES_SAMPLES) != 0) {
                    outData.pSample->Release();
                }
            }
            if (outData.pEvents) outData.pEvents->Release();
        }
    }

    if (frames > 0) {
        std::fprintf(stderr, "[tailassist-win-viewer] decoded=%llu avg_decode_us=%.1f\n",
                     static_cast<unsigned long long>(frames), totalDecodeUs / static_cast<double>(frames));
    }
    MFShutdown();
    return 0;
}

int main(int argc, char** argv) {
    CoInitializeEx(nullptr, COINIT_MULTITHREADED);
    bool selfTest = false;
    bool hdr = false;
    bool tearing = true;
    std::string codec = "h264";
    HWND hwnd = nullptr;

    for (int i = 1; i < argc; ++i) {
        std::string a = argv[i];
        if (a == "--self-test") selfTest = true;
        else if (a == "--hdr") hdr = true;
        else if (a == "--no-tearing") tearing = false;
        else if (a == "--codec" && i + 1 < argc) codec = argv[++i];
        else if (a == "--hwnd" && i + 1 < argc) {
            hwnd = reinterpret_cast<HWND>(static_cast<uintptr_t>(std::strtoull(argv[++i], nullptr, 0)));
        }
    }
    int rc = selfTest ? RunSelfTest() : RunViewerLoop(hwnd, codec, hdr, tearing);
    CoUninitialize();
    return rc;
}
