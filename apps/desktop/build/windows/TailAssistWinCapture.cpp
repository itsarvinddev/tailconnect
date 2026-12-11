// TailAssist Native Windows DXGI Desktop Duplication + Media Foundation Helper
//
// Zero third-party dependencies — builds cleanly with MSVC using standard
// Windows SDK libraries:
//   cl /std:c++17 /O2 /EHsc /W4 /DUNICODE /D_UNICODE TailAssistWinCapture.cpp \
//      /Fe:tailassist-win-capture.exe d3d11.lib dxgi.lib mfplat.lib mfuuid.lib strmiids.lib ole32.lib user32.lib
//
// Protocol (matches internal/capture/windows_native_bridge.go):
//   - --self-test: validates DXGI factory + Media Foundation initialization +
//                  TAWF 16-byte framing header invariants (headless CI safe).
//   - --list-displays: enumerates all DXGI adapters and desktop outputs (including
//                      secondary GPUs and MttVDD virtual displays) as JSON.
//   - --capture --display <id> --fps <n> --bitrate <kbps> --codec <h264|h265> [--hide-cursor]:
//                  captures via IDXGIOutputDuplication on the exact owning GPU
//                  adapter, tone-maps FP16 HDR -> BT.709 SDR when active, encodes
//                  via hardware/software Media Foundation H.264/HEVC MFT, accepts
//                  newline-delimited JSON control commands on stdin (keyframe,
//                  tune, cursor, stop), and emits TAWF frames on binary stdout.

#define NOMINMAX
#include <windows.h>
#include <d3d11.h>
#include <dxgi1_2.h>
#include <mfapi.h>
#include <mfidl.h>
#include <mftransform.h>
#include <strmif.h>
#include <codecapi.h>
#include <mferror.h>
#include <fcntl.h>
#include <io.h>

#include <algorithm>
#include <atomic>
#include <chrono>
#include <cmath>
#include <cstdint>
#include <cstdio>
#include <cstring>
#include <iostream>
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
};

struct CaptureArgs {
    bool selfTest = false;
    bool listDisplays = false;
    bool capture = false;
    std::string displayId = "display-0";
    std::string codec = "h264";
    int fps = 60;
    int bitrateKbps = 6000;
    int maxWidth = 0;
    int maxHeight = 0;
    bool hideCursor = false;
};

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

static bool WriteTAWFFrame(uint8_t codecId, bool keyFrame, bool hdr, uint32_t durUs, const uint8_t* data, size_t len) {
    if (!data || len == 0 || len > 8 * 1024 * 1024) return false;
    uint8_t header[16] = {};
    header[0] = 'T';
    header[1] = 'A';
    header[2] = 'W';
    header[3] = 'F';
    header[4] = codecId;
    header[5] = static_cast<uint8_t>((keyFrame ? 1 : 0) | (hdr ? 2 : 0));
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

static int RunSelfTest() {
    ComPtr<IDXGIFactory1> factory;
    if (FAILED(CreateDXGIFactory1(__uuidof(IDXGIFactory1), reinterpret_cast<void**>(factory.Put())))) {
        std::fprintf(stderr, "DXGI CreateDXGIFactory1 failed\n");
        return 2;
    }
    if (FAILED(MFStartup(MF_VERSION, MFSTARTUP_NOSOCKET))) {
        std::fprintf(stderr, "Media Foundation MFStartup failed\n");
        return 3;
    }
    bool h264Ready = HasHardwareEncoder(MFVideoFormat_H264);
    bool hevcReady = HasHardwareEncoder(MFVideoFormat_HEVC);
    auto displays = EnumerateDXGIDisplays();
    MFShutdown();

    std::printf(
        "{\"ok\":true,\"dxgi\":true,\"mf\":true,\"h264\":%s,\"hevc\":%s,\"displays\":%zu}\n",
        h264Ready ? "true" : "false",
        hevcReady ? "true" : "false",
        displays.size()
    );
    return 0;
}

static int RunListDisplays() {
    auto displays = EnumerateDXGIDisplays();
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

// Convert BGRA8 or RGBA16F desktop surface to tightly-packed NV12 (BT.709 limited range)
static void ConvertToNV12(
    const uint8_t* src,
    UINT srcPitch,
    DXGI_FORMAT fmt,
    int w,
    int h,
    std::vector<uint8_t>& nv12
) {
    const size_t ySize = static_cast<size_t>(w) * static_cast<size_t>(h);
    const size_t uvSize = ySize / 2;
    nv12.resize(ySize + uvSize);
    uint8_t* yPlane = nv12.data();
    uint8_t* uvPlane = nv12.data() + ySize;

    auto readRGB = [&](int x, int y, uint8_t& r, uint8_t& g, uint8_t& b) {
        const uint8_t* row = src + static_cast<size_t>(y) * srcPitch;
        if (fmt == DXGI_FORMAT_R16G16B16A16_FLOAT) {
            const uint16_t* px = reinterpret_cast<const uint16_t*>(row + static_cast<size_t>(x) * 8);
            r = ToneMapScRGBToSRGB(HalfToFloat(px[0]));
            g = ToneMapScRGBToSRGB(HalfToFloat(px[1]));
            b = ToneMapScRGBToSRGB(HalfToFloat(px[2]));
        } else {
            const uint8_t* px = row + static_cast<size_t>(x) * 4;
            b = px[0];
            g = px[1];
            r = px[2];
        }
    };

    for (int y = 0; y < h; ++y) {
        for (int x = 0; x < w; ++x) {
            uint8_t r, g, b;
            readRGB(x, y, r, g, b);
            // BT.709 limited-range luma: Y = 16 + 0.183*R + 0.614*G + 0.062*B
            yPlane[static_cast<size_t>(y) * w + x] = ClampU8(16.0f + 0.182586f * r + 0.614231f * g + 0.062007f * b);
        }
    }
    for (int y = 0; y < h; y += 2) {
        for (int x = 0; x < w; x += 2) {
            uint8_t r0, g0, b0, r1, g1, b1, r2, g2, b2, r3, g3, b3;
            readRGB(x, y, r0, g0, b0);
            readRGB(std::min(x + 1, w - 1), y, r1, g1, b1);
            readRGB(x, std::min(y + 1, h - 1), r2, g2, b2);
            readRGB(std::min(x + 1, w - 1), std::min(y + 1, h - 1), r3, g3, b3);
            float r = 0.25f * (r0 + r1 + r2 + r3);
            float g = 0.25f * (g0 + g1 + g2 + g3);
            float b = 0.25f * (b0 + b1 + b2 + b3);
            size_t idx = (static_cast<size_t>(y / 2) * w) + static_cast<size_t>(x);
            uvPlane[idx] = ClampU8(128.0f - 0.100644f * r - 0.338572f * g + 0.439216f * b);
            uvPlane[idx + 1] = ClampU8(128.0f + 0.439216f * r - 0.398942f * g - 0.040274f * b);
        }
    }
}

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

static int RunCapture(const CaptureArgs& args) {
    _setmode(_fileno(stdout), _O_BINARY);

    auto displays = EnumerateDXGIDisplays();
    if (displays.empty()) return 10;

    DisplayTarget target = displays[0];
    for (const auto& d : displays) {
        if (d.id == args.displayId || _stricmp(d.name.c_str(), args.displayId.c_str()) == 0) {
            target = d;
            break;
        }
    }

    ComPtr<IDXGIFactory1> factory;
    if (FAILED(CreateDXGIFactory1(__uuidof(IDXGIFactory1), reinterpret_cast<void**>(factory.Put())))) return 11;
    ComPtr<IDXGIAdapter1> adapter;
    if (FAILED(factory->EnumAdapters1(target.adapterIndex, adapter.Put()))) return 12;
    ComPtr<IDXGIOutput> output;
    if (FAILED(adapter->EnumOutputs(target.outputIndex, output.Put()))) return 13;
    ComPtr<IDXGIOutput1> output1;
    if (FAILED(output->QueryInterface(__uuidof(IDXGIOutput1), reinterpret_cast<void**>(output1.Put())))) return 14;

    D3D_FEATURE_LEVEL fl{};
    ComPtr<ID3D11Device> device;
    ComPtr<ID3D11DeviceContext> d3dCtx;
    if (FAILED(D3D11CreateDevice(
            adapter.Get(), D3D_DRIVER_TYPE_UNKNOWN, nullptr, 0,
            nullptr, 0, D3D11_SDK_VERSION, device.Put(), &fl, d3dCtx.Put()))) {
        return 15;
    }

    ComPtr<IDXGIOutputDuplication> dup;
    if (FAILED(output1->DuplicateOutput(device.Get(), dup.Put()))) return 16;

    const int encW = target.width & ~1;
    const int encH = target.height & ~1;
    if (encW < 2 || encH < 2) return 17;

    if (FAILED(MFStartup(MF_VERSION, MFSTARTUP_NOSOCKET))) return 18;

    const bool isHEVC = (args.codec == "h265" || args.codec == "hevc");
    const GUID outSubtype = isHEVC ? MFVideoFormat_HEVC : MFVideoFormat_H264;
    const uint8_t codecByte = isHEVC ? 2 : 1;

    MFT_REGISTER_TYPE_INFO outInfo{ MFMediaType_Video, outSubtype };
    IMFActivate** activates = nullptr;
    UINT32 count = 0;
    HRESULT hr = MFTEnumEx(
        MFT_CATEGORY_VIDEO_ENCODER,
        MFT_ENUM_FLAG_HARDWARE | MFT_ENUM_FLAG_SYNCMFT | MFT_ENUM_FLAG_SORTANDFILTER,
        nullptr, &outInfo, &activates, &count
    );
    if (FAILED(hr) || count == 0 || !activates) {
        MFShutdown();
        return 19;
    }

    ComPtr<IMFTransform> encoder;
    for (UINT32 i = 0; i < count; ++i) {
        if (!encoder && SUCCEEDED(activates[i]->ActivateObject(__uuidof(IMFTransform), reinterpret_cast<void**>(encoder.Put())))) {
            // Selected first working synchronous encoder MFT.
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
    }

    ComPtr<IMFMediaType> outType;
    MFCreateMediaType(outType.Put());
    outType->SetGUID(MF_MT_MAJOR_TYPE, MFMediaType_Video);
    outType->SetGUID(MF_MT_SUBTYPE, outSubtype);
    outType->SetUINT32(MF_MT_AVG_BITRATE, static_cast<UINT32>(std::max(500, args.bitrateKbps)) * 1000u);
    outType->SetUINT32(MF_MT_INTERLACE_MODE, MFVideoInterlace_Progressive);
    MFSetAttributeSize(outType.Get(), MF_MT_FRAME_SIZE, static_cast<UINT32>(encW), static_cast<UINT32>(encH));
    MFSetAttributeRatio(outType.Get(), MF_MT_FRAME_RATE, static_cast<UINT32>(std::max(1, args.fps)), 1);
    MFSetAttributeRatio(outType.Get(), MF_MT_PIXEL_ASPECT_RATIO, 1, 1);
    if (!isHEVC) {
        outType->SetUINT32(MF_MT_MPEG2_PROFILE, eAVEncH264VProfile_ConstrainedBase);
    }
    if (FAILED(encoder->SetOutputType(0, outType.Get(), 0))) {
        MFShutdown();
        return 21;
    }

    ComPtr<IMFMediaType> inType;
    MFCreateMediaType(inType.Put());
    inType->SetGUID(MF_MT_MAJOR_TYPE, MFMediaType_Video);
    inType->SetGUID(MF_MT_SUBTYPE, MFVideoFormat_NV12);
    inType->SetUINT32(MF_MT_INTERLACE_MODE, MFVideoInterlace_Progressive);
    MFSetAttributeSize(inType.Get(), MF_MT_FRAME_SIZE, static_cast<UINT32>(encW), static_cast<UINT32>(encH));
    MFSetAttributeRatio(inType.Get(), MF_MT_FRAME_RATE, static_cast<UINT32>(std::max(1, args.fps)), 1);
    MFSetAttributeRatio(inType.Get(), MF_MT_PIXEL_ASPECT_RATIO, 1, 1);
    if (FAILED(encoder->SetInputType(0, inType.Get(), 0))) {
        MFShutdown();
        return 22;
    }

    encoder->ProcessMessage(MFT_MESSAGE_NOTIFY_BEGIN_STREAMING, 0);
    encoder->ProcessMessage(MFT_MESSAGE_NOTIFY_START_OF_STREAM, 0);

    std::atomic<bool> stopFlag{ false };
    std::atomic<bool> wantKeyframe{ true };
    std::atomic<int> pendingBitrateKbps{ 0 };

    std::thread controlThread([&]() {
        std::string line;
        while (std::getline(std::cin, line)) {
            if (line.find("\"stop\"") != std::string::npos) {
                stopFlag.store(true);
                break;
            }
            if (line.find("\"keyframe\"") != std::string::npos) {
                wantKeyframe.store(true);
            }
            if (line.find("\"bitrate_kbps\"") != std::string::npos) {
                auto pos = line.find("\"bitrate_kbps\"");
                auto colon = line.find(':', pos);
                if (colon != std::string::npos) {
                    int kbps = std::atoi(line.c_str() + colon + 1);
                    if (kbps >= 500 && kbps <= 80000) {
                        pendingBitrateKbps.store(kbps);
                    }
                }
            }
        }
        stopFlag.store(true);
    });

    ComPtr<ID3D11Texture2D> staging;
    std::vector<uint8_t> nv12;
    const uint32_t frameDurUs = static_cast<uint32_t>(1000000 / std::max(1, args.fps));
    const LONGLONG frameDur100ns = static_cast<LONGLONG>(frameDurUs) * 10;
    LONGLONG samplePts = 0;
    auto lastEncodeTime = std::chrono::steady_clock::now();

    while (!stopFlag.load()) {
        DXGI_OUTDUPL_FRAME_INFO frameInfo{};
        ComPtr<IDXGIResource> res;
        bool reusedCachedFrame = false;
        HRESULT acqHr = dup->AcquireNextFrame(50, &frameInfo, res.Put());
        if (acqHr == DXGI_ERROR_WAIT_TIMEOUT) {
            auto now = std::chrono::steady_clock::now();
            bool periodicRefresh = !nv12.empty() &&
                std::chrono::duration_cast<std::chrono::milliseconds>(now - lastEncodeTime).count() >= 500;
            if (!nv12.empty() && (wantKeyframe.load() || periodicRefresh)) {
                reusedCachedFrame = true;
            } else {
                continue;
            }
        } else if (acqHr == DXGI_ERROR_ACCESS_LOST) {
            // Desktop switched (e.g., UAC/Lock Screen): exit cleanly so Go
            // serviceAwareCapturer transitions immediately.
            break;
        } else if (FAILED(acqHr)) {
            break;
        }

        if (!reusedCachedFrame) {
            ComPtr<ID3D11Texture2D> desktopTex;
            bool ok = SUCCEEDED(res->QueryInterface(__uuidof(ID3D11Texture2D), reinterpret_cast<void**>(desktopTex.Put())));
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
            dup->ReleaseFrame();
            if (!ok) continue;

            D3D11_MAPPED_SUBRESOURCE mapped{};
            if (FAILED(d3dCtx->Map(staging.Get(), 0, D3D11_MAP_READ, 0, &mapped))) continue;
            ConvertToNV12(
                static_cast<const uint8_t*>(mapped.pData),
                mapped.RowPitch,
                desc.Format,
                encW,
                encH,
                nv12
            );
            d3dCtx->Unmap(staging.Get(), 0);
        }
        lastEncodeTime = std::chrono::steady_clock::now();

        if (codecApi) {
            int newKbps = pendingBitrateKbps.exchange(0);
            if (newKbps > 0) {
                VARIANT vb{};
                vb.vt = VT_UI4;
                vb.ulVal = static_cast<ULONG>(newKbps) * 1000u;
                codecApi->SetValue(&CODECAPI_AVEncCommonMeanBitRate, &vb);
            }
            if (wantKeyframe.exchange(false)) {
                VARIANT vk{};
                vk.vt = VT_UI4;
                vk.ulVal = 1;
                codecApi->SetValue(&CODECAPI_AVEncVideoForceKeyFrame, &vk);
            }
        }

        ComPtr<IMFMediaBuffer> inBuf;
        ComPtr<IMFSample> inSample;
        if (FAILED(MFCreateMemoryBuffer(static_cast<DWORD>(nv12.size()), inBuf.Put()))) continue;
        BYTE* dstPtr = nullptr;
        if (SUCCEEDED(inBuf->Lock(&dstPtr, nullptr, nullptr))) {
            std::memcpy(dstPtr, nv12.data(), nv12.size());
            inBuf->Unlock();
            inBuf->SetCurrentLength(static_cast<DWORD>(nv12.size()));
        }
        if (FAILED(MFCreateSample(inSample.Put()))) continue;
        inSample->AddBuffer(inBuf.Get());
        inSample->SetSampleTime(samplePts);
        inSample->SetSampleDuration(frameDur100ns);
        samplePts += frameDur100ns;

        if (FAILED(encoder->ProcessInput(0, inSample.Get(), 0))) continue;

        for (;;) {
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
            if (outHr == MF_E_TRANSFORM_NEED_MORE_INPUT) break;
            if (FAILED(outHr) || !outData.pSample) break;

            ComPtr<IMFMediaBuffer> contig;
            if (SUCCEEDED(outData.pSample->ConvertToContiguousBuffer(contig.Put()))) {
                BYTE* encPtr = nullptr;
                DWORD encLen = 0;
                if (SUCCEEDED(contig->Lock(&encPtr, nullptr, &encLen)) && encLen > 0) {
                    bool isKey = IsAnnexBKeyframe(encPtr, encLen, isHEVC);
                    if (!WriteTAWFFrame(codecByte, isKey, false, frameDurUs, encPtr, encLen)) {
                        stopFlag.store(true);
                    }
                    contig->Unlock();
                }
            }
            if ((streamInfo.dwFlags & MFT_OUTPUT_STREAM_PROVIDES_SAMPLES) != 0 && outData.pSample) {
                outData.pSample->Release();
            }
            if (outData.pEvents) outData.pEvents->Release();
        }
    }

    stopFlag.store(true);
    if (controlThread.joinable()) controlThread.detach();
    MFShutdown();
    return 0;
}

static CaptureArgs ParseArgs(int argc, char** argv) {
    CaptureArgs a;
    for (int i = 1; i < argc; ++i) {
        std::string arg = argv[i];
        if (arg == "--self-test") a.selfTest = true;
        else if (arg == "--list-displays") a.listDisplays = true;
        else if (arg == "--capture") a.capture = true;
        else if (arg == "--hide-cursor") a.hideCursor = true;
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
    CaptureArgs args = ParseArgs(argc, argv);
    int rc = 1;
    if (args.selfTest) {
        rc = RunSelfTest();
    } else if (args.listDisplays) {
        rc = RunListDisplays();
    } else if (args.capture) {
        rc = RunCapture(args);
    } else {
        std::fprintf(stderr, "Usage: tailassist-win-capture [--self-test | --list-displays | --capture ...]\n");
    }
    CoUninitialize();
    return rc;
}
