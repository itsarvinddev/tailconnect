// TailAssistLinuxViewer.c: native Linux zero-copy VA-API / DMA-BUF viewer plane.
//
// Reads 16-byte TAWF Annex-B frames on stdin (from TailConnect's Phase 3 direct
// UDP + FEC fast-path) and decodes directly on the GPU via VA-API (AMD/Intel)
// with zero jitter buffer and DMA-BUF surface export (ready for zero-copy
// EGLImage / Wayland dmabuf scanout without Chromium's software-decode fallback
// or compositor triple-buffering).
//
// Modes:
//   --probe [--device PATH]         Print JSON decoder capabilities for the GPU
//   --bench-surface [--device PATH] Benchmark real VA-API surface + DMA-BUF export
//   --codec <h264|h265|av1>         Read TAWF frames from stdin and HW-decode them
//
// Builds standalone with just a C11 compiler + -ldl (uses dlopen for libva.so.2
// and libva-drm.so.2); when libavcodec-dev headers are present at compile time,
// enables in-process libavcodec VA-API hardware decoding as well.

#define _GNU_SOURCE
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <inttypes.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <unistd.h>

#if defined(__has_include)
#if __has_include(<libavcodec/avcodec.h>) && __has_include(<libavutil/hwcontext.h>) && __has_include(<libavutil/hwcontext_vaapi.h>)
#define TA_HAVE_LIBAV 1
#include <libavcodec/avcodec.h>
#include <libavutil/hwcontext.h>
#include <libavutil/hwcontext_vaapi.h>
#endif
#endif

// Minimal ABI-stable VA-API constants & types (frozen since libva 1.0).
typedef void *VADisplay;
typedef int VAStatus;
typedef unsigned int VASurfaceID;
typedef int VAProfile;
typedef int VAEntrypoint;

#define VA_STATUS_SUCCESS 0
#define VA_RT_FORMAT_YUV420 0x00000001
#define VA_EXPORT_SURFACE_READ_ONLY 0x0001
#define VA_EXPORT_SURFACE_SEPARATE_LAYERS 0x0004
#define VA_SURFACE_ATTRIB_MEM_TYPE_DRM_PRIME_2 0x40000000

// Standard VAProfile numeric values from va/va.h.
enum {
    TA_VAProfileH264Main = 6,
    TA_VAProfileH264High = 7,
    TA_VAProfileH264ConstrainedBaseline = 13,
    TA_VAProfileHEVCMain = 17,
    TA_VAProfileHEVCMain10 = 18,
    TA_VAProfileVP9Profile0 = 19,
    TA_VAProfileAV1Profile0 = 32,
};
enum {
    TA_VAEntrypointVLD = 1,
};

typedef struct {
    uint32_t fourcc;
    uint32_t width;
    uint32_t height;
    uint32_t num_objects;
    struct {
        int fd;
        uint32_t size;
        uint64_t drm_format_modifier;
    } objects[4];
    uint32_t num_layers;
    struct {
        uint32_t drm_format;
        uint32_t num_planes;
        uint32_t object_index[4];
        uint32_t offset[4];
        uint32_t pitch[4];
    } layers[4];
} TA_VADRMPRIMESurfaceDescriptor;

struct va_api {
    void *libva;
    void *libva_drm;
    VADisplay (*vaGetDisplayDRM)(int fd);
    VAStatus (*vaInitialize)(VADisplay dpy, int *major, int *minor);
    VAStatus (*vaTerminate)(VADisplay dpy);
    const char *(*vaQueryVendorString)(VADisplay dpy);
    int (*vaMaxNumProfiles)(VADisplay dpy);
    int (*vaMaxNumEntrypoints)(VADisplay dpy);
    VAStatus (*vaQueryConfigProfiles)(VADisplay dpy, VAProfile *list, int *num);
    VAStatus (*vaQueryConfigEntrypoints)(VADisplay dpy, VAProfile profile, VAEntrypoint *list, int *num);
    VAStatus (*vaCreateSurfaces)(VADisplay dpy, unsigned int fmt, unsigned int w, unsigned int h,
                                 VASurfaceID *surfaces, unsigned int num, void *attribs, unsigned int num_attribs);
    VAStatus (*vaDestroySurfaces)(VADisplay dpy, VASurfaceID *surfaces, int num);
    VAStatus (*vaSyncSurface)(VADisplay dpy, VASurfaceID render_target);
    VAStatus (*vaExportSurfaceHandle)(VADisplay dpy, VASurfaceID surface_id, uint32_t mem_type,
                                      uint32_t flags, void *descriptor);
};

static int64_t mono_ns(void) {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (int64_t)ts.tv_sec * 1000000000LL + ts.tv_nsec;
}

static bool load_va_api(struct va_api *api) {
    memset(api, 0, sizeof(*api));
    api->libva = dlopen("libva.so.2", RTLD_LAZY | RTLD_LOCAL);
    api->libva_drm = dlopen("libva-drm.so.2", RTLD_LAZY | RTLD_LOCAL);
    if (!api->libva || !api->libva_drm) return false;
#define LOAD_SYM(lib, name) \
    do { *(void **)(&api->name) = dlsym((lib), #name); if (!api->name) return false; } while (0)
    LOAD_SYM(api->libva_drm, vaGetDisplayDRM);
    LOAD_SYM(api->libva, vaInitialize);
    LOAD_SYM(api->libva, vaTerminate);
    LOAD_SYM(api->libva, vaQueryVendorString);
    LOAD_SYM(api->libva, vaMaxNumProfiles);
    LOAD_SYM(api->libva, vaMaxNumEntrypoints);
    LOAD_SYM(api->libva, vaQueryConfigProfiles);
    LOAD_SYM(api->libva, vaQueryConfigEntrypoints);
    LOAD_SYM(api->libva, vaCreateSurfaces);
    LOAD_SYM(api->libva, vaDestroySurfaces);
    LOAD_SYM(api->libva, vaSyncSurface);
    *(void **)(&api->vaExportSurfaceHandle) = dlsym(api->libva, "vaExportSurfaceHandle");
#undef LOAD_SYM
    return true;
}

static void unload_va_api(struct va_api *api) {
    if (api->libva_drm) dlclose(api->libva_drm);
    if (api->libva) dlclose(api->libva);
    memset(api, 0, sizeof(*api));
}

static int open_drm_node(const char *forced, char *chosen, size_t chosen_len) {
    if (forced && forced[0]) {
        int fd = open(forced, O_RDWR | O_CLOEXEC);
        if (fd >= 0) snprintf(chosen, chosen_len, "%s", forced);
        return fd;
    }
    for (int i = 128; i < 192; i++) {
        char path[64];
        snprintf(path, sizeof(path), "/dev/dri/renderD%d", i);
        int fd = open(path, O_RDWR | O_CLOEXEC);
        if (fd >= 0) {
            snprintf(chosen, chosen_len, "%s", path);
            return fd;
        }
    }
    return -1;
}

static bool profile_has_vld(const struct va_api *api, VADisplay dpy, VAProfile prof) {
    int max_ep = api->vaMaxNumEntrypoints(dpy);
    if (max_ep <= 0 || max_ep > 64) return false;
    VAEntrypoint eps[64];
    int n = 0;
    if (api->vaQueryConfigEntrypoints(dpy, prof, eps, &n) != VA_STATUS_SUCCESS) return false;
    for (int i = 0; i < n; i++) {
        if (eps[i] == TA_VAEntrypointVLD) return true;
    }
    return false;
}

static void json_escape(const char *s) {
    for (; s && *s; s++) {
        unsigned char c = (unsigned char)*s;
        if (c == '"' || c == '\\') printf("\\%c", c);
        else if (c >= 0x20) putchar(c);
    }
}

static int run_probe(const char *forced_dev) {
    struct va_api api;
    if (!load_va_api(&api)) {
        printf("{\"ok\":false,\"error\":\"libva unavailable\"}\n");
        return 3;
    }
    char path[64] = "";
    int drm_fd = open_drm_node(forced_dev, path, sizeof(path));
    if (drm_fd < 0) {
        unload_va_api(&api);
        printf("{\"ok\":false,\"error\":\"no DRM render node\"}\n");
        return 3;
    }
    VADisplay dpy = api.vaGetDisplayDRM(drm_fd);
    int major = 0, minor = 0;
    if (!dpy || api.vaInitialize(dpy, &major, &minor) != VA_STATUS_SUCCESS) {
        close(drm_fd);
        unload_va_api(&api);
        printf("{\"ok\":false,\"error\":\"vaInitialize failed\"}\n");
        return 3;
    }
    bool h264_high = profile_has_vld(&api, dpy, TA_VAProfileH264High);
    bool hevc_main = profile_has_vld(&api, dpy, TA_VAProfileHEVCMain);
    bool hevc_main10 = profile_has_vld(&api, dpy, TA_VAProfileHEVCMain10);
    bool av1 = profile_has_vld(&api, dpy, TA_VAProfileAV1Profile0);
    bool dmabuf = false;
    if (api.vaExportSurfaceHandle) {
        VASurfaceID surf = 0;
        if (api.vaCreateSurfaces(dpy, VA_RT_FORMAT_YUV420, 256, 144, &surf, 1, NULL, 0) == VA_STATUS_SUCCESS) {
            TA_VADRMPRIMESurfaceDescriptor desc;
            memset(&desc, 0, sizeof(desc));
            if (api.vaExportSurfaceHandle(dpy, surf, VA_SURFACE_ATTRIB_MEM_TYPE_DRM_PRIME_2,
                                          VA_EXPORT_SURFACE_READ_ONLY | VA_EXPORT_SURFACE_SEPARATE_LAYERS,
                                          &desc) == VA_STATUS_SUCCESS) {
                dmabuf = true;
                for (uint32_t i = 0; i < desc.num_objects && i < 4; i++) {
                    if (desc.objects[i].fd >= 0) close(desc.objects[i].fd);
                }
            }
            api.vaDestroySurfaces(dpy, &surf, 1);
        }
    }
    const char *vendor = api.vaQueryVendorString(dpy);
    printf("{\"ok\":true,\"device\":\"");
    json_escape(path);
    printf("\",\"driver\":\"");
    json_escape(vendor ? vendor : "");
    printf("\",\"va_version\":\"%d.%d\",\"h264_high_decode\":%s,\"hevc_decode\":%s,\"hevc_10bit_decode\":%s,\"av1_decode\":%s,\"dmabuf_zero_copy\":%s,\"in_process_libav\":%s}\n",
           major, minor,
           h264_high ? "true" : "false",
           hevc_main ? "true" : "false",
           hevc_main10 ? "true" : "false",
           av1 ? "true" : "false",
           dmabuf ? "true" : "false",
#ifdef TA_HAVE_LIBAV
           "true"
#else
           "false"
#endif
    );
    api.vaTerminate(dpy);
    close(drm_fd);
    unload_va_api(&api);
    return (h264_high || hevc_main) ? 0 : 3;
}

static int run_bench_surface(const char *forced_dev, int width, int height, int iters) {
    struct va_api api;
    if (!load_va_api(&api)) return 3;
    char path[64] = "";
    int drm_fd = open_drm_node(forced_dev, path, sizeof(path));
    if (drm_fd < 0) { unload_va_api(&api); return 3; }
    VADisplay dpy = api.vaGetDisplayDRM(drm_fd);
    int major = 0, minor = 0;
    if (!dpy || api.vaInitialize(dpy, &major, &minor) != VA_STATUS_SUCCESS) {
        close(drm_fd);
        unload_va_api(&api);
        return 3;
    }
    VASurfaceID surf = 0;
    if (api.vaCreateSurfaces(dpy, VA_RT_FORMAT_YUV420, (unsigned int)width, (unsigned int)height, &surf, 1, NULL, 0) != VA_STATUS_SUCCESS) {
        api.vaTerminate(dpy);
        close(drm_fd);
        unload_va_api(&api);
        return 4;
    }
    int64_t t0 = mono_ns();
    int exported = 0;
    for (int i = 0; i < iters; i++) {
        api.vaSyncSurface(dpy, surf);
        if (api.vaExportSurfaceHandle) {
            TA_VADRMPRIMESurfaceDescriptor desc;
            memset(&desc, 0, sizeof(desc));
            if (api.vaExportSurfaceHandle(dpy, surf, VA_SURFACE_ATTRIB_MEM_TYPE_DRM_PRIME_2,
                                          VA_EXPORT_SURFACE_READ_ONLY | VA_EXPORT_SURFACE_SEPARATE_LAYERS,
                                          &desc) == VA_STATUS_SUCCESS) {
                exported++;
                for (uint32_t j = 0; j < desc.num_objects && j < 4; j++) {
                    if (desc.objects[j].fd >= 0) close(desc.objects[j].fd);
                }
            }
        }
    }
    int64_t elapsed_us = (mono_ns() - t0) / 1000;
    printf("{\"ok\":true,\"width\":%d,\"height\":%d,\"iters\":%d,\"dmabuf_exports\":%d,\"total_us\":%" PRId64 ",\"avg_us\":%.2f}\n",
           width, height, iters, exported, elapsed_us, iters > 0 ? (double)elapsed_us / (double)iters : 0.0);
    api.vaDestroySurfaces(dpy, &surf, 1);
    api.vaTerminate(dpy);
    close(drm_fd);
    unload_va_api(&api);
    return 0;
}

static bool read_exact(int fd, uint8_t *dst, size_t n) {
    size_t got = 0;
    while (got < n) {
        ssize_t r = read(fd, dst + got, n - got);
        if (r < 0 && errno == EINTR) continue;
        if (r <= 0) return false;
        got += (size_t)r;
    }
    return true;
}

static uint32_t get_be32(const uint8_t *p) {
    return ((uint32_t)p[0] << 24) | ((uint32_t)p[1] << 16) | ((uint32_t)p[2] << 8) | (uint32_t)p[3];
}

static int run_tawf_decode(const char *forced_dev, const char *codec_arg) {
#ifdef TA_HAVE_LIBAV
    enum AVCodecID cid = AV_CODEC_ID_H264;
    if (!strcmp(codec_arg, "h265") || !strcmp(codec_arg, "hevc")) cid = AV_CODEC_ID_HEVC;
    else if (!strcmp(codec_arg, "av1")) cid = AV_CODEC_ID_AV1;

    const AVCodec *dec = avcodec_find_decoder(cid);
    if (!dec) return 3;
    AVCodecContext *ctx = avcodec_alloc_context3(dec);
    if (!ctx) return 5;
    ctx->flags |= AV_CODEC_FLAG_LOW_DELAY;
    ctx->flags2 |= AV_CODEC_FLAG2_FAST;
    ctx->thread_count = 1; // Frame-level low-latency decode (zero reordering delay).

    char path[64] = "";
    int drm_fd = open_drm_node(forced_dev, path, sizeof(path));
    if (drm_fd >= 0) close(drm_fd);
    AVBufferRef *hw_dev = NULL;
    if (path[0] && av_hwdevice_ctx_create(&hw_dev, AV_HWDEVICE_TYPE_VAAPI, path, NULL, 0) == 0) {
        ctx->hw_device_ctx = av_buffer_ref(hw_dev);
    }
    if (avcodec_open2(ctx, dec, NULL) < 0) {
        avcodec_free_context(&ctx);
        av_buffer_unref(&hw_dev);
        return 5;
    }

    AVPacket *pkt = av_packet_alloc();
    AVFrame *frame = av_frame_alloc();
    uint8_t *buf = NULL;
    size_t cap = 0;
    uint64_t frames = 0;
    int64_t total_decode_us = 0;

    uint8_t hdr[16];
    while (read_exact(STDIN_FILENO, hdr, sizeof(hdr))) {
        if (memcmp(hdr, "TAWF", 4) != 0) break;
        uint32_t len = get_be32(hdr + 12);
        if (len == 0 || len > 8 * 1024 * 1024) break;
        if (len > cap) {
            uint8_t *next = realloc(buf, len + AV_INPUT_BUFFER_PADDING_SIZE);
            if (!next) break;
            buf = next;
            cap = len;
        }
        if (!read_exact(STDIN_FILENO, buf, len)) break;
        memset(buf + len, 0, AV_INPUT_BUFFER_PADDING_SIZE);
        pkt->data = buf;
        pkt->size = (int)len;
        int64_t t0 = mono_ns();
        if (avcodec_send_packet(ctx, pkt) >= 0) {
            while (avcodec_receive_frame(ctx, frame) == 0) {
                total_decode_us += (mono_ns() - t0) / 1000;
                frames++;
                av_frame_unref(frame);
            }
        }
    }
    fprintf(stderr, "[tailassist-linux-viewer] decoded=%" PRIu64 " avg_decode_us=%.1f hw=%s\n",
            frames, frames ? (double)total_decode_us / (double)frames : 0.0, hw_dev ? "vaapi" : "cpu");
    free(buf);
    av_frame_free(&frame);
    av_packet_free(&pkt);
    avcodec_free_context(&ctx);
    av_buffer_unref(&hw_dev);
    return 0;
#else
    (void)forced_dev;
    (void)codec_arg;
    // Validate TAWF framing even when built without libavcodec-dev headers.
    uint8_t hdr[16];
    uint8_t *buf = NULL;
    size_t cap = 0;
    uint64_t frames = 0;
    while (read_exact(STDIN_FILENO, hdr, sizeof(hdr))) {
        if (memcmp(hdr, "TAWF", 4) != 0) return 5;
        uint32_t len = get_be32(hdr + 12);
        if (len == 0 || len > 8 * 1024 * 1024) return 5;
        if (len > cap) {
            uint8_t *next = realloc(buf, len);
            if (!next) return 5;
            buf = next;
            cap = len;
        }
        if (!read_exact(STDIN_FILENO, buf, len)) return 5;
        frames++;
    }
    free(buf);
    fprintf(stderr, "[tailassist-linux-viewer] parsed_tawf=%" PRIu64 " (build with libavcodec-dev for in-process VA-API decode)\n", frames);
    return 0;
#endif
}

int main(int argc, char **argv) {
    bool probe = false;
    bool bench = false;
    const char *device = NULL;
    const char *codec = "h264";
    int width = 2560, height = 1440, iters = 120;
    for (int i = 1; i < argc; i++) {
        if (!strcmp(argv[i], "--probe")) probe = true;
        else if (!strcmp(argv[i], "--bench-surface")) bench = true;
        else if (!strcmp(argv[i], "--device") && i + 1 < argc) device = argv[++i];
        else if (!strcmp(argv[i], "--codec") && i + 1 < argc) codec = argv[++i];
        else if (!strcmp(argv[i], "--iters") && i + 1 < argc) iters = atoi(argv[++i]);
        else if (!strcmp(argv[i], "--size") && i + 1 < argc) {
            (void)sscanf(argv[++i], "%dx%d", &width, &height);
        }
    }
    if (probe) return run_probe(device);
    if (bench) return run_bench_surface(device, width, height, iters);
    return run_tawf_decode(device, codec);
}
