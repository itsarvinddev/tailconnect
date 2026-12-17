#pragma once
#include <audioclient.h>
#include <mmdeviceapi.h>
#ifdef _MSC_VER
#pragma comment(lib, "Mmdevapi.lib")
#endif

namespace win_audio {

class Event {
public:
    HANDLE handle = CreateEventW(nullptr, FALSE, FALSE, nullptr);
    Event() = default;
    Event(const Event&) = delete;
    Event& operator=(const Event&) = delete;
    ~Event() { if (handle) CloseHandle(handle); }
};

// ActivateAudioInterfaceAsync completes on an MTA thread and retains its own reference past any wait timeout.
class Activation final : public IActivateAudioInterfaceCompletionHandler {
    std::atomic<ULONG> refs_{1};
public:
    Event ready;
    HRESULT status = E_PENDING;
    ComPtr<IAudioClient> client;

    HRESULT STDMETHODCALLTYPE QueryInterface(REFIID iid, void** out) override {
        if (!out) return E_POINTER;
        *out = nullptr;
        if (iid != __uuidof(IUnknown) && iid != __uuidof(IAgileObject) &&
            iid != __uuidof(IActivateAudioInterfaceCompletionHandler)) return E_NOINTERFACE;
        *out = static_cast<IActivateAudioInterfaceCompletionHandler*>(this);
        AddRef();
        return S_OK;
    }
    ULONG STDMETHODCALLTYPE AddRef() override { return ++refs_; }
    ULONG STDMETHODCALLTYPE Release() override {
        ULONG refs = --refs_;
        if (!refs) delete this;
        return refs;
    }
    HRESULT STDMETHODCALLTYPE ActivateCompleted(IActivateAudioInterfaceAsyncOperation* op) override {
        ComPtr<IUnknown> result;
        HRESULT hr = op->GetActivateResult(&status, result.Put());
        if (FAILED(hr)) status = hr;
        if (SUCCEEDED(status)) {
            status = result ? result->QueryInterface(__uuidof(IAudioClient),
                reinterpret_cast<void**>(client.Put())) : E_NOINTERFACE;
        }
        SetEvent(ready.handle);
        return S_OK;
    }
};

template <typename Sink>
static HRESULT Run(bool probe, DWORD excludedPid, Sink&& sink) {
    // WASAPI VAD\Process_Loopback can activate even without a playback endpoint, so verify the default render device first.
    ComPtr<IMMDeviceEnumerator> devices;
    HRESULT hr = CoCreateInstance(__uuidof(MMDeviceEnumerator), nullptr, CLSCTX_INPROC_SERVER,
                                 __uuidof(IMMDeviceEnumerator), reinterpret_cast<void**>(devices.Put()));
    if (FAILED(hr)) return hr;
    ComPtr<IMMDevice> output;
    hr = devices->GetDefaultAudioEndpoint(eRender, eConsole, output.Put());
    if (FAILED(hr)) return hr;

    // WASAPI AUDIOCLIENT_ACTIVATION_PARAMS layout is mirrored for MinGW headers lacking audioclientactivationparams.h; excluding our silent PID captures all playback.
    constexpr DWORD kActivationTypeProcessLoopback = 1;
    constexpr DWORD kLoopbackModeExcludeTargetTree = 1;
    struct {
        DWORD activationType = kActivationTypeProcessLoopback;
        DWORD targetPid;
        DWORD mode = kLoopbackModeExcludeTargetTree;
    } params;
    params.targetPid = excludedPid ? excludedPid : GetCurrentProcessId();
    PROPVARIANT options{};
    options.vt = VT_BLOB;
    options.blob.cbSize = sizeof(params);
    options.blob.pBlobData = reinterpret_cast<BYTE*>(&params);
    ComPtr<Activation> activation;
    *activation.Put() = new Activation();
    Event samples;
    if (!activation->ready.handle || !samples.handle) return E_OUTOFMEMORY;
    ComPtr<IActivateAudioInterfaceAsyncOperation> operation;
    hr = ActivateAudioInterfaceAsync(L"VAD\\Process_Loopback", __uuidof(IAudioClient),
                                     &options, activation.Get(), operation.Put());
    if (FAILED(hr)) return hr;
    if (WaitForSingleObject(activation->ready.handle, 2000) != WAIT_OBJECT_0) {
        return HRESULT_FROM_WIN32(ERROR_TIMEOUT);
    }
    if (FAILED(activation->status)) return activation->status;

    auto* client = activation->client.Get();
    WAVEFORMATEX format{WAVE_FORMAT_PCM, 2, 48000, 192000, 4, 16, 0};
    hr = client->Initialize(AUDCLNT_SHAREMODE_SHARED,
            AUDCLNT_STREAMFLAGS_LOOPBACK | AUDCLNT_STREAMFLAGS_EVENTCALLBACK |
            AUDCLNT_STREAMFLAGS_AUTOCONVERTPCM | AUDCLNT_STREAMFLAGS_SRC_DEFAULT_QUALITY,
            0, 0, &format, nullptr);
    if (FAILED(hr)) return hr;
    ComPtr<IAudioCaptureClient> capture;
    hr = client->GetService(__uuidof(IAudioCaptureClient), reinterpret_cast<void**>(capture.Put()));
    if (FAILED(hr)) return hr;
    hr = client->SetEventHandle(samples.handle);
    if (FAILED(hr) || probe) return hr;

    hr = client->Start();
    if (FAILED(hr)) return hr;
    while (WaitForSingleObject(samples.handle, INFINITE) == WAIT_OBJECT_0) {
        for (;;) {
            BYTE* data = nullptr;
            UINT32 frames = 0;
            DWORD flags = 0;
            hr = capture->GetBuffer(&data, &frames, &flags, nullptr, nullptr);
            if (hr == AUDCLNT_S_BUFFER_EMPTY) break;
            if (FAILED(hr)) return hr;
            const bool silent = (flags & AUDCLNT_BUFFERFLAGS_SILENT) != 0;
            if (!sink(silent ? nullptr : data, frames)) {
                capture->ReleaseBuffer(frames);
                client->Stop();
                return S_OK;
            }
            hr = capture->ReleaseBuffer(frames);
            if (FAILED(hr)) return hr;
        }
    }
    return HRESULT_FROM_WIN32(GetLastError());
}

static HRESULT RunPCM(DWORD excludedPid) {
    HANDLE out = GetStdHandle(STD_OUTPUT_HANDLE);
    constexpr BYTE silence[4096]{};
    return Run(false, excludedPid, [&](const BYTE* data, UINT32 frames) {
        size_t bytes = static_cast<size_t>(frames) * 4;
        while (bytes) {
            DWORD n = static_cast<DWORD>(std::min(bytes, sizeof(silence)));
            DWORD written = 0;
            if (!WriteFile(out, data ? data : silence, n, &written, nullptr) || !written) return false;
            if (data) data += written;
            bytes -= written;
        }
        return true;
    });
}

static HRESULT Probe() {
    return Run(true, 0, [](const BYTE*, UINT32) { return false; });
}

}
