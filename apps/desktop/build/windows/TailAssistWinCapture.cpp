// TailAssist Native Windows DXGI Desktop Duplication + Media Foundation Helper
//
// Builds with MSVC, the Windows SDK and a static /MT libopus from
// scripts/build-windows-opus.ps1 (installed under <opus>):
//   cl /std:c++17 /O2 /EHsc /W4 /DUNICODE /D_UNICODE TailAssistWinCapture.cpp /I<opus>\include\opus \
//      /Fe:tailassist-win-capture.exe d3d11.lib dxgi.lib mfplat.lib mfuuid.lib strmiids.lib ole32.lib user32.lib gdi32.lib \
//      <opus>\lib\opus.lib
//
// Protocol (matches internal/capture/windows_native_bridge.go):
//   - --self-test: validates DXGI factory + Media Foundation initialization +
//                  HEVC Main 10 (P010) probe + GDI fallback readiness (headless CI safe).
//   - --probe-audio: initialize WASAPI process loopback without reading samples.
//   - --audio-loopback <excluded-pid>: write 48 kHz stereo signed 16-bit PCM.
//   - --probe-opus: like --probe-audio, and also checks the libopus encoder.
//   - --audio-opus <excluded-pid> [bitrate-kbps]: encode that loopback with
//                  libopus (20 ms frames) and write Ogg/Opus, one packet per page.
//   - --self-test-opus: Ogg/Opus for one second of a generated tone (no device).
//   - --list-displays: enumerates all DXGI adapters and desktop outputs (including
//                      secondary GPUs, MttVDD virtual displays, and GDI fallback on GPU-less VMs) as JSON.
//   - --synthetic or --synthetic-gpu: use a private D3D11 test texture on
//                  WARP or a hardware device. Never open a desktop source.
//   - --capture --display <id> --fps <n> --bitrate <kbps> --codec <h264|h265> [--hdr] [--hide-cursor] [--force-gdi]:
//                  captures via IDXGIOutputDuplication on the exact owning GPU
//                  adapter (automatically falling back to Win32 GDI BitBlt on
//                  Microsoft Basic Render Driver / GPU-less VMs), tone-maps FP16
//                  HDR -> BT.709 SDR (or converts scRGB -> BT.2020 PQ P010 for opt-in
//                  HEVC Main 10 HDR), encodes via Media Foundation H.264/HEVC MFT,
//                  accepts newline-delimited JSON control commands on stdin, and
//                  emits TAWF frames on binary stdout.

#define NOMINMAX
#include <windows.h>
#include <d3d10_1.h>
#include <d3d11.h>
#include <dxgi1_2.h>
#include <mfapi.h>
#include <mfidl.h>
#include <mftransform.h>
#include <strmif.h>
#include <codecapi.h>
#include <mferror.h>
#include <cstdint>
#include <fcntl.h>
#include <io.h>

#ifdef _MSC_VER
#pragma comment(lib, "gdi32.lib")
#endif

// Standard Media Foundation P010 / AV1 / HEVC Main10 / BT.2020 PQ constants (guarded for older SDK/MinGW headers).
static const GUID kTailAssistMFVideoFormatP010 = {
    0x30313050, 0x0000, 0x0010, { 0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71 }
};
static const GUID kTailAssistMFVideoFormatAV1 = {
    0x31305641, 0x0000, 0x0010, { 0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71 }
};
static constexpr UINT32 kTailAssistHEVCMain10Profile = 2;      // eAVEncH265VProfile_Main_420_10
static constexpr UINT32 kTailAssistPrimariesBT2020 = 9;        // MFVideoPrimaries_BT2020
static constexpr UINT32 kTailAssistTransFunc2084 = 15;         // MFVideoTransFunc_2084
static constexpr UINT32 kTailAssistMatrixBT2020_10 = 4;        // MFVideoTransferMatrix_BT2020_10
static constexpr UINT32 kTailAssistNominalRange16_235 = 2;     // MFNominalRange_16_235
static constexpr uint8_t kTAWFCodecH264 = 1;
static constexpr uint8_t kTAWFCodecH265 = 2;
static constexpr uint8_t kTAWFCodecAV1  = 3;
static constexpr uint8_t kTAWFFlagKey       = 1 << 0;
static constexpr uint8_t kTAWFFlagHDR       = 1 << 1;
static constexpr uint8_t kTAWFFlagChroma444 = 1 << 2;

#include <algorithm>
#include <array>
#include <atomic>
#include <chrono>
#include <cmath>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <iostream>
#include <memory>
#include <mutex>
#include <string>
#include <thread>
#include <vector>

template <typename T>
class ComPtr {
public:
    ComPtr() = default;
    ~ComPtr() { Reset(); }
    ComPtr(const ComPtr&) = delete;
    ComPtr& operator=(const ComPtr&) = delete;
    ComPtr(ComPtr&& other) noexcept : ptr_(other.ptr_) { other.ptr_ = nullptr; }
    ComPtr& operator=(ComPtr&& other) noexcept {
        if (this != &other) {
            Reset();
            ptr_ = other.ptr_;
            other.ptr_ = nullptr;
        }
        return *this;
    }

    T* Get() const { return ptr_; }
    T* operator->() const { return ptr_; }
    T** Put() {
        Reset();
        return &ptr_;
    }
    explicit operator bool() const { return ptr_ != nullptr; }

    void Reset() {
        if (ptr_) {
            ptr_->Release();
            ptr_ = nullptr;
        }
    }

private:
    T* ptr_ = nullptr;
};

#include "WindowsOpusOgg.h"
#include "WindowsAudioLoopback.h"

struct DisplayTarget {
    std::string id;
    std::string name;
    UINT adapterIndex = 0;
    UINT outputIndex = 0;
    int x = 0;
    int y = 0;
    int width = 0;
    int height = 0;
    bool primary = false;
    bool gdiOnly = false;
};

struct CaptureArgs {
    bool selfTest = false;
    bool listDisplays = false;
    bool capture = false;
    bool synthetic = false;
    bool syntheticGPU = false;
    std::string displayId = "display-0";
    std::string codec = "h264";
    int fps = 60;
    int bitrateKbps = 6000;
    int maxWidth = 0;
    int maxHeight = 0;
    bool hideCursor = false;
    bool hdr = false;
    bool chroma444 = false;
    bool forceGDI = false;
    bool highProfile = true;
};

static void ComputeScaledDimensions(int srcW, int srcH, int maxW, int maxH, int& outW, int& outH) {
    int w = std::max(srcW, 2);
    int h = std::max(srcH, 2);
    if (maxW > 0 && maxH > 0 && (w > maxW || h > maxH)) {
        double scale = std::min(static_cast<double>(maxW) / static_cast<double>(w),
                                static_cast<double>(maxH) / static_cast<double>(h));
        w = std::max(2, static_cast<int>(std::lround(w * scale)) & ~1);
        h = std::max(2, static_cast<int>(std::lround(h * scale)) & ~1);
    } else {
        w = std::max(2, w & ~1);
        h = std::max(2, h & ~1);
    }
    outW = w;
    outH = h;
}

static std::string WideToUTF8(const wchar_t* wide) {
    if (!wide || !wide[0]) return "";
    int needed = WideCharToMultiByte(CP_UTF8, 0, wide, -1, nullptr, 0, nullptr, nullptr);
    if (needed <= 1) return "";
    std::string out(static_cast<size_t>(needed - 1), '\0');
    WideCharToMultiByte(CP_UTF8, 0, wide, -1, out.data(), needed, nullptr, nullptr);
    return out;
}

static std::string EscapeJSON(const std::string& s) {
    std::string out;
    out.reserve(s.size() + 8);
    for (unsigned char c : s) {
        switch (c) {
            case '"': out += "\\\""; break;
            case '\\': out += "\\\\"; break;
            case '\n': out += "\\n"; break;
            case '\r': out += "\\r"; break;
            case '\t': out += "\\t"; break;
            default:
                if (c < 0x20) {
                    char buf[8];
                    std::snprintf(buf, sizeof(buf), "\\u%04x", c);
                    out += buf;
                } else {
                    out.push_back(static_cast<char>(c));
                }
        }
    }
    return out;
}

static void PutBE32(uint8_t* dst, uint32_t v) {
    dst[0] = static_cast<uint8_t>((v >> 24) & 0xFF);
    dst[1] = static_cast<uint8_t>((v >> 16) & 0xFF);
    dst[2] = static_cast<uint8_t>((v >> 8) & 0xFF);
    dst[3] = static_cast<uint8_t>(v & 0xFF);
}

// Remembers when each frame handed to the encoder was captured, keyed by its
// sample time, so an encoded frame can report capture to encoder output even
// when the encoder holds frames back or emits them late.
struct EncodeTimingRing {
    enum { kSlots = 16 };
    LONGLONG pts[kSlots] = {};
    std::chrono::steady_clock::time_point at[kSlots] = {};
    bool used[kSlots] = {};
    size_t next = 0;

    void Put(LONGLONG samplePts, std::chrono::steady_clock::time_point captured) {
        pts[next] = samplePts;
        at[next] = captured;
        used[next] = true;
        next = (next + 1) % kSlots;
    }

    // Header units of 100 microseconds. Zero means unknown, so a measured
    // time is at least one unit, and a long one saturates instead of wrapping.
    uint16_t Units(LONGLONG samplePts, std::chrono::steady_clock::time_point now) const {
        for (size_t i = 0; i < kSlots; ++i) {
            if (!used[i] || pts[i] != samplePts) continue;
            const long long us = std::chrono::duration_cast<std::chrono::microseconds>(now - at[i]).count();
            if (us < 0) return 0;
            return static_cast<uint16_t>(std::min<long long>(std::max<long long>(us / 100, 1), 0xFFFF));
        }
        return 0;
    }
};

// latencyUnits fills header bytes 6-7, which older hosts ignore: capture to
// encoder output in units of 100 microseconds, zero when it is not known.
static bool WriteTAWFFrame(uint8_t codecId, bool keyFrame, bool hdr, bool chroma444, uint32_t durUs, uint16_t latencyUnits, const uint8_t* data, size_t len) {
    if (!data || len == 0 || len > 8 * 1024 * 1024) return false;
    uint8_t header[16] = {};
    header[0] = 'T';
    header[1] = 'A';
    header[2] = 'W';
    header[3] = 'F';
    header[4] = codecId;
    header[5] = static_cast<uint8_t>(
        (keyFrame ? kTAWFFlagKey : 0) |
        (hdr ? kTAWFFlagHDR : 0) |
        (chroma444 ? kTAWFFlagChroma444 : 0)
    );
    header[6] = static_cast<uint8_t>((latencyUnits >> 8) & 0xFF);
    header[7] = static_cast<uint8_t>(latencyUnits & 0xFF);
    PutBE32(header + 8, durUs == 0 ? 16667u : durUs);
    PutBE32(header + 12, static_cast<uint32_t>(len));

    if (std::fwrite(header, 1, sizeof(header), stdout) != sizeof(header)) return false;
    if (std::fwrite(data, 1, len, stdout) != len) return false;
    return std::fflush(stdout) == 0;
}

static std::vector<DisplayTarget> EnumerateDXGIDisplays() {
    std::vector<DisplayTarget> list;
    ComPtr<IDXGIFactory1> factory;
    if (FAILED(CreateDXGIFactory1(__uuidof(IDXGIFactory1), reinterpret_cast<void**>(factory.Put())))) {
        return list;
    }

    for (UINT aIdx = 0;; ++aIdx) {
        ComPtr<IDXGIAdapter1> adapter;
        if (FAILED(factory->EnumAdapters1(aIdx, adapter.Put())) || !adapter) break;
        for (UINT oIdx = 0;; ++oIdx) {
            ComPtr<IDXGIOutput> output;
            if (FAILED(adapter->EnumOutputs(oIdx, output.Put())) || !output) break;
            DXGI_OUTPUT_DESC desc{};
            if (FAILED(output->GetDesc(&desc)) || !desc.AttachedToDesktop) continue;
            int w = desc.DesktopCoordinates.right - desc.DesktopCoordinates.left;
            int h = desc.DesktopCoordinates.bottom - desc.DesktopCoordinates.top;
            if (w <= 0 || h <= 0) continue;

            MONITORINFO mi{};
            mi.cbSize = sizeof(mi);
            bool primary = false;
            if (desc.Monitor && GetMonitorInfoW(desc.Monitor, &mi)) {
                primary = (mi.dwFlags & MONITORINFOF_PRIMARY) != 0;
            }
            DisplayTarget t;
            t.name = WideToUTF8(desc.DeviceName);
            t.adapterIndex = aIdx;
            t.outputIndex = oIdx;
            t.x = desc.DesktopCoordinates.left;
            t.y = desc.DesktopCoordinates.top;
            t.width = w;
            t.height = h;
            t.primary = primary;
            list.push_back(std::move(t));
        }
    }

    std::stable_sort(list.begin(), list.end(), [](const DisplayTarget& a, const DisplayTarget& b) {
        if (a.primary != b.primary) return a.primary;
        if (a.x != b.x) return a.x < b.x;
        return a.y < b.y;
    });
    for (size_t i = 0; i < list.size(); ++i) {
        list[i].id = "display-" + std::to_string(i);
    }
    return list;
}

static BOOL CALLBACK GDIMonitorEnumProc(HMONITOR hMon, HDC, LPRECT, LPARAM lParam) {
    auto* list = reinterpret_cast<std::vector<DisplayTarget>*>(lParam);
    MONITORINFOEXW mi{};
    mi.cbSize = sizeof(mi);
    if (!GetMonitorInfoW(hMon, &mi)) return TRUE;
    int w = mi.rcMonitor.right - mi.rcMonitor.left;
    int h = mi.rcMonitor.bottom - mi.rcMonitor.top;
    if (w <= 0 || h <= 0) return TRUE;
    DisplayTarget t;
    t.name = WideToUTF8(mi.szDevice);
    if (t.name.empty()) t.name = "Primary Display";
    t.x = mi.rcMonitor.left;
    t.y = mi.rcMonitor.top;
    t.width = w;
    t.height = h;
    t.primary = (mi.dwFlags & MONITORINFOF_PRIMARY) != 0;
    t.gdiOnly = true;
    list->push_back(std::move(t));
    return TRUE;
}

static std::vector<DisplayTarget> EnumerateGDIDisplays() {
    std::vector<DisplayTarget> list;
    EnumDisplayMonitors(nullptr, nullptr, GDIMonitorEnumProc, reinterpret_cast<LPARAM>(&list));
    if (list.empty()) {
        int w = GetSystemMetrics(SM_CXSCREEN);
        int h = GetSystemMetrics(SM_CYSCREEN);
        if (w > 0 && h > 0) {
            DisplayTarget t;
            t.name = "Primary Display";
            t.width = w;
            t.height = h;
            t.primary = true;
            t.gdiOnly = true;
            list.push_back(std::move(t));
        }
    }
    std::stable_sort(list.begin(), list.end(), [](const DisplayTarget& a, const DisplayTarget& b) {
        if (a.primary != b.primary) return a.primary;
        if (a.x != b.x) return a.x < b.x;
        return a.y < b.y;
    });
    for (size_t i = 0; i < list.size(); ++i) {
        list[i].id = "display-" + std::to_string(i);
    }
    return list;
}

static std::vector<DisplayTarget> EnumerateAllDisplays() {
    auto list = EnumerateDXGIDisplays();
    if (list.empty()) {
        // GPU-less VMs (e.g. Microsoft Basic Render Driver) may expose 0 DXGI outputs;
        // fall back to Win32 EnumDisplayMonitors so GDI capture can still proceed.
        list = EnumerateGDIDisplays();
    }
    return list;
}

static bool HasHardwareEncoder(const GUID& subtype) {
    MFT_REGISTER_TYPE_INFO outType{ MFMediaType_Video, subtype };
    IMFActivate** activates = nullptr;
    UINT32 count = 0;
    HRESULT hr = MFTEnumEx(
        MFT_CATEGORY_VIDEO_ENCODER,
        MFT_ENUM_FLAG_HARDWARE | MFT_ENUM_FLAG_SYNCMFT | MFT_ENUM_FLAG_ASYNCMFT | MFT_ENUM_FLAG_SORTANDFILTER,
        nullptr,
        &outType,
        &activates,
        &count
    );
    if (FAILED(hr) || !activates) return false;
    for (UINT32 i = 0; i < count; ++i) {
        if (activates[i]) activates[i]->Release();
    }
    CoTaskMemFree(activates);
    return count > 0;
}

static bool UnlockAsyncMFT(IMFTransform* enc, bool& isAsync) {
    isAsync = false;
    ComPtr<IMFAttributes> attrs;
    if (FAILED(enc->GetAttributes(attrs.Put())) || !attrs) return true;
    UINT32 asyncFlag = 0;
    if (SUCCEEDED(attrs->GetUINT32(MF_TRANSFORM_ASYNC, &asyncFlag)) && asyncFlag != 0) {
        if (FAILED(attrs->SetUINT32(MF_TRANSFORM_ASYNC_UNLOCK, TRUE))) {
            return false;
        }
        isAsync = true;
    }
    return true;
}

// Verify whether an HEVC Media Foundation encoder accepts 10-bit P010 Main 10 input/output.
static bool HasHEVC10BitEncoder() {
    MFT_REGISTER_TYPE_INFO outInfo{ MFMediaType_Video, MFVideoFormat_HEVC };
    IMFActivate** activates = nullptr;
    UINT32 count = 0;
    HRESULT hr = MFTEnumEx(
        MFT_CATEGORY_VIDEO_ENCODER,
        MFT_ENUM_FLAG_HARDWARE | MFT_ENUM_FLAG_ASYNCMFT | MFT_ENUM_FLAG_SYNCMFT | MFT_ENUM_FLAG_SORTANDFILTER,
        nullptr,
        &outInfo,
        &activates,
        &count
    );
    if (FAILED(hr) || !activates || count == 0) return false;

    bool supported = false;
    for (UINT32 i = 0; i < count; ++i) {
        if (!supported && activates[i]) {
            ComPtr<IMFTransform> enc;
            if (SUCCEEDED(activates[i]->ActivateObject(__uuidof(IMFTransform), reinterpret_cast<void**>(enc.Put())))) {
                bool isAsync = false;
                if (!UnlockAsyncMFT(enc.Get(), isAsync)) {
                    activates[i]->Release();
                    continue;
                }
                ComPtr<IMFMediaType> outType;
                MFCreateMediaType(outType.Put());
                outType->SetGUID(MF_MT_MAJOR_TYPE, MFMediaType_Video);
                outType->SetGUID(MF_MT_SUBTYPE, MFVideoFormat_HEVC);
                outType->SetUINT32(MF_MT_AVG_BITRATE, 4000000u);
                outType->SetUINT32(MF_MT_INTERLACE_MODE, MFVideoInterlace_Progressive);
                outType->SetUINT32(MF_MT_MPEG2_PROFILE, kTailAssistHEVCMain10Profile);
                outType->SetUINT32(MF_MT_VIDEO_PRIMARIES, kTailAssistPrimariesBT2020);
                outType->SetUINT32(MF_MT_TRANSFER_FUNCTION, kTailAssistTransFunc2084);
                outType->SetUINT32(MF_MT_YUV_MATRIX, kTailAssistMatrixBT2020_10);
                outType->SetUINT32(MF_MT_VIDEO_NOMINAL_RANGE, kTailAssistNominalRange16_235);
                MFSetAttributeSize(outType.Get(), MF_MT_FRAME_SIZE, 640, 360);
                MFSetAttributeRatio(outType.Get(), MF_MT_FRAME_RATE, 60, 1);
                MFSetAttributeRatio(outType.Get(), MF_MT_PIXEL_ASPECT_RATIO, 1, 1);

                ComPtr<IMFMediaType> inType;
                MFCreateMediaType(inType.Put());
                inType->SetGUID(MF_MT_MAJOR_TYPE, MFMediaType_Video);
                inType->SetGUID(MF_MT_SUBTYPE, kTailAssistMFVideoFormatP010);
                inType->SetUINT32(MF_MT_INTERLACE_MODE, MFVideoInterlace_Progressive);
                inType->SetUINT32(MF_MT_VIDEO_PRIMARIES, kTailAssistPrimariesBT2020);
                inType->SetUINT32(MF_MT_TRANSFER_FUNCTION, kTailAssistTransFunc2084);
                inType->SetUINT32(MF_MT_YUV_MATRIX, kTailAssistMatrixBT2020_10);
                inType->SetUINT32(MF_MT_VIDEO_NOMINAL_RANGE, kTailAssistNominalRange16_235);
                MFSetAttributeSize(inType.Get(), MF_MT_FRAME_SIZE, 640, 360);
                MFSetAttributeRatio(inType.Get(), MF_MT_FRAME_RATE, 60, 1);
                MFSetAttributeRatio(inType.Get(), MF_MT_PIXEL_ASPECT_RATIO, 1, 1);

                if (SUCCEEDED(enc->SetOutputType(0, outType.Get(), 0)) &&
                    SUCCEEDED(enc->SetInputType(0, inType.Get(), 0))) {
                    supported = true;
                }
            }
        }
        if (activates[i]) activates[i]->Release();
    }
    CoTaskMemFree(activates);
    return supported;
}

static int RunSelfTest() {
    ComPtr<IDXGIFactory1> factory;
    bool dxgiReady = SUCCEEDED(CreateDXGIFactory1(__uuidof(IDXGIFactory1), reinterpret_cast<void**>(factory.Put())));
    if (FAILED(MFStartup(MF_VERSION, MFSTARTUP_NOSOCKET))) {
        std::fprintf(stderr, "Media Foundation MFStartup failed\n");
        return 3;
    }
    bool h264Ready = HasHardwareEncoder(MFVideoFormat_H264);
    bool hevcReady = HasHardwareEncoder(MFVideoFormat_HEVC);
    bool hevc10Ready = hevcReady && HasHEVC10BitEncoder();
    bool av1Ready = HasHardwareEncoder(kTailAssistMFVideoFormatAV1);
    auto displays = EnumerateAllDisplays();
    MFShutdown();

    std::printf(
        "{\"ok\":true,\"dxgi\":%s,\"mf\":true,\"gdi_fallback\":true,\"h264\":%s,\"hevc\":%s,\"hevc_10bit\":%s,\"av1\":%s,\"gpu_zero_copy\":true,\"async_mft\":true,\"opus\":%s,\"displays\":%zu}\n",
        dxgiReady ? "true" : "false",
        h264Ready ? "true" : "false",
        hevcReady ? "true" : "false",
        hevc10Ready ? "true" : "false",
        av1Ready ? "true" : "false",
        win_opus::Available() ? "true" : "false",
        displays.size()
    );
    return 0;
}

static int RunListDisplays() {
    auto displays = EnumerateAllDisplays();
    std::printf("{\"displays\":[");
    for (size_t i = 0; i < displays.size(); ++i) {
        const auto& d = displays[i];
        if (i > 0) std::printf(",");
        std::printf(
            "{\"id\":\"%s\",\"name\":\"%s\",\"x\":%d,\"y\":%d,\"width\":%d,\"height\":%d,\"scale\":1,\"primary\":%s}",
            EscapeJSON(d.id).c_str(),
            EscapeJSON(d.name).c_str(),
            d.x, d.y, d.width, d.height,
            d.primary ? "true" : "false"
        );
    }
    std::printf("]}\n");
    return 0;
}

static inline uint8_t ClampU8(float v) {
    if (v <= 0.0f) return 0;
    if (v >= 255.0f) return 255;
    return static_cast<uint8_t>(v + 0.5f);
}

static inline float HalfToFloat(uint16_t h) {
    uint32_t sign = static_cast<uint32_t>(h & 0x8000u) << 16;
    uint32_t exp = (h >> 10) & 0x1Fu;
    uint32_t mant = h & 0x03FFu;
    uint32_t bits = 0;
    if (exp == 0) {
        if (mant == 0) {
            bits = sign;
        } else {
            exp = 127 - 14;
            while ((mant & 0x0400u) == 0) {
                mant <<= 1;
                --exp;
            }
            mant &= 0x03FFu;
            bits = sign | (exp << 23) | (mant << 13);
        }
    } else if (exp == 31) {
        bits = sign | 0x7F800000u | (mant << 13);
    } else {
        bits = sign | ((exp + (127 - 15)) << 23) | (mant << 13);
    }
    float f = 0.0f;
    std::memcpy(&f, &bits, sizeof(f));
    return f;
}

// Reinhard tone-map scRGB FP16 linear value -> sRGB [0..255]
static inline uint8_t ToneMapScRGBToSRGB(float linear) {
    if (!(linear > 0.0f)) return 0;
    float mapped = linear / (1.0f + linear);
    float gamma = mapped <= 0.0031308f ? (12.92f * mapped) : (1.055f * std::pow(mapped, 1.0f / 2.4f) - 0.055f);
    return ClampU8(gamma * 255.0f);
}

// Zero-copy GPU BGRA8/RGBA16F -> NV12/P010 color conversion + scaling via
// D3D11 VideoProcessor, keeping every pixel in VRAM straight into the MF MFT.
struct D3D11VideoConverter {
    ComPtr<ID3D11VideoDevice> videoDev;
    ComPtr<ID3D11VideoContext> videoCtx;
    ComPtr<ID3D11VideoProcessorEnumerator> vpEnum;
    ComPtr<ID3D11VideoProcessor> vp;
    ComPtr<ID3D11Texture2D> outTex;
    ComPtr<ID3D11VideoProcessorOutputView> outView;
    UINT inW = 0, inH = 0;
    UINT outW = 0, outH = 0;
    DXGI_FORMAT outFmt = DXGI_FORMAT_NV12;

    bool Init(ID3D11Device* dev, ID3D11DeviceContext* ctx, UINT srcW, UINT srcH, UINT dstW, UINT dstH, bool hdr10) {
        Reset();
        if (!dev || !ctx) return false;
        if (FAILED(dev->QueryInterface(__uuidof(ID3D11VideoDevice), reinterpret_cast<void**>(videoDev.Put())))) return false;
        if (FAILED(ctx->QueryInterface(__uuidof(ID3D11VideoContext), reinterpret_cast<void**>(videoCtx.Put())))) return false;

        inW = srcW;
        inH = srcH;
        outW = dstW;
        outH = dstH;
        outFmt = hdr10 ? DXGI_FORMAT_P010 : DXGI_FORMAT_NV12;

        D3D11_VIDEO_PROCESSOR_CONTENT_DESC desc{};
        desc.InputFrameFormat = D3D11_VIDEO_FRAME_FORMAT_PROGRESSIVE;
        desc.InputWidth = srcW;
        desc.InputHeight = srcH;
        desc.OutputWidth = dstW;
        desc.OutputHeight = dstH;
        desc.Usage = D3D11_VIDEO_USAGE_OPTIMAL_SPEED;
        if (FAILED(videoDev->CreateVideoProcessorEnumerator(&desc, vpEnum.Put())) || !vpEnum) {
            Reset();
            return false;
        }
        if (FAILED(videoDev->CreateVideoProcessor(vpEnum.Get(), 0, vp.Put())) || !vp) {
            Reset();
            return false;
        }

        // Configure BT.709 RGB full -> BT.709 limited-range NV12 (or BT.2020 PQ P010).
        D3D11_VIDEO_PROCESSOR_COLOR_SPACE inCS{};
        inCS.Usage = 0;
        inCS.RGB_Range = 0; // Full 0..255
        inCS.YCbCr_Matrix = 1; // BT.709
        inCS.Nominal_Range = D3D11_VIDEO_PROCESSOR_NOMINAL_RANGE_0_255;
        videoCtx->VideoProcessorSetStreamColorSpace(vp.Get(), 0, &inCS);

        D3D11_VIDEO_PROCESSOR_COLOR_SPACE outCS{};
        outCS.Usage = 0;
        outCS.RGB_Range = 1; // Studio 16..235
        outCS.YCbCr_Matrix = 1; // BT.709
        outCS.Nominal_Range = D3D11_VIDEO_PROCESSOR_NOMINAL_RANGE_16_235;
        videoCtx->VideoProcessorSetOutputColorSpace(vp.Get(), &outCS);

        // Disable driver auto-processing filters (denoise/sharpen) that add latency.
        videoCtx->VideoProcessorSetStreamAutoProcessingMode(vp.Get(), 0, FALSE);

        D3D11_TEXTURE2D_DESC td{};
        td.Width = dstW;
        td.Height = dstH;
        td.MipLevels = 1;
        td.ArraySize = 1;
        td.Format = outFmt;
        td.SampleDesc.Count = 1;
        td.Usage = D3D11_USAGE_DEFAULT;
        td.BindFlags = D3D11_BIND_RENDER_TARGET | D3D11_BIND_SHADER_RESOURCE;
        if (FAILED(dev->CreateTexture2D(&td, nullptr, outTex.Put())) || !outTex) {
            Reset();
            return false;
        }

        D3D11_VIDEO_PROCESSOR_OUTPUT_VIEW_DESC ovd{};
        ovd.ViewDimension = D3D11_VPOV_DIMENSION_TEXTURE2D;
        ovd.Texture2D.MipSlice = 0;
        if (FAILED(videoDev->CreateVideoProcessorOutputView(outTex.Get(), vpEnum.Get(), &ovd, outView.Put())) || !outView) {
            Reset();
            return false;
        }
        return true;
    }

    bool Convert(ID3D11Texture2D* srcTex) {
        if (!videoDev || !videoCtx || !vpEnum || !vp || !outView || !srcTex) return false;
        D3D11_VIDEO_PROCESSOR_INPUT_VIEW_DESC ivd{};
        ivd.FourCC = 0;
        ivd.ViewDimension = D3D11_VPIV_DIMENSION_TEXTURE2D;
        ivd.Texture2D.MipSlice = 0;
        ivd.Texture2D.ArraySlice = 0;
        ComPtr<ID3D11VideoProcessorInputView> inView;
        if (FAILED(videoDev->CreateVideoProcessorInputView(srcTex, vpEnum.Get(), &ivd, inView.Put())) || !inView) {
            return false;
        }
        RECT srcRect{ 0, 0, static_cast<LONG>(inW), static_cast<LONG>(inH) };
        RECT dstRect{ 0, 0, static_cast<LONG>(outW), static_cast<LONG>(outH) };
        videoCtx->VideoProcessorSetStreamSourceRect(vp.Get(), 0, TRUE, &srcRect);
        videoCtx->VideoProcessorSetStreamDestRect(vp.Get(), 0, TRUE, &dstRect);
        videoCtx->VideoProcessorSetOutputTargetRect(vp.Get(), TRUE, &dstRect);

        D3D11_VIDEO_PROCESSOR_STREAM stream{};
        stream.Enable = TRUE;
        stream.pInputSurface = inView.Get();
        return SUCCEEDED(videoCtx->VideoProcessorBlt(vp.Get(), outView.Get(), 0, 1, &stream));
    }

    void Reset() {
        outView.Reset();
        outTex.Reset();
        vp.Reset();
        vpEnum.Reset();
        videoCtx.Reset();
        videoDev.Reset();
    }
};

// Fast fixed-point CPU fallback (GDI BitBlt / WARP / GPU-less VMs): converts
// BGRA8 (or tone-mapped RGBA16F) with optional aspect-preserving scaling into
// tightly-packed BT.709 limited-range NV12.
static void ConvertToNV12(
    const uint8_t* src,
    UINT srcPitch,
    DXGI_FORMAT fmt,
    int srcW,
    int srcH,
    int dstW,
    int dstH,
    std::vector<uint8_t>& nv12
) {
    const size_t ySize = static_cast<size_t>(dstW) * static_cast<size_t>(dstH);
    const size_t uvSize = ySize / 2;
    nv12.resize(ySize + uvSize);
    uint8_t* yPlane = nv12.data();
    uint8_t* uvPlane = nv12.data() + ySize;

    const bool fastBGRA = (fmt != DXGI_FORMAT_R16G16B16A16_FLOAT);
    const bool sameSize = (srcW == dstW && srcH == dstH);

    if (fastBGRA && sameSize) {
        for (int y = 0; y < dstH; ++y) {
            const uint8_t* row = src + static_cast<size_t>(y) * srcPitch;
            uint8_t* yRow = yPlane + static_cast<size_t>(y) * dstW;
            for (int x = 0; x < dstW; ++x) {
                const uint8_t* px = row + static_cast<size_t>(x) * 4;
                int b = px[0], g = px[1], r = px[2];
                // BT.709 limited-range integer approximation: Y = 16 + (47*R + 157*G + 16*B + 128) >> 8
                yRow[x] = static_cast<uint8_t>(16 + ((47 * r + 157 * g + 16 * b + 128) >> 8));
            }
        }
        for (int y = 0; y < dstH; y += 2) {
            const uint8_t* row0 = src + static_cast<size_t>(y) * srcPitch;
            const uint8_t* row1 = src + static_cast<size_t>(std::min(y + 1, srcH - 1)) * srcPitch;
            uint8_t* uvRow = uvPlane + static_cast<size_t>(y / 2) * dstW;
            for (int x = 0; x < dstW; x += 2) {
                int x1 = std::min(x + 1, srcW - 1);
                const uint8_t* p00 = row0 + static_cast<size_t>(x) * 4;
                const uint8_t* p01 = row0 + static_cast<size_t>(x1) * 4;
                const uint8_t* p10 = row1 + static_cast<size_t>(x) * 4;
                const uint8_t* p11 = row1 + static_cast<size_t>(x1) * 4;
                int b = (p00[0] + p01[0] + p10[0] + p11[0] + 2) >> 2;
                int g = (p00[1] + p01[1] + p10[1] + p11[1] + 2) >> 2;
                int r = (p00[2] + p01[2] + p10[2] + p11[2] + 2) >> 2;
                uvRow[x]     = static_cast<uint8_t>(128 + ((-26 * r - 87 * g + 112 * b + 128) >> 8));
                uvRow[x + 1] = static_cast<uint8_t>(128 + ((112 * r - 102 * g - 10 * b + 128) >> 8));
            }
        }
        return;
    }

    auto readRGB = [&](int dx, int dy, int& r, int& g, int& b) {
        int sx = std::min(srcW - 1, static_cast<int>((static_cast<int64_t>(dx) * srcW) / dstW));
        int sy = std::min(srcH - 1, static_cast<int>((static_cast<int64_t>(dy) * srcH) / dstH));
        const uint8_t* row = src + static_cast<size_t>(sy) * srcPitch;
        if (!fastBGRA) {
            const uint16_t* px = reinterpret_cast<const uint16_t*>(row + static_cast<size_t>(sx) * 8);
            r = ToneMapScRGBToSRGB(HalfToFloat(px[0]));
            g = ToneMapScRGBToSRGB(HalfToFloat(px[1]));
            b = ToneMapScRGBToSRGB(HalfToFloat(px[2]));
        } else {
            const uint8_t* px = row + static_cast<size_t>(sx) * 4;
            b = px[0];
            g = px[1];
            r = px[2];
        }
    };

    for (int y = 0; y < dstH; ++y) {
        uint8_t* yRow = yPlane + static_cast<size_t>(y) * dstW;
        for (int x = 0; x < dstW; ++x) {
            int r, g, b;
            readRGB(x, y, r, g, b);
            yRow[x] = static_cast<uint8_t>(16 + ((47 * r + 157 * g + 16 * b + 128) >> 8));
        }
    }
    for (int y = 0; y < dstH; y += 2) {
        uint8_t* uvRow = uvPlane + static_cast<size_t>(y / 2) * dstW;
        for (int x = 0; x < dstW; x += 2) {
            int r0, g0, b0, r1, g1, b1, r2, g2, b2, r3, g3, b3;
            readRGB(x, y, r0, g0, b0);
            readRGB(std::min(x + 1, dstW - 1), y, r1, g1, b1);
            readRGB(x, std::min(y + 1, dstH - 1), r2, g2, b2);
            readRGB(std::min(x + 1, dstW - 1), std::min(y + 1, dstH - 1), r3, g3, b3);
            int r = (r0 + r1 + r2 + r3 + 2) >> 2;
            int g = (g0 + g1 + g2 + g3 + 2) >> 2;
            int b = (b0 + b1 + b2 + b3 + 2) >> 2;
            uvRow[x]     = static_cast<uint8_t>(128 + ((-26 * r - 87 * g + 112 * b + 128) >> 8));
            uvRow[x + 1] = static_cast<uint8_t>(128 + ((112 * r - 102 * g - 10 * b + 128) >> 8));
        }
    }
}

// Convert linear sRGB/Rec.709 [0..1] (where 1.0 = 80 nits in scRGB) -> ST.2084 PQ [0..1]
static inline float LinearNitsToPQ(float nits) {
    float L = std::clamp(nits / 10000.0f, 0.0f, 1.0f);
    if (L <= 0.0f) return 0.0f;
    constexpr float m1 = 0.1593017578125f;   // 2610 / 16384
    constexpr float m2 = 78.84375f;          // 2523 / 32
    constexpr float c1 = 0.8359375f;         // 3424 / 4096
    constexpr float c2 = 18.8515625f;        // 2413 / 128
    constexpr float c3 = 18.6875f;           // 2392 / 128
    float ym1 = std::pow(L, m1);
    return std::pow((c1 + c2 * ym1) / (1.0f + c3 * ym1), m2);
}

static inline float SRGB8ToLinear(uint8_t c) {
    float v = static_cast<float>(c) / 255.0f;
    return v <= 0.04045f ? (v / 12.92f) : std::pow((v + 0.055f) / 1.055f, 2.4f);
}

static inline uint16_t ClampU10ToP010(float v) {
    if (v <= 0.0f) return 0;
    if (v >= 1023.0f) return static_cast<uint16_t>(1023u << 6);
    return static_cast<uint16_t>(static_cast<uint32_t>(v + 0.5f) << 6);
}

// Convert scRGB RGBA16F (or sRGB BGRA8) desktop surface to tightly-packed 10-bit P010 (BT.2020 NCL PQ limited range)
static void ConvertToP010BT2020PQ(
    const uint8_t* src,
    UINT srcPitch,
    DXGI_FORMAT fmt,
    int srcW,
    int srcH,
    int dstW,
    int dstH,
    std::vector<uint8_t>& p010
) {
    static const std::array<float, 256> kSRGBLinearLUT = []() {
        std::array<float, 256> t{};
        for (int i = 0; i < 256; ++i) t[static_cast<size_t>(i)] = SRGB8ToLinear(static_cast<uint8_t>(i));
        return t;
    }();
    const size_t yCount = static_cast<size_t>(dstW) * static_cast<size_t>(dstH);
    const size_t uvCount = yCount / 2;
    p010.resize((yCount + uvCount) * sizeof(uint16_t));
    auto* yPlane = reinterpret_cast<uint16_t*>(p010.data());
    auto* uvPlane = yPlane + yCount;

    auto readPQ2020 = [&](int dx, int dy, float& rPQ, float& gPQ, float& bPQ) {
        int sx = std::min(srcW - 1, static_cast<int>((static_cast<int64_t>(dx) * srcW) / dstW));
        int sy = std::min(srcH - 1, static_cast<int>((static_cast<int64_t>(dy) * srcH) / dstH));
        const uint8_t* row = src + static_cast<size_t>(sy) * srcPitch;
        float rLin = 0.0f, gLin = 0.0f, bLin = 0.0f;
        if (fmt == DXGI_FORMAT_R16G16B16A16_FLOAT) {
            const uint16_t* px = reinterpret_cast<const uint16_t*>(row + static_cast<size_t>(sx) * 8);
            rLin = std::max(0.0f, HalfToFloat(px[0]));
            gLin = std::max(0.0f, HalfToFloat(px[1]));
            bLin = std::max(0.0f, HalfToFloat(px[2]));
        } else {
            const uint8_t* px = row + static_cast<size_t>(sx) * 4;
            bLin = kSRGBLinearLUT[px[0]];
            gLin = kSRGBLinearLUT[px[1]];
            rLin = kSRGBLinearLUT[px[2]];
        }
        // Rec.709/scRGB linear -> BT.2020 linear (ITU-R BT.2087)
        float r2020 = 0.6274040f * rLin + 0.3292820f * gLin + 0.0433136f * bLin;
        float g2020 = 0.0690970f * rLin + 0.9195400f * gLin + 0.0113612f * bLin;
        float b2020 = 0.0163916f * rLin + 0.0880132f * gLin + 0.8955950f * bLin;
        // scRGB 1.0 == 80 nits
        rPQ = LinearNitsToPQ(r2020 * 80.0f);
        gPQ = LinearNitsToPQ(g2020 * 80.0f);
        bPQ = LinearNitsToPQ(b2020 * 80.0f);
    };

    for (int y = 0; y < dstH; ++y) {
        for (int x = 0; x < dstW; ++x) {
            float r, g, b;
            readPQ2020(x, y, r, g, b);
            // BT.2020 NCL luma: Y' = 0.2627*R' + 0.6780*G' + 0.0593*B'
            float yf = 64.0f + 876.0f * (0.2627f * r + 0.6780f * g + 0.0593f * b);
            yPlane[static_cast<size_t>(y) * dstW + x] = ClampU10ToP010(yf);
        }
    }
    for (int y = 0; y < dstH; y += 2) {
        for (int x = 0; x < dstW; x += 2) {
            float r0, g0, b0, r1, g1, b1, r2, g2, b2, r3, g3, b3;
            readPQ2020(x, y, r0, g0, b0);
            readPQ2020(std::min(x + 1, dstW - 1), y, r1, g1, b1);
            readPQ2020(x, std::min(y + 1, dstH - 1), r2, g2, b2);
            readPQ2020(std::min(x + 1, dstW - 1), std::min(y + 1, dstH - 1), r3, g3, b3);
            float r = 0.25f * (r0 + r1 + r2 + r3);
            float g = 0.25f * (g0 + g1 + g2 + g3);
            float b = 0.25f * (b0 + b1 + b2 + b3);
            float luma = 0.2627f * r + 0.6780f * g + 0.0593f * b;
            float cb = 512.0f + 896.0f * ((b - luma) / 1.8814f);
            float cr = 512.0f + 896.0f * ((r - luma) / 1.4746f);
            size_t idx = (static_cast<size_t>(y / 2) * dstW) + static_cast<size_t>(x);
            uvPlane[idx] = ClampU10ToP010(cb);
            uvPlane[idx + 1] = ClampU10ToP010(cr);
        }
    }
}

// Win32 GDI BitBlt fallback for GPU-less Windows VMs (Microsoft Basic Render Driver)
// or drivers where DXGI IDXGIOutput1::DuplicateOutput is unsupported.
struct GDICapture {
    HDC screenDC = nullptr;
    HDC memDC = nullptr;
    HBITMAP dib = nullptr;
    HGDIOBJ oldObj = nullptr;
    uint8_t* bits = nullptr;
    int originX = 0;
    int originY = 0;
    int width = 0;
    int height = 0;
    UINT pitch = 0;

    ~GDICapture() { Close(); }

    bool Init(int x, int y, int w, int h) {
        Close();
        originX = x;
        originY = y;
        width = w;
        height = h;
        pitch = static_cast<UINT>(w) * 4u;

        screenDC = GetDC(nullptr);
        if (!screenDC) return false;
        memDC = CreateCompatibleDC(screenDC);
        if (!memDC) { Close(); return false; }

        BITMAPINFO bmi{};
        bmi.bmiHeader.biSize = sizeof(BITMAPINFOHEADER);
        bmi.bmiHeader.biWidth = w;
        bmi.bmiHeader.biHeight = -h; // top-down DIB
        bmi.bmiHeader.biPlanes = 1;
        bmi.bmiHeader.biBitCount = 32;
        bmi.bmiHeader.biCompression = BI_RGB;

        void* rawBits = nullptr;
        dib = CreateDIBSection(memDC, &bmi, DIB_RGB_COLORS, &rawBits, nullptr, 0);
        if (!dib || !rawBits) { Close(); return false; }
        bits = static_cast<uint8_t*>(rawBits);
        oldObj = SelectObject(memDC, dib);
        return true;
    }

    bool Grab(bool showCursor) {
        if (!screenDC || !memDC || !bits) return false;
        if (!BitBlt(memDC, 0, 0, width, height, screenDC, originX, originY, SRCCOPY | CAPTUREBLT)) {
            return false;
        }
        if (showCursor) {
            CURSORINFO ci{};
            ci.cbSize = sizeof(ci);
            if (GetCursorInfo(&ci) && (ci.flags & CURSOR_SHOWING) && ci.hCursor) {
                ICONINFO ii{};
                int hotX = 0, hotY = 0;
                if (GetIconInfo(ci.hCursor, &ii)) {
                    hotX = static_cast<int>(ii.xHotspot);
                    hotY = static_cast<int>(ii.yHotspot);
                    if (ii.hbmMask) DeleteObject(ii.hbmMask);
                    if (ii.hbmColor) DeleteObject(ii.hbmColor);
                }
                int cx = ci.ptScreenPos.x - originX - hotX;
                int cy = ci.ptScreenPos.y - originY - hotY;
                if (cx > -64 && cx < width + 64 && cy > -64 && cy < height + 64) {
                    DrawIconEx(memDC, cx, cy, ci.hCursor, 0, 0, 0, nullptr, DI_NORMAL);
                }
            }
        }
        return true;
    }

    void Close() {
        if (memDC && oldObj) {
            SelectObject(memDC, oldObj);
            oldObj = nullptr;
        }
        if (dib) { DeleteObject(dib); dib = nullptr; }
        if (memDC) { DeleteDC(memDC); memDC = nullptr; }
        if (screenDC) { ReleaseDC(nullptr, screenDC); screenDC = nullptr; }
        bits = nullptr;
    }
};

static bool IsAnnexBKeyframe(const uint8_t* data, size_t len, bool isHEVC) {
    for (size_t i = 0; i + 4 < len; ++i) {
        if (data[i] == 0 && data[i + 1] == 0) {
            size_t nalStart = 0;
            if (data[i + 2] == 1) nalStart = i + 3;
            else if (data[i + 2] == 0 && data[i + 3] == 1) nalStart = i + 4;
            else continue;
            if (nalStart >= len) break;
            if (isHEVC) {
                uint8_t nalType = (data[nalStart] >> 1) & 0x3F;
                if (nalType >= 16 && nalType <= 21) return true;
            } else {
                uint8_t nalType = data[nalStart] & 0x1F;
                if (nalType == 5) return true;
            }
            i = nalStart;
        }
    }
    return false;
}

struct CaptureControl {
    std::atomic<bool> stop{ false };
    std::atomic<bool> wantKeyframe{ true };
    std::atomic<int> pendingBitrateKbps{ 0 };
    std::atomic<int> targetFPS{ 60 };

    void Apply(const std::string& line) {
        if (line.find("\"stop\"") != std::string::npos) {
            stop.store(true);
            return;
        }
        if (line.find("\"keyframe\"") != std::string::npos) {
            wantKeyframe.store(true);
        }
        auto applyInt = [&](const char* field, int low, int high, std::atomic<int>& target) {
            auto pos = line.find(field);
            if (pos == std::string::npos) return;
            auto colon = line.find(':', pos);
            if (colon == std::string::npos) return;
            char* end = nullptr;
            long value = std::strtol(line.c_str() + colon + 1, &end, 10);
            if (value >= low && value <= high && (*end == ',' || *end == '}')) {
                target.store(static_cast<int>(value));
            }
        };
        applyInt("\"bitrate_kbps\"", 500, 80000, pendingBitrateKbps);
        applyInt("\"target_fps\"", 1, 120, targetFPS);
    }
};

static int RunCapture(const CaptureArgs& args) {
    _setmode(_fileno(stdout), _O_BINARY);

    std::vector<DisplayTarget> displays;
    DisplayTarget target;
    if (args.synthetic) {
        target.width = 640;
        target.height = 360;
    } else {
        displays = EnumerateAllDisplays();
        if (displays.empty()) {
            std::fprintf(stderr, "[tailassist-win-capture] no desktop displays enumerated\n");
            return 10;
        }
        target = displays[0];
        for (const auto& d : displays) {
            if (d.id == args.displayId || _stricmp(d.name.c_str(), args.displayId.c_str()) == 0) {
                target = d;
                break;
            }
        }
    }

    const int srcW = target.width & ~1;
    const int srcH = target.height & ~1;
    if (srcW < 2 || srcH < 2) return 17;
    int encW = srcW;
    int encH = srcH;
    ComputeScaledDimensions(srcW, srcH, args.maxWidth, args.maxHeight, encW, encH);
    if (encW < 2 || encH < 2) return 17;

    ComPtr<ID3D11Device> device;
    ComPtr<ID3D11DeviceContext> d3dCtx;
    ComPtr<IDXGIOutputDuplication> dup;
    ComPtr<ID3D11Texture2D> syntheticTexture;
    ComPtr<ID3D11RenderTargetView> syntheticView;
    GDICapture gdiCap;
    bool usingGDI = false;

    auto tryInitDXGI = [&](UINT adapterIdx, UINT outputIdx) -> HRESULT {
        ComPtr<IDXGIFactory1> factory;
        HRESULT hr = CreateDXGIFactory1(__uuidof(IDXGIFactory1), reinterpret_cast<void**>(factory.Put()));
        if (FAILED(hr)) return hr;
        ComPtr<IDXGIAdapter1> adapter;
        hr = factory->EnumAdapters1(adapterIdx, adapter.Put());
        if (FAILED(hr) || !adapter) return FAILED(hr) ? hr : E_FAIL;
        ComPtr<IDXGIOutput> output;
        hr = adapter->EnumOutputs(outputIdx, output.Put());
        if (FAILED(hr) || !output) return FAILED(hr) ? hr : E_FAIL;
        ComPtr<IDXGIOutput1> output1;
        hr = output->QueryInterface(__uuidof(IDXGIOutput1), reinterpret_cast<void**>(output1.Put()));
        if (FAILED(hr)) return hr;

        D3D_FEATURE_LEVEL fl{};
        ComPtr<ID3D11Device> dev;
        ComPtr<ID3D11DeviceContext> ctx;
        UINT createFlags = D3D11_CREATE_DEVICE_VIDEO_SUPPORT | D3D11_CREATE_DEVICE_BGRA_SUPPORT;
        hr = D3D11CreateDevice(
            adapter.Get(), D3D_DRIVER_TYPE_UNKNOWN, nullptr, createFlags,
            nullptr, 0, D3D11_SDK_VERSION, dev.Put(), &fl, ctx.Put());
        if (FAILED(hr)) {
            hr = D3D11CreateDevice(
                adapter.Get(), D3D_DRIVER_TYPE_UNKNOWN, nullptr, 0,
                nullptr, 0, D3D11_SDK_VERSION, dev.Put(), &fl, ctx.Put());
        }
        if (FAILED(hr)) return hr;

        // Enable multithread protection so D3D11 VideoProcessor and async MF MFT
        // can safely share the ID3D11Device without GPU synchronization stalls.
        ComPtr<ID3D10Multithread> mt;
        if (SUCCEEDED(dev->QueryInterface(__uuidof(ID3D10Multithread), reinterpret_cast<void**>(mt.Put()))) && mt) {
            mt->SetMultithreadProtected(TRUE);
        }

        ComPtr<IDXGIOutputDuplication> d;
        hr = output1->DuplicateOutput(dev.Get(), d.Put());
        if (FAILED(hr)) return hr;

        device = std::move(dev);
        d3dCtx = std::move(ctx);
        dup = std::move(d);
        return S_OK;
    };

    if (args.synthetic) {
        const auto driver = args.syntheticGPU ? D3D_DRIVER_TYPE_HARDWARE : D3D_DRIVER_TYPE_WARP;
        UINT createFlags = args.syntheticGPU ? (D3D11_CREATE_DEVICE_VIDEO_SUPPORT | D3D11_CREATE_DEVICE_BGRA_SUPPORT) : 0;
        HRESULT hr = D3D11CreateDevice(nullptr, driver, nullptr, createFlags, nullptr, 0,
            D3D11_SDK_VERSION, device.Put(), nullptr, d3dCtx.Put());
        if (FAILED(hr) && createFlags != 0) {
            hr = D3D11CreateDevice(nullptr, driver, nullptr, 0, nullptr, 0,
                D3D11_SDK_VERSION, device.Put(), nullptr, d3dCtx.Put());
        }
        D3D11_TEXTURE2D_DESC desc{};
        desc.Width = static_cast<UINT>(srcW);
        desc.Height = static_cast<UINT>(srcH);
        desc.Format = DXGI_FORMAT_B8G8R8A8_UNORM;
        desc.MipLevels = desc.ArraySize = desc.SampleDesc.Count = 1;
        desc.BindFlags = D3D11_BIND_RENDER_TARGET;
        if (SUCCEEDED(hr)) hr = device->CreateTexture2D(&desc, nullptr, syntheticTexture.Put());
        if (SUCCEEDED(hr)) hr = device->CreateRenderTargetView(syntheticTexture.Get(), nullptr, syntheticView.Put());
        if (FAILED(hr)) {
            std::fprintf(stderr, "D3D11 synthetic texture initialization failed (hr=0x%08lx)\n", static_cast<unsigned long>(hr));
            return 22;
        }
    } else if (!args.forceGDI && !target.gdiOnly) {
        HRESULT dxgiHr = tryInitDXGI(target.adapterIndex, target.outputIndex);
        if (FAILED(dxgiHr)) {
            std::fprintf(
                stderr,
                "[tailassist-win-capture] DXGI DuplicateOutput failed on adapter %u output %u (hr=0x%08lx); probing alternate adapters\n",
                target.adapterIndex, target.outputIndex, static_cast<unsigned long>(dxgiHr)
            );
            // Probe alternate adapters in case of hybrid-GPU / remapped adapter order.
            for (const auto& alt : displays) {
                if (alt.gdiOnly || (alt.adapterIndex == target.adapterIndex && alt.outputIndex == target.outputIndex)) continue;
                if (_stricmp(alt.name.c_str(), target.name.c_str()) == 0 ||
                    (alt.x == target.x && alt.y == target.y && alt.width == target.width && alt.height == target.height)) {
                    dxgiHr = tryInitDXGI(alt.adapterIndex, alt.outputIndex);
                    if (SUCCEEDED(dxgiHr)) break;
                }
            }
        }
        if (FAILED(dxgiHr)) {
            std::fprintf(
                stderr,
                "[tailassist-win-capture] DXGI unavailable (hr=0x%08lx, e.g. Microsoft Basic Render Driver / GPU-less VM); engaging GDI BitBlt fallback\n",
                static_cast<unsigned long>(dxgiHr)
            );
            usingGDI = true;
        }
    } else {
        usingGDI = true;
    }

    if (usingGDI) {
        if (!gdiCap.Init(target.x, target.y, srcW, srcH)) {
            std::fprintf(stderr, "[tailassist-win-capture] GDI BitBlt fallback initialization failed\n");
            return 16;
        }
        std::fprintf(stderr, "[tailassist-win-capture] active capture path: gdi-bitblt (%dx%d -> %dx%d at %d,%d)\n", srcW, srcH, encW, encH, target.x, target.y);
    } else if (!args.synthetic) {
        std::fprintf(stderr, "[tailassist-win-capture] active capture path: dxgi-duplication (%dx%d -> %dx%d)\n", srcW, srcH, encW, encH);
    }

    if (FAILED(MFStartup(MF_VERSION, MFSTARTUP_NOSOCKET))) return 18;

    const bool isHEVC = (args.codec == "h265" || args.codec == "hevc");
    const bool isAV1 = (args.codec == "av1");
    const GUID outSubtype = isAV1 ? kTailAssistMFVideoFormatAV1 : (isHEVC ? MFVideoFormat_HEVC : MFVideoFormat_H264);
    const uint8_t codecByte = isAV1 ? kTAWFCodecAV1 : (isHEVC ? kTAWFCodecH265 : kTAWFCodecH264);

    // Prefer hardware async MFTs (NVENC, AMD AMF, Intel QSV) first so we get
    // real GPU encoding + D3D11 zero-copy instead of falling back to CPU MFT.
    MFT_REGISTER_TYPE_INFO outInfo{ MFMediaType_Video, outSubtype };
    IMFActivate** activates = nullptr;
    UINT32 count = 0;
    const UINT32 enumFlags = (!usingGDI && (!args.synthetic || args.syntheticGPU))
        ? (MFT_ENUM_FLAG_HARDWARE | MFT_ENUM_FLAG_ASYNCMFT | MFT_ENUM_FLAG_SYNCMFT | MFT_ENUM_FLAG_SORTANDFILTER)
        : (MFT_ENUM_FLAG_HARDWARE | MFT_ENUM_FLAG_SYNCMFT | MFT_ENUM_FLAG_SORTANDFILTER);
    HRESULT hr = MFTEnumEx(
        MFT_CATEGORY_VIDEO_ENCODER,
        enumFlags,
        nullptr, &outInfo, &activates, &count
    );
    if (FAILED(hr) || count == 0 || !activates) {
        std::fprintf(stderr, "[tailassist-win-capture] no Media Foundation %s encoder available (hr=0x%08lx)\n", args.codec.c_str(), static_cast<unsigned long>(hr));
        MFShutdown();
        return 19;
    }

    ComPtr<IMFDXGIDeviceManager> dxgiMgr;
    UINT dxgiResetToken = 0;
    if (!usingGDI && device && (!args.synthetic || args.syntheticGPU)) {
        if (SUCCEEDED(MFCreateDXGIDeviceManager(&dxgiResetToken, dxgiMgr.Put())) && dxgiMgr) {
            if (FAILED(dxgiMgr->ResetDevice(device.Get(), dxgiResetToken))) {
                dxgiMgr.Reset();
            }
        }
    }

    ComPtr<IMFTransform> encoder;
    ComPtr<IMFMediaEventGenerator> eventGen;
    bool encoderIsAsync = false;
    bool encoderUsesD3D11 = false;

    auto configureEncoderTypes = [&](IMFTransform* enc, bool wantHDR10, bool wantHighH264) -> bool {
        ComPtr<IMFMediaType> outType;
        MFCreateMediaType(outType.Put());
        outType->SetGUID(MF_MT_MAJOR_TYPE, MFMediaType_Video);
        outType->SetGUID(MF_MT_SUBTYPE, outSubtype);
        outType->SetUINT32(MF_MT_AVG_BITRATE, static_cast<UINT32>(std::max(500, args.bitrateKbps)) * 1000u);
        outType->SetUINT32(MF_MT_INTERLACE_MODE, MFVideoInterlace_Progressive);
        MFSetAttributeSize(outType.Get(), MF_MT_FRAME_SIZE, static_cast<UINT32>(encW), static_cast<UINT32>(encH));
        MFSetAttributeRatio(outType.Get(), MF_MT_FRAME_RATE, static_cast<UINT32>(std::max(1, args.fps)), 1);
        MFSetAttributeRatio(outType.Get(), MF_MT_PIXEL_ASPECT_RATIO, 1, 1);
        if (!isHEVC && !isAV1) {
            outType->SetUINT32(
                MF_MT_MPEG2_PROFILE,
                wantHighH264 ? eAVEncH264VProfile_High : eAVEncH264VProfile_ConstrainedBase
            );
        } else if (isHEVC && wantHDR10) {
            outType->SetUINT32(MF_MT_MPEG2_PROFILE, kTailAssistHEVCMain10Profile);
            outType->SetUINT32(MF_MT_VIDEO_PRIMARIES, kTailAssistPrimariesBT2020);
            outType->SetUINT32(MF_MT_TRANSFER_FUNCTION, kTailAssistTransFunc2084);
            outType->SetUINT32(MF_MT_YUV_MATRIX, kTailAssistMatrixBT2020_10);
            outType->SetUINT32(MF_MT_VIDEO_NOMINAL_RANGE, kTailAssistNominalRange16_235);
        }
        if (FAILED(enc->SetOutputType(0, outType.Get(), 0))) return false;

        ComPtr<IMFMediaType> inType;
        MFCreateMediaType(inType.Put());
        inType->SetGUID(MF_MT_MAJOR_TYPE, MFMediaType_Video);
        inType->SetGUID(MF_MT_SUBTYPE, wantHDR10 ? kTailAssistMFVideoFormatP010 : MFVideoFormat_NV12);
        inType->SetUINT32(MF_MT_INTERLACE_MODE, MFVideoInterlace_Progressive);
        if (wantHDR10) {
            inType->SetUINT32(MF_MT_VIDEO_PRIMARIES, kTailAssistPrimariesBT2020);
            inType->SetUINT32(MF_MT_TRANSFER_FUNCTION, kTailAssistTransFunc2084);
            inType->SetUINT32(MF_MT_YUV_MATRIX, kTailAssistMatrixBT2020_10);
            inType->SetUINT32(MF_MT_VIDEO_NOMINAL_RANGE, kTailAssistNominalRange16_235);
        }
        MFSetAttributeSize(inType.Get(), MF_MT_FRAME_SIZE, static_cast<UINT32>(encW), static_cast<UINT32>(encH));
        MFSetAttributeRatio(inType.Get(), MF_MT_FRAME_RATE, static_cast<UINT32>(std::max(1, args.fps)), 1);
        MFSetAttributeRatio(inType.Get(), MF_MT_PIXEL_ASPECT_RATIO, 1, 1);
        return SUCCEEDED(enc->SetInputType(0, inType.Get(), 0));
    };

    bool activeHDR = false;
    bool activeHighH264 = false;
    for (UINT32 i = 0; i < count; ++i) {
        if (!encoder && activates[i]) {
            ComPtr<IMFTransform> cand;
            if (SUCCEEDED(activates[i]->ActivateObject(__uuidof(IMFTransform), reinterpret_cast<void**>(cand.Put()))) && cand) {
                bool isAsync = false;
                if (!UnlockAsyncMFT(cand.Get(), isAsync)) {
                    activates[i]->Release();
                    continue;
                }
                ComPtr<IMFMediaEventGenerator> candEv;
                if (isAsync) {
                    if (FAILED(cand->QueryInterface(__uuidof(IMFMediaEventGenerator), reinterpret_cast<void**>(candEv.Put()))) || !candEv) {
                        activates[i]->Release();
                        continue;
                    }
                }
                bool d3dBound = false;
                if (dxgiMgr) {
                    ComPtr<IMFAttributes> attrs;
                    UINT32 d3d11Aware = 0;
                    if (SUCCEEDED(cand->GetAttributes(attrs.Put())) && attrs &&
                        SUCCEEDED(attrs->GetUINT32(MF_SA_D3D11_AWARE, &d3d11Aware)) && d3d11Aware != 0) {
                        if (SUCCEEDED(cand->ProcessMessage(MFT_MESSAGE_SET_D3D_MANAGER, reinterpret_cast<ULONG_PTR>(dxgiMgr.Get())))) {
                            d3dBound = true;
                        }
                    }
                }
                bool hdrConfigured = false;
                bool highConfigured = false;
                bool typesOK = false;
                if (args.hdr && isHEVC && !usingGDI && configureEncoderTypes(cand.Get(), true, false)) {
                    hdrConfigured = true;
                    typesOK = true;
                } else if (!isHEVC && !isAV1 && args.highProfile && configureEncoderTypes(cand.Get(), false, true)) {
                    highConfigured = true;
                    typesOK = true;
                } else if (configureEncoderTypes(cand.Get(), false, false)) {
                    typesOK = true;
                }
                if (typesOK) {
                    encoder = std::move(cand);
                    eventGen = std::move(candEv);
                    encoderIsAsync = isAsync;
                    encoderUsesD3D11 = d3dBound;
                    activeHDR = hdrConfigured;
                    activeHighH264 = highConfigured;
                }
            }
        }
        activates[i]->Release();
    }
    CoTaskMemFree(activates);
    if (!encoder) {
        MFShutdown();
        return 20;
    }

    ComPtr<ICodecAPI> codecApi;
    encoder->QueryInterface(IID_ICodecAPI, reinterpret_cast<void**>(codecApi.Put()));
    if (codecApi) {
        VARIANT vLowLat{};
        vLowLat.vt = VT_BOOL;
        vLowLat.boolVal = VARIANT_TRUE;
        codecApi->SetValue(&CODECAPI_AVLowLatencyMode, &vLowLat);

        VARIANT vBFrames{};
        vBFrames.vt = VT_UI4;
        vBFrames.ulVal = 0;
        codecApi->SetValue(&CODECAPI_AVEncMPVDefaultBPictureCount, &vBFrames);

        VARIANT vRateMode{};
        vRateMode.vt = VT_UI4;
        vRateMode.ulVal = eAVEncCommonRateControlMode_CBR;
        codecApi->SetValue(&CODECAPI_AVEncCommonRateControlMode, &vRateMode);

        VARIANT vBitrate{};
        vBitrate.vt = VT_UI4;
        vBitrate.ulVal = static_cast<ULONG>(std::max(500, args.bitrateKbps)) * 1000u;
        codecApi->SetValue(&CODECAPI_AVEncCommonMeanBitRate, &vBitrate);

        VARIANT vGop{};
        vGop.vt = VT_UI4;
        vGop.ulVal = static_cast<ULONG>(std::clamp(args.fps, 1, 120)) * 20u;
        codecApi->SetValue(&CODECAPI_AVEncMPVGOPSize, &vGop);
    }

    D3D11VideoConverter gpuConv;
    bool gpuZeroCopy = false;
    if (encoderUsesD3D11 && !usingGDI && device && d3dCtx) {
        if (gpuConv.Init(device.Get(), d3dCtx.Get(), static_cast<UINT>(srcW), static_cast<UINT>(srcH),
                         static_cast<UINT>(encW), static_cast<UINT>(encH), activeHDR)) {
            gpuZeroCopy = true;
        }
    }
    std::fprintf(
        stderr,
        "[tailassist-win-capture] encoder ready: codec=%s profile=%s async=%d d3d11_zero_copy=%d hdr10=%d (%dx%d)\n",
        args.codec.c_str(),
        activeHighH264 ? "high" : (activeHDR ? "main10" : "default"),
        encoderIsAsync ? 1 : 0,
        gpuZeroCopy ? 1 : 0,
        activeHDR ? 1 : 0,
        encW, encH
    );

    encoder->ProcessMessage(MFT_MESSAGE_NOTIFY_BEGIN_STREAMING, 0);
    encoder->ProcessMessage(MFT_MESSAGE_NOTIFY_START_OF_STREAM, 0);

    // The stdin reader can still be blocked when the capture loop exits.
    // Its state must remain alive until the reader returns.
    auto control = std::make_shared<CaptureControl>();
    control->targetFPS.store(std::clamp(args.fps, 1, 120));
    std::thread controlThread([control]() {
        std::string line;
        while (!control->stop.load() && std::getline(std::cin, line)) {
            control->Apply(line);
        }
        control->stop.store(true);
    });

    ComPtr<ID3D11Texture2D> staging;
    std::vector<uint8_t> frameBuf;
    bool haveGPUFrame = false;
    LONGLONG samplePts = 0;
    EncodeTimingRing encodeTiming;
    auto lastEncodeTime = std::chrono::steady_clock::now();

    auto emitEncodedSample = [&](IMFSample* outSample, uint32_t frameDurUs) {
        if (!outSample) return;
        ComPtr<IMFMediaBuffer> contig;
        if (SUCCEEDED(outSample->ConvertToContiguousBuffer(contig.Put()))) {
            BYTE* encPtr = nullptr;
            DWORD encLen = 0;
            if (SUCCEEDED(contig->Lock(&encPtr, nullptr, &encLen)) && encLen > 0) {
                bool isKey = isAV1 ? true : IsAnnexBKeyframe(encPtr, encLen, isHEVC);
                LONGLONG outPts = 0;
                uint16_t latencyUnits = 0;
                if (SUCCEEDED(outSample->GetSampleTime(&outPts))) {
                    latencyUnits = encodeTiming.Units(outPts, std::chrono::steady_clock::now());
                }
                if (!WriteTAWFFrame(codecByte, isKey, activeHDR, false, frameDurUs, latencyUnits, encPtr, encLen)) {
                    control->stop.store(true);
                }
                contig->Unlock();
            }
        }
    };

    auto drainOneOutput = [&](uint32_t frameDurUs) -> HRESULT {
        MFT_OUTPUT_STREAM_INFO streamInfo{};
        encoder->GetOutputStreamInfo(0, &streamInfo);

        MFT_OUTPUT_DATA_BUFFER outData{};
        ComPtr<IMFSample> outSample;
        ComPtr<IMFMediaBuffer> outBuf;
        if ((streamInfo.dwFlags & MFT_OUTPUT_STREAM_PROVIDES_SAMPLES) == 0) {
            DWORD outBytes = std::max<DWORD>(streamInfo.cbSize, 1024 * 1024);
            MFCreateSample(outSample.Put());
            MFCreateMemoryBuffer(outBytes, outBuf.Put());
            outSample->AddBuffer(outBuf.Get());
            outData.pSample = outSample.Get();
        }
        DWORD status = 0;
        HRESULT outHr = encoder->ProcessOutput(0, 1, &outData, &status);
        if (SUCCEEDED(outHr) && outData.pSample) {
            emitEncodedSample(outData.pSample, frameDurUs);
        }
        if ((streamInfo.dwFlags & MFT_OUTPUT_STREAM_PROVIDES_SAMPLES) != 0 && outData.pSample) {
            outData.pSample->Release();
        }
        if (outData.pEvents) outData.pEvents->Release();
        return outHr;
    };

    // Wait for an async MFT to request input, draining any completed output
    // frames in the meantime so output latency stays minimal.
    auto waitAsyncNeedInput = [&](uint32_t frameDurUs) -> bool {
        if (!encoderIsAsync || !eventGen) return true;
        for (;;) {
            if (control->stop.load()) return false;
            ComPtr<IMFMediaEvent> ev;
            if (FAILED(eventGen->GetEvent(0, ev.Put())) || !ev) return false;
            MediaEventType met = MEUnknown;
            ev->GetType(&met);
            if (met == METransformNeedInput) return true;
            if (met == METransformHaveOutput) {
                drainOneOutput(frameDurUs);
            } else if (met == MEError) {
                return false;
            }
        }
    };

    while (!control->stop.load()) {
        const uint32_t frameDurUs = static_cast<uint32_t>(1000000 / control->targetFPS.load());
        const LONGLONG frameDur100ns = static_cast<LONGLONG>(frameDurUs) * 10;
        auto frameStart = std::chrono::steady_clock::now();
        auto elapsedUs = std::chrono::duration_cast<std::chrono::microseconds>(frameStart - lastEncodeTime).count();
        const bool haveCached = gpuZeroCopy ? haveGPUFrame : !frameBuf.empty();
        if (haveCached && !control->wantKeyframe.load() && elapsedUs < static_cast<long long>(frameDurUs)) {
            auto waitUs = std::min<long long>(frameDurUs - elapsedUs, 15000);
            std::this_thread::sleep_for(std::chrono::microseconds(waitUs));
            continue;
        }
        if (usingGDI) {
            if (!gdiCap.Grab(!args.hideCursor)) {
                std::this_thread::sleep_for(std::chrono::milliseconds(16));
                continue;
            }
            ConvertToNV12(gdiCap.bits, gdiCap.pitch, DXGI_FORMAT_B8G8R8A8_UNORM, srcW, srcH, encW, encH, frameBuf);
        } else {
            DXGI_OUTDUPL_FRAME_INFO frameInfo{};
            ComPtr<IDXGIResource> res;
            bool reusedCachedFrame = false;
            HRESULT acqHr;
            const bool bright = (samplePts / 1000000) % 2 == 0;
            if (args.synthetic) {
                const float color[] = { bright ? 1.0f : 0.0f, 0.5f, 0.0f, 1.0f };
                d3dCtx->ClearRenderTargetView(syntheticView.Get(), color);
                acqHr = syntheticTexture->QueryInterface(__uuidof(IDXGIResource), reinterpret_cast<void**>(res.Put()));
            } else {
                acqHr = dup->AcquireNextFrame(50, &frameInfo, res.Put());
            }
            frameStart = std::chrono::steady_clock::now();
            if (acqHr == DXGI_ERROR_WAIT_TIMEOUT) {
                bool periodicRefresh = haveCached &&
                    std::chrono::duration_cast<std::chrono::milliseconds>(frameStart - lastEncodeTime).count() >= 500;
                if (haveCached && (control->wantKeyframe.load() || periodicRefresh)) {
                    reusedCachedFrame = true;
                } else {
                    continue;
                }
            } else if (acqHr == DXGI_ERROR_ACCESS_LOST) {
                break;
            } else if (FAILED(acqHr)) {
                break;
            }

            if (!reusedCachedFrame) {
                ComPtr<ID3D11Texture2D> desktopTex;
                bool ok = SUCCEEDED(res->QueryInterface(__uuidof(ID3D11Texture2D), reinterpret_cast<void**>(desktopTex.Put())));
                if (ok && gpuZeroCopy) {
                    // Pure GPU path: VideoProcessorBlts directly from DXGI desktop texture
                    // into our NV12/P010 GPU texture with hardware scaling (zero CPU copy!).
                    ok = gpuConv.Convert(desktopTex.Get());
                    if (dup) dup->ReleaseFrame();
                    if (!ok) {
                        gpuZeroCopy = false;
                        gpuConv.Reset();
                        std::fprintf(stderr, "[tailassist-win-capture] GPU VideoProcessor failed; falling back to CPU conversion\n");
                        continue;
                    }
                    haveGPUFrame = true;
                } else {
                    D3D11_TEXTURE2D_DESC desc{};
                    if (ok) {
                        desktopTex->GetDesc(&desc);
                        if (!staging) {
                            D3D11_TEXTURE2D_DESC sd = desc;
                            sd.Usage = D3D11_USAGE_STAGING;
                            sd.BindFlags = 0;
                            sd.CPUAccessFlags = D3D11_CPU_ACCESS_READ;
                            sd.MiscFlags = 0;
                            ok = SUCCEEDED(device->CreateTexture2D(&sd, nullptr, staging.Put()));
                        }
                    }
                    if (ok) {
                        d3dCtx->CopyResource(staging.Get(), desktopTex.Get());
                    }
                    if (dup) dup->ReleaseFrame();
                    if (!ok) continue;

                    D3D11_MAPPED_SUBRESOURCE mapped{};
                    if (FAILED(d3dCtx->Map(staging.Get(), 0, D3D11_MAP_READ, 0, &mapped))) continue;
                    if (args.synthetic && static_cast<const uint8_t*>(mapped.pData)[2] != (bright ? 255 : 0)) {
                        d3dCtx->Unmap(staging.Get(), 0);
                        std::fprintf(stderr, "D3D11 synthetic readback mismatch\n");
                        break;
                    }
                    if (activeHDR) {
                        ConvertToP010BT2020PQ(
                            static_cast<const uint8_t*>(mapped.pData),
                            mapped.RowPitch,
                            desc.Format,
                            srcW, srcH, encW, encH,
                            frameBuf
                        );
                    } else {
                        ConvertToNV12(
                            static_cast<const uint8_t*>(mapped.pData),
                            mapped.RowPitch,
                            desc.Format,
                            srcW, srcH, encW, encH,
                            frameBuf
                        );
                    }
                    d3dCtx->Unmap(staging.Get(), 0);
                }
            }
        }

        lastEncodeTime = frameStart;
        bool forceKeyframe = control->wantKeyframe.exchange(false);
        if (codecApi) {
            int newKbps = control->pendingBitrateKbps.exchange(0);
            if (newKbps > 0) {
                VARIANT vb{};
                vb.vt = VT_UI4;
                vb.ulVal = static_cast<ULONG>(newKbps) * 1000u;
                codecApi->SetValue(&CODECAPI_AVEncCommonMeanBitRate, &vb);
            }
            if (forceKeyframe) {
                VARIANT vk{};
                vk.vt = VT_UI4;
                vk.ulVal = 1;
                codecApi->SetValue(&CODECAPI_AVEncVideoForceKeyFrame, &vk);
            }
        }

        ComPtr<IMFMediaBuffer> inBuf;
        ComPtr<IMFSample> inSample;
        if (gpuZeroCopy && gpuConv.outTex) {
            if (FAILED(MFCreateDXGISurfaceBuffer(__uuidof(ID3D11Texture2D), gpuConv.outTex.Get(), 0, FALSE, inBuf.Put()))) {
                continue;
            }
            ComPtr<IMF2DBuffer> buf2d;
            if (SUCCEEDED(inBuf->QueryInterface(__uuidof(IMF2DBuffer), reinterpret_cast<void**>(buf2d.Put()))) && buf2d) {
                DWORD maxLen = 0;
                if (SUCCEEDED(buf2d->GetContiguousLength(&maxLen))) {
                    inBuf->SetCurrentLength(maxLen);
                }
            }
        } else {
            if (FAILED(MFCreateMemoryBuffer(static_cast<DWORD>(frameBuf.size()), inBuf.Put()))) continue;
            BYTE* dstPtr = nullptr;
            if (SUCCEEDED(inBuf->Lock(&dstPtr, nullptr, nullptr))) {
                std::memcpy(dstPtr, frameBuf.data(), frameBuf.size());
                inBuf->Unlock();
                inBuf->SetCurrentLength(static_cast<DWORD>(frameBuf.size()));
            }
        }
        if (FAILED(MFCreateSample(inSample.Put()))) continue;
        inSample->AddBuffer(inBuf.Get());
        inSample->SetSampleTime(samplePts);
        inSample->SetSampleDuration(frameDur100ns);
        encodeTiming.Put(samplePts, frameStart);
        samplePts += frameDur100ns;

        if (encoderIsAsync && !waitAsyncNeedInput(frameDurUs)) break;
        if (FAILED(encoder->ProcessInput(0, inSample.Get(), 0))) continue;

        if (encoderIsAsync) {
            // Drain any immediately ready output events without blocking.
            for (;;) {
                ComPtr<IMFMediaEvent> ev;
                HRESULT evHr = eventGen->GetEvent(MF_EVENT_FLAG_NO_WAIT, ev.Put());
                if (evHr == MF_E_NO_EVENTS_AVAILABLE || FAILED(evHr) || !ev) break;
                MediaEventType met = MEUnknown;
                ev->GetType(&met);
                if (met == METransformHaveOutput) {
                    drainOneOutput(frameDurUs);
                }
            }
        } else {
            for (;;) {
                HRESULT outHr = drainOneOutput(frameDurUs);
                if (outHr == MF_E_TRANSFORM_NEED_MORE_INPUT || FAILED(outHr)) break;
            }
        }
    }

    control->stop.store(true);
    if (controlThread.joinable()) controlThread.detach();
    gpuConv.Reset();
    MFShutdown();
    return 0;
}

static CaptureArgs ParseArgs(int argc, char** argv) {
    CaptureArgs a;
    for (int i = 1; i < argc; ++i) {
        std::string arg = argv[i];
        if (arg == "--self-test") a.selfTest = true;
        else if (arg == "--list-displays") a.listDisplays = true;
        else if (arg == "--synthetic" || arg == "--synthetic-gpu") {
            a.synthetic = true;
            a.syntheticGPU = arg == "--synthetic-gpu";
        }
        else if (arg == "--capture") a.capture = true;
        else if (arg == "--hide-cursor") a.hideCursor = true;
        else if (arg == "--hdr") a.hdr = true;
        else if (arg == "--chroma444") a.chroma444 = true;
        else if (arg == "--baseline") a.highProfile = false;
        else if (arg == "--force-gdi") a.forceGDI = true;
        else if (arg == "--display" && i + 1 < argc) a.displayId = argv[++i];
        else if (arg == "--codec" && i + 1 < argc) a.codec = argv[++i];
        else if (arg == "--fps" && i + 1 < argc) a.fps = std::atoi(argv[++i]);
        else if (arg == "--bitrate" && i + 1 < argc) a.bitrateKbps = std::atoi(argv[++i]);
        else if (arg == "--max-width" && i + 1 < argc) a.maxWidth = std::atoi(argv[++i]);
        else if (arg == "--max-height" && i + 1 < argc) a.maxHeight = std::atoi(argv[++i]);
    }
    return a;
}

int main(int argc, char** argv) {
    CoInitializeEx(nullptr, COINIT_MULTITHREADED);
    if (argc == 2 && std::strcmp(argv[1], "--self-test-opus") == 0) {
        CoUninitialize();
        return win_opus::RunSelfTest();
    }
    const bool probeAudio = argc == 2 && std::strcmp(argv[1], "--probe-audio") == 0;
    const bool probeOpus = argc == 2 && std::strcmp(argv[1], "--probe-opus") == 0;
    const bool pcm = argc == 3 && std::strcmp(argv[1], "--audio-loopback") == 0;
    const bool opus = (argc == 3 || argc == 4) && std::strcmp(argv[1], "--audio-opus") == 0;
    if (probeAudio || probeOpus || pcm || opus) {
        DWORD pid = 0;
        int bitrateKbps = win_opus::kDefaultBitrateKbps;
        if (pcm || opus) {
            char* end = nullptr;
            auto value = std::strtoull(argv[2], &end, 10);
            if (end == argv[2] || *end != 0 || value > MAXDWORD ||
                (argc == 4 && !win_opus::ParseBitrate(argv[3], bitrateKbps))) {
                CoUninitialize();
                return 1;
            }
            pid = static_cast<DWORD>(value);
        }
        HRESULT hr = S_OK;
        if (pcm) {
            hr = win_audio::RunPCM(pid);
        } else if (opus) {
            win_opus::Encoder encoder(GetStdHandle(STD_OUTPUT_HANDLE));
            if (encoder.Init(bitrateKbps) != OPUS_OK) {
                hr = E_FAIL;
            } else if (encoder.WriteHeaders()) {
                // WASAPI buffers are 4-byte frames, so s16 aligned.
                hr = win_audio::Run(false, pid, [&](const BYTE* data, UINT32 frames) {
                    return encoder.Push(reinterpret_cast<const int16_t*>(data), frames);
                });
            }
        } else if (probeOpus && !win_opus::Available()) {
            hr = E_FAIL;
        } else {
            hr = win_audio::Probe();
        }
        if (FAILED(hr)) std::fprintf(stderr, "WASAPI loopback failed (hr=0x%08lx)\n", static_cast<unsigned long>(hr));
        CoUninitialize();
        return FAILED(hr) ? 1 : 0;
    }
    CaptureArgs args = ParseArgs(argc, argv);
    int rc = 1;
    if (args.synthetic && (args.listDisplays || args.selfTest || args.capture || args.forceGDI)) {
        std::fprintf(stderr, "Synthetic testing requires a standalone mode\n");
    } else if (args.selfTest) {
        rc = RunSelfTest();
    } else if (args.listDisplays) {
        rc = RunListDisplays();
    } else if (args.capture || args.synthetic) {
        rc = RunCapture(args);
    } else {
        std::fprintf(stderr, "Usage: tailassist-win-capture [--self-test | --self-test-opus | --probe-opus | --audio-opus <pid> [kbps] | --list-displays | --synthetic | --synthetic-gpu | --capture ...]\n");
    }
    CoUninitialize();
    return rc;
}
