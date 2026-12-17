// TailAssistLinuxCapture.c: native Linux screen capture + VA-API encode helper.
//
// Pipeline: PipeWire video stream (DMA-BUF preferred, MemFd/MemPtr fallback)
// -> VA-API video processing (RGB -> NV12 BT.709 limited range, scaling) on
// the GPU -> h264_vaapi (constrained baseline) or hevc_vaapi (Main), no
// B-frames, async depth 1 -> Annex-B access units on stdout framed with the
// 16-byte TAWF header the Windows helper (TailAssistWinCapture.cpp) uses.
//
//   TAWF header: "TAWF" | codec id (1 h264, 2 h265) | flags (1 key, 2 HDR) |
//   u16 BE capture->encoder output latency in 100 us units (0 unknown) |
//   u32 BE duration us | u32 BE payload length
//
// Control: newline-delimited JSON on stdin, e.g.
//   {"kind":"keyframe"}
//   {"kind":"tune","bitrate_kbps":8000,"target_fps":60}
//   {"kind":"tune","bitrate_kbps":8000,"target_fps":60,"max_width":1280,"max_height":720}
//   {"kind":"stop"}
// End of stdin also stops the helper.
//
// Modes:
//   --probe [--device PATH]       print {"h264":bool,"h265":bool,...}; exit 0 when
//                                 any encoder opens, 3 otherwise
//   --node ID [--pipewire-fd N]   capture PipeWire node ID; with --pipewire-fd the
//                                 stream uses that remote (xdg portal fd), else the
//                                 user's default PipeWire daemon
//   options: --fps N --bitrate KBPS --max-width W --max-height H
//            --codec h264|h265 --keepalive-ms N --device PATH --no-dmabuf
//            --rc vbr|cbr (default vbr, peak 1.35x) --verbose
//            --source-size WxH --source-max-fps N[/D]   (virtual monitors)
//
// Keyframes come on request; the scheduled IDR (GOP = fps * 20) is only a
// safety net. h264_vaapi/hevc_vaapi cannot change bitrate in place, so a tune
// reopens the encoder (the next frame is an IDR), at most once every 2 s,
// applying the latest requested value.
//
// The cursor is drawn by the compositor (portal/Mutter cursor mode
// "embedded"); this helper does not composite SPA_META_Cursor.
//
// Exit codes: 0 stopped, 2 usage, 3 no usable VA-API encoder, 4 PipeWire
// connection failed, 5 stream or encode failure.

#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <inttypes.h>
#include <signal.h>
#include <stdarg.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/uio.h>
#include <time.h>
#include <unistd.h>

#include <pipewire/pipewire.h>
#include <spa/buffer/meta.h>
#include <spa/param/video/format-utils.h>
#include <spa/pod/builder.h>
#include <spa/utils/result.h>

#include <libavcodec/avcodec.h>
#include <libavfilter/avfilter.h>
#include <libavfilter/buffersink.h>
#include <libavfilter/buffersrc.h>
#include <libavfilter/version.h>
#include <libavutil/hwcontext.h>
#include <libavutil/hwcontext_drm.h>
#include <libavutil/hwcontext_vaapi.h>
#include <libavutil/opt.h>
#include <libavutil/pixdesc.h>
#include <va/va.h>

#define HELPER_NAME "tailassist-linux-capture"

#ifndef AV_PROFILE_H264_HIGH
#define AV_PROFILE_H264_HIGH FF_PROFILE_H264_HIGH
#endif

// DRM fourcc and modifier constants (from drm_fourcc.h, kept local so the
// build does not need libdrm headers).
#define TA_FOURCC(a, b, c, d) \
    ((uint32_t)(a) | ((uint32_t)(b) << 8) | ((uint32_t)(c) << 16) | ((uint32_t)(d) << 24))
#define TA_DRM_FORMAT_XRGB8888 TA_FOURCC('X', 'R', '2', '4')
#define TA_DRM_FORMAT_ARGB8888 TA_FOURCC('A', 'R', '2', '4')
#define TA_DRM_FORMAT_XBGR8888 TA_FOURCC('X', 'B', '2', '4')
#define TA_DRM_FORMAT_ABGR8888 TA_FOURCC('A', 'B', '2', '4')
#define TA_DRM_FORMAT_MOD_LINEAR 0ULL
#define TA_DRM_FORMAT_MOD_INVALID 0x00ffffffffffffffULL

#define NSEC_PER_SEC 1000000000LL
#define NSEC_PER_MSEC 1000000LL
#define REINIT_MIN_INTERVAL_NS (2 * NSEC_PER_SEC)
#define MAX_FRAME_BYTES (8 * 1024 * 1024)
#define TIMING_SLOTS 32

enum { CODEC_H264 = 1, CODEC_H265 = 2, CODEC_AV1 = 3 };
enum { GRAPH_NONE = 0, GRAPH_DMABUF, GRAPH_SHM_GPU, GRAPH_SHM_CPU, GRAPH_SW_NVENC };
enum { BACKEND_VAAPI = 0, BACKEND_NVENC = 1 };

struct fmt_map {
    uint32_t spa;
    enum AVPixelFormat av;
    uint32_t drm;
};

static const struct fmt_map k_formats[] = {
    { SPA_VIDEO_FORMAT_BGRx, AV_PIX_FMT_BGR0, TA_DRM_FORMAT_XRGB8888 },
    { SPA_VIDEO_FORMAT_BGRA, AV_PIX_FMT_BGRA, TA_DRM_FORMAT_ARGB8888 },
    { SPA_VIDEO_FORMAT_RGBx, AV_PIX_FMT_RGB0, TA_DRM_FORMAT_XBGR8888 },
    { SPA_VIDEO_FORMAT_RGBA, AV_PIX_FMT_RGBA, TA_DRM_FORMAT_ABGR8888 },
};
#define N_FORMATS (sizeof(k_formats) / sizeof(k_formats[0]))

struct options {
    bool probe;
    bool verbose;
    bool no_dmabuf;
    bool cbr;
    bool baseline;
    bool chroma444;
    bool intra_refresh;
    uint32_t node_id;
    bool have_node;
    int pw_fd;
    int fps;
    int bitrate_kbps;
    int max_w, max_h;
    int codec;
    int keepalive_ms;
    const char *device;
    // Pinned stream size and maximum rate (GNOME sizes virtual monitors
    // from what the consumer negotiates).
    int src_w, src_h;
    uint32_t src_fps_num, src_fps_den;
};

struct timing_slot {
    int64_t pts;
    int64_t capture_ns;
};

struct app {
    struct options opt;
    int out_fd;
    int exit_code;

    // PipeWire
    struct pw_main_loop *loop;
    struct pw_context *context;
    struct pw_core *core;
    struct spa_hook core_listener;
    struct pw_stream *stream;
    struct spa_hook stream_listener;
    struct spa_source *stdin_src;
    struct spa_source *tick;
    struct spa_source *stats_timer;
    bool stream_was_streaming;

    // Negotiated format
    bool have_format;
    struct spa_video_info_raw info;
    const struct fmt_map *fmt;
    bool dmabuf;
    uint64_t modifier;
    uint64_t mods[4];
    int n_mods;

    // VA-API / NVENC / libav
    int backend;
    AVBufferRef *va_dev;
    AVBufferRef *drm_dev;
    VADisplay va_display;
    AVBufferRef *drm_frames;
    int drm_frames_w, drm_frames_h;
    enum AVPixelFormat drm_frames_fmt;
    AVFilterGraph *graph;
    AVFilterContext *src, *sink;
    int graph_kind, graph_w, graph_h, graph_out_w, graph_out_h;
    enum AVPixelFormat graph_fmt;
    bool shm_gpu_failed;
    const AVCodec *codec;
    AVCodecContext *enc;
    void *enc_frames;  // AVHWFramesContext the encoder was opened with
    int enc_kbps, enc_fps;
    int64_t last_reinit_ns;
    AVPacket *pkt;
    int encode_failures;

    // Latest converted NV12 frame (our own VA surface).
    AVFrame *latest;
    int64_t latest_capture_ns;
    bool latest_encoded;

    // Control state
    int target_fps;
    int want_kbps;
    int want_max_w, want_max_h;
    bool force_key;
    char ctl_buf[4096];
    size_t ctl_len;

    // Pacing
    double tokens;
    int64_t tok_ns;
    int64_t last_arrival_ns;
    int64_t src_interval_ns;  // smoothed interval between source frames
    int64_t defer_until_ns;   // when a held (too early) frame is encoded
    int64_t last_encode_ns;
    int64_t last_pts;
    struct timing_slot ring[TIMING_SLOTS];
    int ring_next;

    // Stats
    uint64_t st_paced;
    uint64_t st_in, st_conv, st_enc, st_repeat, st_keys, st_bytes, st_reinit, st_pts_meta;
    int64_t st_lat_sum_us, st_lat_max_us, st_conv_sum_us, st_enc_sum_us;
    uint64_t tot_enc;
};

static void logv(struct app *a, const char *fmt, ...) __attribute__((format(printf, 2, 3)));
static void logv(struct app *a, const char *fmt, ...) {
    if (a && !a->opt.verbose) return;
    va_list ap;
    va_start(ap, fmt);
    fprintf(stderr, "[" HELPER_NAME "] ");
    vfprintf(stderr, fmt, ap);
    fputc('\n', stderr);
    va_end(ap);
}

static void loge(const char *fmt, ...) __attribute__((format(printf, 1, 2)));
static void loge(const char *fmt, ...) {
    va_list ap;
    va_start(ap, fmt);
    fprintf(stderr, "[" HELPER_NAME "] ");
    vfprintf(stderr, fmt, ap);
    fputc('\n', stderr);
    va_end(ap);
}

static int64_t mono_ns(void) {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (int64_t)ts.tv_sec * NSEC_PER_SEC + ts.tv_nsec;
}

static void quit(struct app *a, int code) {
    if (a->exit_code == 0) a->exit_code = code;
    if (a->loop) pw_main_loop_quit(a->loop);
}


// ---------------------------------------------------------------------------
// Output

static void put_be32(uint8_t *p, uint32_t v) {
    p[0] = (uint8_t)(v >> 24);
    p[1] = (uint8_t)(v >> 16);
    p[2] = (uint8_t)(v >> 8);
    p[3] = (uint8_t)v;
}

static bool write_all_iov(int fd, struct iovec *iov, int n) {
    while (n > 0) {
        ssize_t w = writev(fd, iov, n);
        if (w < 0) {
            if (errno == EINTR) continue;
            return false;
        }
        while (n > 0 && (size_t)w >= iov->iov_len) {
            w -= (ssize_t)iov->iov_len;
            iov++;
            n--;
        }
        if (n > 0) {
            iov->iov_base = (uint8_t *)iov->iov_base + w;
            iov->iov_len -= (size_t)w;
        }
    }
    return true;
}

static bool write_tawf(struct app *a, bool key, uint16_t latency_units, uint32_t dur_us, const uint8_t *data, size_t len) {
    if (!data || len == 0 || len > MAX_FRAME_BYTES) return true;  // drop silently
    uint8_t hdr[16] = { 'T', 'A', 'W', 'F' };
    hdr[4] = a->opt.codec == CODEC_AV1 ? 3 : (a->opt.codec == CODEC_H265 ? 2 : 1);
    hdr[5] = (uint8_t)((key ? 1 : 0) | (a->opt.chroma444 ? 4 : 0));
    hdr[6] = (uint8_t)(latency_units >> 8);
    hdr[7] = (uint8_t)latency_units;
    put_be32(hdr + 8, dur_us ? dur_us : 16667);
    put_be32(hdr + 12, (uint32_t)len);
    struct iovec iov[2] = { { hdr, sizeof(hdr) }, { (void *)data, len } };
    return write_all_iov(a->out_fd, iov, 2);
}

// ---------------------------------------------------------------------------
// VA-API / NVENC device and encoder

static const char *codec_name(int codec) {
    if (codec == CODEC_AV1) return "av1_vaapi";
    return codec == CODEC_H265 ? "hevc_vaapi" : "h264_vaapi";
}

static const char *nvenc_codec_name(int codec) {
    if (codec == CODEC_AV1) return "av1_nvenc";
    return codec == CODEC_H265 ? "hevc_nvenc" : "h264_nvenc";
}

static int open_nvenc_ctx(struct app *a, AVCodecContext **out, const AVCodec *codec,
                          int w, int h, int fps, int kbps, bool quiet) {
    AVCodecContext *c = avcodec_alloc_context3(codec);
    if (!c) return AVERROR(ENOMEM);
    c->width = w;
    c->height = h;
    c->time_base = (AVRational){ 1, 1000000 };
    c->framerate = (AVRational){ fps, 1 };
    c->pix_fmt = (a && a->opt.chroma444) ? AV_PIX_FMT_YUV444P : AV_PIX_FMT_NV12;
    c->gop_size = fps * 20;
    c->max_b_frames = 0;
    c->bit_rate = (int64_t)kbps * 1000;
    c->color_primaries = AVCOL_PRI_BT709;
    c->color_trc = AVCOL_TRC_BT709;
    c->colorspace = AVCOL_SPC_BT709;
    c->color_range = AVCOL_RANGE_MPEG;
    bool cbr = a && a->opt.cbr;
    c->rc_max_rate = cbr ? c->bit_rate : (int64_t)kbps * 1350;
    int buf_kbits = kbps / 2 < 500 ? 500 : kbps / 2;
    c->rc_buffer_size = buf_kbits * 1000;

    AVDictionary *opts = NULL;
    av_dict_set(&opts, "preset", "p1", 0);
    av_dict_set(&opts, "tune", "ull", 0);
    av_dict_set(&opts, "zerolatency", "1", 0);
    av_dict_set(&opts, "rc", cbr ? "cbr" : "vbr", 0);
    if (codec->id == AV_CODEC_ID_H264) {
        av_dict_set(&opts, "profile", (a && a->opt.chroma444) ? "high444p" : ((a && a->opt.baseline) ? "baseline" : "high"), 0);
    } else if (codec->id == AV_CODEC_ID_HEVC) {
        av_dict_set(&opts, "profile", (a && a->opt.chroma444) ? "rext" : "main", 0);
    }
    int ret = avcodec_open2(c, codec, &opts);
    av_dict_free(&opts);
    if (ret < 0) {
        if (!quiet) loge("open %s %dx%d@%d %dkbps failed: %s", codec->name, w, h, fps, kbps, av_err2str(ret));
        avcodec_free_context(&c);
        return ret;
    }
    *out = c;
    return 0;
}

static bool nvenc_can_encode(const AVCodec *codec) {
    if (!codec) return false;
    AVCodecContext *c = NULL;
    if (open_nvenc_ctx(NULL, &c, codec, 256, 144, 30, 1000, true) == 0) {
        avcodec_free_context(&c);
        return true;
    }
    return false;
}

static int open_encoder_ctx(struct app *a, AVCodecContext **out, const AVCodec *codec, AVBufferRef *frames,
                            int w, int h, int fps, int kbps, bool quiet) {
    if (a && a->backend == BACKEND_NVENC) {
        return open_nvenc_ctx(a, out, codec, w, h, fps, kbps, quiet);
    }
    // Prefer H.264 High profile (CABAC + 8x8 transform, 0 B-frames) for ~15-25%
    // better visual quality per bit at identical latency; fall back to
    // Constrained Baseline only if the VA driver rejects High.
    const bool try_high = codec->id == AV_CODEC_ID_H264 && !(a && a->opt.baseline);
    for (int attempt = 0; attempt < (try_high ? 2 : 1); attempt++) {
        AVCodecContext *c = avcodec_alloc_context3(codec);
        if (!c) return AVERROR(ENOMEM);
        c->width = w;
        c->height = h;
        c->time_base = (AVRational){ 1, 1000000 };
        c->framerate = (AVRational){ fps, 1 };
        c->pix_fmt = AV_PIX_FMT_VAAPI;
        c->sw_pix_fmt = AV_PIX_FMT_NV12;
        c->hw_frames_ctx = av_buffer_ref(frames);
        c->gop_size = fps * 20;
        c->max_b_frames = 0;
        c->bit_rate = (int64_t)kbps * 1000;
        c->color_primaries = AVCOL_PRI_BT709;
        c->color_trc = AVCOL_TRC_BT709;
        c->colorspace = AVCOL_SPC_BT709;
        c->color_range = AVCOL_RANGE_MPEG;
        bool cbr = a && a->opt.cbr;
        // Peak-constrained VBR by default: CBR on radeonsi pads static frames with
        // filler NAL units up to the full bitrate.
        c->rc_max_rate = cbr ? c->bit_rate : (int64_t)kbps * 1350;
        int buf_kbits = kbps / 2 < 500 ? 500 : kbps / 2;
        c->rc_buffer_size = buf_kbits * 1000;
        c->rc_initial_buffer_occupancy = c->rc_buffer_size * 3 / 4;

        AVDictionary *opts = NULL;
        av_dict_set(&opts, "rc_mode", cbr ? "CBR" : "VBR", 0);
        av_dict_set(&opts, "async_depth", "1", 0);
        av_dict_set(&opts, "idr_interval", "0", 0);
        av_dict_set(&opts, "aud", "0", 0);
        if (a && a->opt.intra_refresh) {
            av_dict_set(&opts, "intra_refresh", "1", 0);
        }
        if (codec->id == AV_CODEC_ID_H264) {
            c->profile = (try_high && attempt == 0) ? AV_PROFILE_H264_HIGH : AV_PROFILE_H264_CONSTRAINED_BASELINE;
            av_dict_set(&opts, "sei", "0", 0);
        } else if (codec->id == AV_CODEC_ID_HEVC) {
            c->profile = AV_PROFILE_HEVC_MAIN;
            av_dict_set(&opts, "sei", "0", 0);
        }
        int ret = avcodec_open2(c, codec, &opts);
        av_dict_free(&opts);
        if (ret == 0) {
            *out = c;
            return 0;
        }
        avcodec_free_context(&c);
        if (!try_high || attempt > 0) {
            if (!quiet) loge("open %s %dx%d@%d %dkbps failed: %s", codec->name, w, h, fps, kbps, av_err2str(ret));
            return ret;
        }
    }
    return AVERROR(EINVAL);
}

static bool device_can_encode(AVBufferRef *dev, const AVCodec *codec) {
    AVBufferRef *frames = av_hwframe_ctx_alloc(dev);
    if (!frames) return false;
    AVHWFramesContext *fc = (AVHWFramesContext *)frames->data;
    fc->format = AV_PIX_FMT_VAAPI;
    fc->sw_format = AV_PIX_FMT_NV12;
    fc->width = 256;
    fc->height = 144;
    fc->initial_pool_size = 2;
    bool ok = false;
    if (av_hwframe_ctx_init(frames) >= 0) {
        AVCodecContext *c = NULL;
        if (open_encoder_ctx(NULL, &c, codec, frames, 256, 144, 30, 1000, true) == 0) {
            ok = true;
            avcodec_free_context(&c);
        }
    }
    av_buffer_unref(&frames);
    return ok;
}

// Opens the render node as a DRM device and derives VA-API from it. FFmpeg
// can derive VA-API from DRM but not the reverse, and DMA-BUF frames need a
// DRM frames context whose device the VA-API device came from, so that
// hwmap imports into this same VADisplay.
static AVBufferRef *open_va_device(const char *path) {
    AVBufferRef *drm = NULL, *dev = NULL;
    if (access(path, R_OK | W_OK) != 0) return NULL;
    if (av_hwdevice_ctx_create(&drm, AV_HWDEVICE_TYPE_DRM, path, NULL, 0) >= 0) {
        int ret = av_hwdevice_ctx_create_derived(&dev, AV_HWDEVICE_TYPE_VAAPI, drm, 0);
        av_buffer_unref(&drm);
        if (ret >= 0) return dev;
    }
    if (av_hwdevice_ctx_create(&dev, AV_HWDEVICE_TYPE_VAAPI, path, NULL, 0) < 0) return NULL;
    return dev;
}

static const char *va_vendor(AVBufferRef *dev) {
    AVHWDeviceContext *hd = (AVHWDeviceContext *)dev->data;
    AVVAAPIDeviceContext *vd = hd->hwctx;
    const char *s = vaQueryVendorString(vd->display);
    return s ? s : "";
}

static void json_escape_print(const char *s) {
    for (; *s; s++) {
        unsigned char ch = (unsigned char)*s;
        if (ch == '"' || ch == '\\') {
            printf("\\%c", ch);
        } else if (ch < 0x20) {
            printf("\\u%04x", ch);
        } else {
            putchar(ch);
        }
    }
}

// Picks the first render node whose VA driver can open the requested encoder.
static AVBufferRef *select_device(const char *forced, const AVCodec *codec, char *chosen, size_t chosen_len) {
    if (forced) {
        AVBufferRef *dev = open_va_device(forced);
        if (dev && device_can_encode(dev, codec)) {
            snprintf(chosen, chosen_len, "%s", forced);
            return dev;
        }
        av_buffer_unref(&dev);
        return NULL;
    }
    for (int i = 128; i < 192; i++) {
        char path[64];
        snprintf(path, sizeof(path), "/dev/dri/renderD%d", i);
        if (access(path, F_OK) != 0) continue;
        AVBufferRef *dev = open_va_device(path);
        if (!dev) continue;
        if (device_can_encode(dev, codec)) {
            snprintf(chosen, chosen_len, "%s", path);
            return dev;
        }
        av_buffer_unref(&dev);
    }
    return NULL;
}

static int run_probe(const struct options *opt) {
    const AVCodec *h264 = avcodec_find_encoder_by_name("h264_vaapi");
    const AVCodec *hevc = avcodec_find_encoder_by_name("hevc_vaapi");
    const AVCodec *av1 = avcodec_find_encoder_by_name("av1_vaapi");
    bool ok264 = false, ok265 = false, okAV1 = false, okNVENC = false;
    char dev_path[64] = "";
    const char *vendor = "";
    AVBufferRef *dev = NULL;
    if (h264) dev = select_device(opt->device, h264, dev_path, sizeof(dev_path));
    if (dev) {
        ok264 = true;
        ok265 = hevc && device_can_encode(dev, hevc);
        okAV1 = av1 && device_can_encode(dev, av1);
    } else if (hevc) {
        dev = select_device(opt->device, hevc, dev_path, sizeof(dev_path));
        ok265 = dev != NULL;
        if (dev) okAV1 = av1 && device_can_encode(dev, av1);
    }
    if (dev) {
        vendor = va_vendor(dev);
    } else {
        // Fallback probe for NVIDIA NVENC when VA-API encode is unavailable.
        const AVCodec *nv264 = avcodec_find_encoder_by_name("h264_nvenc");
        const AVCodec *nv265 = avcodec_find_encoder_by_name("hevc_nvenc");
        const AVCodec *nvAV1 = avcodec_find_encoder_by_name("av1_nvenc");
        ok264 = nvenc_can_encode(nv264);
        ok265 = nvenc_can_encode(nv265);
        okAV1 = nvenc_can_encode(nvAV1);
        okNVENC = ok264 || ok265 || okAV1;
        if (okNVENC) {
            snprintf(dev_path, sizeof(dev_path), "nvenc");
            vendor = "NVIDIA NVENC";
        }
    }
    printf("{\"h264\":%s,\"h265\":%s,\"av1\":%s,\"nvenc\":%s,\"h264_high\":true,\"device\":\"",
           ok264 ? "true" : "false", ok265 ? "true" : "false", okAV1 ? "true" : "false",
           okNVENC ? "true" : "false");
    json_escape_print(dev_path);
    printf("\",\"driver\":\"");
    json_escape_print(vendor);
    printf("\",\"pipewire\":\"");
    json_escape_print(pw_get_library_version());
    printf("\"}\n");
    fflush(stdout);
    av_buffer_unref(&dev);
    return (ok264 || ok265 || okAV1) ? 0 : 3;
}

// ---------------------------------------------------------------------------
// Filter graphs

static void graph_free(struct app *a) {
    if (a->graph) avfilter_graph_free(&a->graph);
    a->src = a->sink = NULL;
    a->graph_kind = GRAPH_NONE;
}

static void output_size(struct app *a, int src_w, int src_h, int *ow, int *oh) {
    int mw = a->want_max_w > 0 ? a->want_max_w : 3840;
    int mh = a->want_max_h > 0 ? a->want_max_h : 2160;
    if (src_w <= mw && src_h <= mh) {
        *ow = src_w & ~1;
        *oh = src_h & ~1;
    } else {
        double sw = (double)mw / src_w, sh = (double)mh / src_h;
        double s = sw < sh ? sw : sh;
        *ow = ((int)(src_w * s + 0.5)) & ~1;
        *oh = ((int)(src_h * s + 0.5)) & ~1;
    }
    if (*ow < 16) *ow = 16;
    if (*oh < 16) *oh = 16;
}

static int ensure_drm_frames(struct app *a, int w, int h, enum AVPixelFormat sw) {
    if (a->drm_frames && a->drm_frames_w == w && a->drm_frames_h == h && a->drm_frames_fmt == sw) return 0;
    av_buffer_unref(&a->drm_frames);
    if (!a->drm_dev) {
        // Returns the DRM device the VA-API device was derived from.
        int ret = av_hwdevice_ctx_create_derived(&a->drm_dev, AV_HWDEVICE_TYPE_DRM, a->va_dev, 0);
        if (ret < 0) {
            loge("derive DRM device: %s", av_err2str(ret));
            return ret;
        }
    }
    AVBufferRef *ref = av_hwframe_ctx_alloc(a->drm_dev);
    if (!ref) return AVERROR(ENOMEM);
    AVHWFramesContext *fc = (AVHWFramesContext *)ref->data;
    fc->format = AV_PIX_FMT_DRM_PRIME;
    fc->sw_format = sw;
    fc->width = w;
    fc->height = h;
    int ret = av_hwframe_ctx_init(ref);
    if (ret < 0) {
        loge("DRM frames context: %s", av_err2str(ret));
        av_buffer_unref(&ref);
        return ret;
    }
    a->drm_frames = ref;
    a->drm_frames_w = w;
    a->drm_frames_h = h;
    a->drm_frames_fmt = sw;
    return 0;
}

static int graph_build(struct app *a, int kind, int w, int h, enum AVPixelFormat sw) {
    graph_free(a);
    int ow, oh;
    output_size(a, w, h, &ow, &oh);
    char desc[512];
    const char *color = "out_color_matrix=bt709:out_color_primaries=bt709:out_color_transfer=bt709:out_range=tv";
    switch (kind) {
    case GRAPH_DMABUF:
        snprintf(desc, sizeof(desc), "hwmap=mode=read,scale_vaapi=w=%d:h=%d:format=nv12:%s", ow, oh, color);
        break;
    case GRAPH_SHM_GPU:
        snprintf(desc, sizeof(desc), "hwupload,scale_vaapi=w=%d:h=%d:format=nv12:%s", ow, oh, color);
        break;
    case GRAPH_SW_NVENC:
        snprintf(desc, sizeof(desc),
                 "scale=w=%d:h=%d:flags=bilinear:out_color_matrix=bt709:out_range=tv,format=%s",
                 ow, oh, a->opt.chroma444 ? "yuv444p" : "nv12");
        break;
    default:
        snprintf(desc, sizeof(desc),
                 "scale=w=%d:h=%d:flags=bilinear:out_color_matrix=bt709:out_range=tv,format=nv12,hwupload", ow, oh);
        break;
    }

    int ret;
    if (kind == GRAPH_DMABUF && (ret = ensure_drm_frames(a, w, h, sw)) < 0) return ret;

    a->graph = avfilter_graph_alloc();
    if (!a->graph) return AVERROR(ENOMEM);
    a->graph->nb_threads = 1;
    a->src = avfilter_graph_alloc_filter(a->graph, avfilter_get_by_name("buffer"), "in");
    a->sink = avfilter_graph_alloc_filter(a->graph, avfilter_get_by_name("buffersink"), "out");
    if (!a->src || !a->sink) {
        graph_free(a);
        return AVERROR(ENOMEM);
    }
    AVBufferSrcParameters *p = av_buffersrc_parameters_alloc();
    if (!p) {
        graph_free(a);
        return AVERROR(ENOMEM);
    }
    p->format = kind == GRAPH_DMABUF ? AV_PIX_FMT_DRM_PRIME : sw;
    p->width = w;
    p->height = h;
    p->time_base = (AVRational){ 1, 1000000 };
    p->sample_aspect_ratio = (AVRational){ 1, 1 };
#if LIBAVFILTER_VERSION_INT >= AV_VERSION_INT(10, 4, 100)
    // FFmpeg 7.1+. Older versions take these from each frame, which sets them too.
    p->color_space = AVCOL_SPC_RGB;
    p->color_range = AVCOL_RANGE_JPEG;
#endif
    if (kind == GRAPH_DMABUF) p->hw_frames_ctx = a->drm_frames;
    ret = av_buffersrc_parameters_set(a->src, p);
    av_free(p);
    if (ret >= 0) ret = avfilter_init_str(a->src, NULL);
    if (ret >= 0) ret = avfilter_init_str(a->sink, NULL);
    if (ret < 0) {
        loge("buffer filters: %s", av_err2str(ret));
        graph_free(a);
        return ret;
    }

    AVFilterInOut *inputs = NULL, *outputs = NULL;
    // hwupload needs its device before initialisation, so create the filters,
    // attach the VA-API device, then initialise and link them.
    AVFilterGraphSegment *seg = NULL;
    ret = avfilter_graph_segment_parse(a->graph, desc, 0, &seg);
    if (ret >= 0) ret = avfilter_graph_segment_create_filters(seg, 0);
    if (ret >= 0) {
        for (size_t ci = 0; ci < seg->nb_chains; ci++) {
            AVFilterChain *ch = seg->chains[ci];
            for (size_t fi = 0; fi < ch->nb_filters; fi++) {
                AVFilterContext *f = ch->filters[fi]->filter;
                if (!f) continue;
                if (!strcmp(f->filter->name, "hwupload") || !strcmp(f->filter->name, "hwmap")) {
                    f->hw_device_ctx = av_buffer_ref(a->va_dev);
                }
                if (!strcmp(f->filter->name, "scale_vaapi") || !strcmp(f->filter->name, "hwupload")) {
                    // The latest output frame is held for keepalive and
                    // keyframe repeats while the encoder holds another.
                    f->extra_hw_frames = 4;
                }
            }
        }
        ret = avfilter_graph_segment_apply(seg, 0, &inputs, &outputs);
    }
    avfilter_graph_segment_free(&seg);
    // The chain's open pads come back unlinked: wire them to buffer/buffersink.
    if (ret >= 0 && (!inputs || !outputs || inputs->next || outputs->next)) ret = AVERROR(EINVAL);
    if (ret >= 0) ret = avfilter_link(a->src, 0, inputs->filter_ctx, (unsigned)inputs->pad_idx);
    if (ret >= 0) ret = avfilter_link(outputs->filter_ctx, (unsigned)outputs->pad_idx, a->sink, 0);
    avfilter_inout_free(&outputs);
    avfilter_inout_free(&inputs);
    if (ret < 0) {
        loge("build graph \"%s\": %s", desc, av_err2str(ret));
        graph_free(a);
        return ret;
    }
    ret = avfilter_graph_config(a->graph, NULL);
    if (ret < 0) {
        loge("configure graph \"%s\": %s", desc, av_err2str(ret));
        graph_free(a);
        return ret;
    }
    a->graph_kind = kind;
    a->graph_w = w;
    a->graph_h = h;
    a->graph_fmt = sw;
    a->graph_out_w = ow;
    a->graph_out_h = oh;
    logv(a, "graph %s %dx%d %s -> %dx%d nv12",
         kind == GRAPH_DMABUF ? "dmabuf" : (kind == GRAPH_SHM_GPU ? "shm-gpu" : "shm-cpu"), w, h,
         av_get_pix_fmt_name(sw), ow, oh);
    return 0;
}

static bool graph_matches(struct app *a, int kind, int w, int h, enum AVPixelFormat sw) {
    if (!a->graph || a->graph_kind != kind || a->graph_w != w || a->graph_h != h || a->graph_fmt != sw) return false;
    int ow, oh;
    output_size(a, w, h, &ow, &oh);
    return ow == a->graph_out_w && oh == a->graph_out_h;
}

// Pushes one frame through the graph and returns the converted NV12 frame.
static int graph_run(struct app *a, AVFrame *in, AVFrame **out) {
    int ret = av_buffersrc_add_frame_flags(a->src, in, AV_BUFFERSRC_FLAG_KEEP_REF);
    if (ret < 0) return ret;
    AVFrame *f = av_frame_alloc();
    if (!f) return AVERROR(ENOMEM);
    ret = av_buffersink_get_frame(a->sink, f);
    if (ret < 0) {
        av_frame_free(&f);
        return ret;
    }
    // Drain anything else (should not happen with 1:1 filters).
    AVFrame *extra = av_frame_alloc();
    while (extra && av_buffersink_get_frame(a->sink, extra) >= 0) {
        av_frame_free(&f);
        f = extra;
        extra = av_frame_alloc();
    }
    av_frame_free(&extra);
    *out = f;
    return 0;
}

// ---------------------------------------------------------------------------
// Encoding

static void ring_put(struct app *a, int64_t pts, int64_t capture_ns) {
    a->ring[a->ring_next].pts = pts;
    a->ring[a->ring_next].capture_ns = capture_ns;
    a->ring_next = (a->ring_next + 1) % TIMING_SLOTS;
}

static int64_t ring_capture(struct app *a, int64_t pts) {
    for (int i = 0; i < TIMING_SLOTS; i++) {
        if (a->ring[i].capture_ns && a->ring[i].pts == pts) return a->ring[i].capture_ns;
    }
    return 0;
}

static int reopen_encoder(struct app *a, AVBufferRef *frames, int w, int h) {
    int64_t t0 = mono_ns();
    if (a->enc) avcodec_free_context(&a->enc);
    a->enc_frames = NULL;
    int ret = open_encoder_ctx(a, &a->enc, a->codec, frames, w, h, a->target_fps, a->want_kbps, false);
    if (ret < 0) return ret;
    a->enc_frames = frames ? (void *)frames->data : NULL;
    a->enc_kbps = a->want_kbps;
    a->enc_fps = a->target_fps;
    a->st_reinit++;
    logv(a, "encoder %s %dx%d @%d fps %d kbps %s (opened in %.1f ms)", a->codec->name, w, h, a->enc_fps,
         a->enc_kbps, a->opt.cbr ? "CBR" : "VBR", (double)(mono_ns() - t0) / 1e6);
    return 0;
}

// Removes filler-data NAL units (H.264 type 12, HEVC type 38) that some
// drivers insert to hold a constant bitrate. Returns the new length.
static size_t strip_filler(uint8_t *p, size_t len, bool hevc) {
    size_t r = 0, w = 0;
    bool any = false;
    while (r + 3 <= len) {
        // Find the start code at r (3 or 4 bytes).
        size_t sc = 0;
        if (p[r] == 0 && p[r + 1] == 0 && p[r + 2] == 1) {
            sc = 3;
        } else if (r + 4 <= len && p[r] == 0 && p[r + 1] == 0 && p[r + 2] == 0 && p[r + 3] == 1) {
            sc = 4;
        } else {
            return any ? w : len;  // not Annex-B at a NAL boundary; leave untouched
        }
        size_t nal = r + sc;
        size_t next = nal;
        while (next + 3 <= len && !(p[next] == 0 && p[next + 1] == 0 && (p[next + 2] == 1 || (next + 4 <= len && p[next + 2] == 0 && p[next + 3] == 1)))) {
            next++;
        }
        if (next + 3 > len) next = len;
        int type = nal < len ? (hevc ? (p[nal] >> 1) & 0x3f : p[nal] & 0x1f) : -1;
        bool filler = hevc ? type == 38 : type == 12;
        if (filler) {
            any = true;
        } else {
            if (w != r) memmove(p + w, p + r, next - r);
            w += next - r;
        }
        r = next;
    }
    return any ? w : len;
}

static void drain_packets(struct app *a) {
    for (;;) {
        int ret = avcodec_receive_packet(a->enc, a->pkt);
        if (ret == AVERROR(EAGAIN) || ret == AVERROR_EOF) return;
        if (ret < 0) {
            loge("receive packet: %s", av_err2str(ret));
            a->encode_failures++;
            return;
        }
        int64_t now = mono_ns();
        int64_t cap = ring_capture(a, a->pkt->pts);
        uint16_t units = 0;
        if (cap > 0 && now >= cap) {
            int64_t us = (now - cap) / 1000;
            int64_t u = us / 100;
            if (u < 1) u = 1;
            if (u > 0xFFFF) u = 0xFFFF;
            units = (uint16_t)u;
            a->st_lat_sum_us += us;
            if (us > a->st_lat_max_us) a->st_lat_max_us = us;
        }
        bool key = (a->pkt->flags & AV_PKT_FLAG_KEY) != 0;
        uint32_t dur_us = (uint32_t)(1000000 / (a->target_fps > 0 ? a->target_fps : 60));
        size_t size = (size_t)a->pkt->size;
        if (size > 0 && av_packet_make_writable(a->pkt) >= 0) {
            size = strip_filler(a->pkt->data, size, a->opt.codec == CODEC_H265);
        }
        if (size == 0) {
            av_packet_unref(a->pkt);
            continue;
        }
        if (!write_tawf(a, key, units, dur_us, a->pkt->data, size)) {
            av_packet_unref(a->pkt);
            logv(a, "stdout closed; stopping");
            quit(a, 0);
            return;
        }
        a->st_enc++;
        a->tot_enc++;
        if (key) a->st_keys++;
        a->st_bytes += (uint64_t)size;
        av_packet_unref(a->pkt);
    }
}

static void encode_latest(struct app *a, int64_t now, bool repeat) {
    if (!a->latest) return;
    AVBufferRef *frames = a->latest->hw_frames_ctx;
    if (a->backend == BACKEND_VAAPI && !frames) return;
    void *frames_key = frames ? (void *)frames->data : NULL;
    bool mismatch = !a->enc || a->enc_frames != frames_key ||
                    a->enc->width != a->latest->width || a->enc->height != a->latest->height;
    bool want_retune = a->enc && (a->want_kbps != a->enc_kbps || a->target_fps != a->enc_fps);
    bool retune_reopen = false;
    if (want_retune && !mismatch) {
        if (a->backend == BACKEND_NVENC) {
            // NVENC applies live bitrate updates in-place without reopening or
            // forcing an IDR keyframe burst.
            a->enc->bit_rate = (int64_t)a->want_kbps * 1000;
            a->enc->rc_max_rate = a->opt.cbr ? a->enc->bit_rate : (int64_t)a->want_kbps * 1350;
            int buf_kbits = a->want_kbps / 2 < 500 ? 500 : a->want_kbps / 2;
            a->enc->rc_buffer_size = buf_kbits * 1000;
            a->enc_kbps = a->want_kbps;
            a->enc_fps = a->target_fps;
        } else {
            // On VA-API, ignore minor bitrate jitter (<15% delta) so BWE micro-
            // adjustments do not trigger expensive encoder reopens + IDR bursts.
            int diff = a->want_kbps > a->enc_kbps ? a->want_kbps - a->enc_kbps : a->enc_kbps - a->want_kbps;
            bool major_bitrate = a->enc_kbps > 0 && (diff * 100 >= a->enc_kbps * 15);
            if ((major_bitrate || a->target_fps != a->enc_fps) &&
                (a->last_reinit_ns == 0 || now - a->last_reinit_ns >= REINIT_MIN_INTERVAL_NS)) {
                retune_reopen = true;
            }
        }
    }
    if (mismatch || retune_reopen) {
        if (retune_reopen) a->last_reinit_ns = now;
        if (reopen_encoder(a, frames, a->latest->width, a->latest->height) < 0) {
            // Not exit 3: the device works, this size or setting does not.
            quit(a, 5);
            return;
        }
    }
    AVFrame *f = av_frame_alloc();
    if (!f || av_frame_ref(f, a->latest) < 0) {
        av_frame_free(&f);
        return;
    }
    int64_t pts = now / 1000;
    if (pts <= a->last_pts) pts = a->last_pts + 1;
    a->last_pts = pts;
    f->pts = pts;
    f->pict_type = AV_PICTURE_TYPE_NONE;
    if (a->force_key) {
        f->pict_type = AV_PICTURE_TYPE_I;
        f->flags |= AV_FRAME_FLAG_KEY;
        a->force_key = false;
    }
    ring_put(a, pts, repeat ? now : a->latest_capture_ns);
    int64_t t0 = mono_ns();
    int ret = avcodec_send_frame(a->enc, f);
    av_frame_free(&f);
    if (ret < 0) {
        loge("send frame: %s", av_err2str(ret));
        if (++a->encode_failures > 30) quit(a, 5);
        // Reopen on the next frame.
        avcodec_free_context(&a->enc);
        a->enc_frames = NULL;
        return;
    }
    drain_packets(a);
    a->st_enc_sum_us += (mono_ns() - t0) / 1000;
    if (repeat) a->st_repeat++;
    a->last_encode_ns = now;
    a->latest_encoded = true;
}

static int64_t frame_period_ns(struct app *a) { return NSEC_PER_SEC / (a->target_fps > 0 ? a->target_fps : 60); }

// Token-bucket pacing: tokens accrue at target_fps (plus PACE_HEADROOM) and
// each encode spends one. Up to PACE_BURST tokens are banked and an encode
// may borrow PACE_BORROW, so a source at the target rate with jitter never
// waits. The headroom matters when source and target rates are equal: after
// any wait (start-up burst, a late frame) the phase offset would otherwise
// persist forever and every frame would wait the same few milliseconds. The
// long-run rate stays within PACE_HEADROOM of the target, and an idle period
// cannot turn into a burst.
#define PACE_BURST 1.5
#define PACE_BORROW 0.1
#define PACE_HEADROOM 1.05

static double pace_tokens(struct app *a, int64_t now) {
    if (a->tok_ns == 0) return PACE_BURST;
    double t = a->tokens + PACE_HEADROOM * (double)(now - a->tok_ns) / (double)frame_period_ns(a);
    return t > PACE_BURST ? PACE_BURST : t;
}

static bool pace_allow(struct app *a, int64_t now, bool force) {
    double t = pace_tokens(a, now);
    if (!force && t < 1.0 - PACE_BORROW) return false;
    t -= 1.0;
    a->tokens = t < -PACE_BORROW ? -PACE_BORROW : t;
    a->tok_ns = now;
    return true;
}

static int64_t pace_ready_at(struct app *a, int64_t now) {
    double t = pace_tokens(a, now);
    if (t >= 1.0 - PACE_BORROW) return now;
    return now + (int64_t)((1.0 - PACE_BORROW - t) * (double)frame_period_ns(a) / PACE_HEADROOM) + 1000;
}

// When the next keepalive repeat is due. A repeat only fills a gap: it waits
// for keepalive_ms after the last output and also until the source looks
// idle (no new frame for 1.5 of its smoothed interval). Without the second
// condition a source slower than the keepalive (say 46 fps against a 16 ms
// keepalive) would get a repeat in nearly every gap and double the output.
static int64_t repeat_due_at(struct app *a) {
    int64_t keep = (int64_t)a->opt.keepalive_ms * NSEC_PER_MSEC;
    int64_t due = a->last_encode_ns + keep;
    int64_t quiet = a->src_interval_ns * 3 / 2;
    if (quiet < keep) quiet = keep;
    if (a->last_arrival_ns && a->last_arrival_ns + quiet > due) due = a->last_arrival_ns + quiet;
    return due;
}

static void schedule_tick(struct app *a) {
    if (!a->tick || !a->latest) return;
    int64_t now = mono_ns();
    int64_t next = 0;
    if (!a->latest_encoded) {
        next = pace_ready_at(a, now);
        if (a->defer_until_ns > next) next = a->defer_until_ns;
    } else if (a->opt.keepalive_ms > 0) {
        next = repeat_due_at(a);
        int64_t ready = pace_ready_at(a, now);
        if (ready > next) next = ready;
    }
    struct timespec ts = { 0, 0 };
    if (next > 0) {
        if (next <= now) next = now + 1000;
        ts.tv_sec = next / NSEC_PER_SEC;
        ts.tv_nsec = next % NSEC_PER_SEC;
    }
    pw_loop_update_timer(pw_main_loop_get_loop(a->loop), a->tick, &ts, NULL, true);
}

static void on_tick(void *data, uint64_t expirations) {
    (void)expirations;
    struct app *a = data;
    int64_t now = mono_ns();
    if (a->latest) {
        if (!a->latest_encoded) {
            if (now + 200000 >= a->defer_until_ns && pace_allow(a, now, false)) encode_latest(a, now, false);
        } else if (a->opt.keepalive_ms > 0 && now + NSEC_PER_MSEC >= repeat_due_at(a)) {
            // A repeat does not spend a token: a real frame arriving right
            // after it must not wait.
            if (pace_tokens(a, now) >= 1.0 - PACE_BORROW) encode_latest(a, now, true);
        }
    }
    schedule_tick(a);
}

static void after_new_frame(struct app *a) {
    int64_t now = mono_ns();
    if (a->last_arrival_ns) {
        int64_t dt = now - a->last_arrival_ns;
        if (dt < NSEC_PER_MSEC) dt = NSEC_PER_MSEC;
        if (dt > 100 * NSEC_PER_MSEC) dt = 100 * NSEC_PER_MSEC;
        a->src_interval_ns = a->src_interval_ns ? (a->src_interval_ns * 4 + dt) / 5 : dt;
    }
    a->last_arrival_ns = now;
    a->defer_until_ns = 0;
    if (pace_allow(a, now, a->force_key)) {
        encode_latest(a, now, false);
    } else {
        // Too early. When the source is faster than the target, the next
        // frame usually arrives in time for the next token and supersedes
        // this one, so do not hold it for the token: hold it only as long as
        // a newer frame is expected, then encode it anyway (it may be the
        // last change before the screen goes idle), at most one period late.
        a->st_paced++;
        int64_t ready = pace_ready_at(a, now);
        int64_t expect = a->src_interval_ns ? now + a->src_interval_ns * 3 / 2 : ready;
        int64_t limit = ready + frame_period_ns(a);
        a->defer_until_ns = expect < limit ? expect : limit;
    }
    schedule_tick(a);
}

// ---------------------------------------------------------------------------
// PipeWire format negotiation

static int a_opt_src_w, a_opt_src_h;
static uint32_t a_opt_src_fps_num, a_opt_src_fps_den;

static const struct spa_pod *build_format(struct spa_pod_builder *b, const struct fmt_map *f, const uint64_t *mods,
                                          int n_mods, bool fixed_mod, int fps) {
    struct spa_pod_frame fr[2];
    spa_pod_builder_push_object(b, &fr[0], SPA_TYPE_OBJECT_Format, SPA_PARAM_EnumFormat);
    spa_pod_builder_add(b, SPA_FORMAT_mediaType, SPA_POD_Id(SPA_MEDIA_TYPE_video), 0);
    spa_pod_builder_add(b, SPA_FORMAT_mediaSubtype, SPA_POD_Id(SPA_MEDIA_SUBTYPE_raw), 0);
    spa_pod_builder_add(b, SPA_FORMAT_VIDEO_format, SPA_POD_Id(f->spa), 0);
    if (n_mods > 0) {
        if (fixed_mod) {
            spa_pod_builder_prop(b, SPA_FORMAT_VIDEO_modifier, SPA_POD_PROP_FLAG_MANDATORY);
            spa_pod_builder_long(b, (int64_t)mods[0]);
        } else {
            spa_pod_builder_prop(b, SPA_FORMAT_VIDEO_modifier,
                                 SPA_POD_PROP_FLAG_MANDATORY | SPA_POD_PROP_FLAG_DONT_FIXATE);
            spa_pod_builder_push_choice(b, &fr[1], SPA_CHOICE_Enum, 0);
            spa_pod_builder_long(b, (int64_t)mods[0]);
            for (int i = 0; i < n_mods; i++) spa_pod_builder_long(b, (int64_t)mods[i]);
            spa_pod_builder_pop(b, &fr[1]);
        }
    }
    if (a_opt_src_w > 0 && a_opt_src_h > 0) {
        spa_pod_builder_add(b, SPA_FORMAT_VIDEO_size,
                            SPA_POD_Rectangle(&SPA_RECTANGLE((uint32_t)a_opt_src_w, (uint32_t)a_opt_src_h)), 0);
    } else {
        spa_pod_builder_add(b, SPA_FORMAT_VIDEO_size,
                            SPA_POD_CHOICE_RANGE_Rectangle(&SPA_RECTANGLE(1920, 1080), &SPA_RECTANGLE(1, 1),
                                                           &SPA_RECTANGLE(16384, 16384)),
                            0);
    }
    if (a_opt_src_fps_num > 0 && a_opt_src_fps_den > 0) {
        spa_pod_builder_add(b, SPA_FORMAT_VIDEO_maxFramerate,
                            SPA_POD_Fraction(&SPA_FRACTION(a_opt_src_fps_num, a_opt_src_fps_den)), 0);
    }
    spa_pod_builder_add(b, SPA_FORMAT_VIDEO_framerate,
                        SPA_POD_CHOICE_RANGE_Fraction(&SPA_FRACTION((uint32_t)fps, 1), &SPA_FRACTION(0, 1),
                                                      &SPA_FRACTION(360, 1)),
                        0);
    return spa_pod_builder_pop(b, &fr[0]);
}

// EnumFormat list: DMA-BUF variants first (modifier property is mandatory, so
// producers without DMA-BUF skip them), then plain shared memory variants.
static int build_enum_formats(struct app *a, struct spa_pod_builder *b, const struct spa_pod **params, int max,
                              const struct fmt_map *fixed_fmt, uint64_t fixed_mod) {
    int n = 0;
    if (fixed_fmt && n < max) {
        params[n++] = build_format(b, fixed_fmt, &fixed_mod, 1, true, a->target_fps);
    }
    if (a->n_mods > 0) {
        for (size_t i = 0; i < N_FORMATS && n < max; i++) {
            params[n++] = build_format(b, &k_formats[i], a->mods, a->n_mods, false, a->target_fps);
        }
    }
    for (size_t i = 0; i < N_FORMATS && n < max; i++) {
        params[n++] = build_format(b, &k_formats[i], NULL, 0, false, a->target_fps);
    }
    return n;
}

static void renegotiate(struct app *a, const struct fmt_map *fixed_fmt, uint64_t fixed_mod) {
    uint8_t buffer[8192];
    struct spa_pod_builder b = SPA_POD_BUILDER_INIT(buffer, sizeof(buffer));
    const struct spa_pod *params[16];
    int n = build_enum_formats(a, &b, params, 16, fixed_fmt, fixed_mod);
    pw_stream_update_params(a->stream, params, (uint32_t)n);
}

static void drop_modifier(struct app *a, uint64_t mod) {
    int j = 0;
    for (int i = 0; i < a->n_mods; i++) {
        if (a->mods[i] != mod) a->mods[j++] = a->mods[i];
    }
    a->n_mods = j;
}

static const struct fmt_map *find_format(uint32_t spa) {
    for (size_t i = 0; i < N_FORMATS; i++) {
        if (k_formats[i].spa == spa) return &k_formats[i];
    }
    return NULL;
}

static void on_param_changed(void *data, uint32_t id, const struct spa_pod *param) {
    struct app *a = data;
    if (param == NULL || id != SPA_PARAM_Format) return;
    uint32_t media_type, media_subtype;
    if (spa_format_parse(param, &media_type, &media_subtype) < 0) return;
    if (media_type != SPA_MEDIA_TYPE_video || media_subtype != SPA_MEDIA_SUBTYPE_raw) return;
    struct spa_video_info_raw info;
    spa_zero(info);
    if (spa_format_video_raw_parse(param, &info) < 0) {
        loge("unparseable video format");
        quit(a, 5);
        return;
    }
    const struct fmt_map *fmt = find_format(info.format);
    if (!fmt) {
        loge("unsupported video format %u", info.format);
        quit(a, 5);
        return;
    }
    const struct spa_pod_prop *mod_prop = spa_pod_find_prop(param, NULL, SPA_FORMAT_VIDEO_modifier);
    if (mod_prop && (mod_prop->flags & SPA_POD_PROP_FLAG_DONT_FIXATE)) {
        // The producer offered several modifiers: choose ours in preference
        // order and renegotiate with exactly that one.
        uint32_t n_vals = 0, choice = 0;
        const struct spa_pod *vals = spa_pod_get_values(&mod_prop->value, &n_vals, &choice);
        const uint64_t *offered = SPA_POD_BODY_CONST(vals);
        uint64_t pick = 0;
        bool found = false;
        for (int i = 0; i < a->n_mods && !found; i++) {
            for (uint32_t k = choice == SPA_CHOICE_None ? 0 : 1; k < n_vals; k++) {
                if (offered[k] == a->mods[i]) {
                    pick = a->mods[i];
                    found = true;
                    break;
                }
            }
        }
        if (!found && n_vals > 0) pick = offered[0];
        logv(a, "fixating modifier 0x%" PRIx64 " for %s (%u offered)", pick, av_get_pix_fmt_name(fmt->av), n_vals);
        renegotiate(a, fmt, pick);
        return;
    }

    a->info = info;
    a->fmt = fmt;
    a->have_format = true;
    a->dmabuf = mod_prop != NULL;
    a->modifier = info.modifier;
    logv(a, "format %s %ux%u %s modifier=0x%" PRIx64 " framerate=%u/%u max=%u/%u", av_get_pix_fmt_name(fmt->av),
         info.size.width, info.size.height, a->dmabuf ? "dmabuf" : "shm", a->modifier, info.framerate.num,
         info.framerate.denom, info.max_framerate.num, info.max_framerate.denom);

    uint8_t buffer[1024];
    struct spa_pod_builder b = SPA_POD_BUILDER_INIT(buffer, sizeof(buffer));
    const struct spa_pod *params[2];
    int types = a->dmabuf ? (1 << SPA_DATA_DmaBuf) : ((1 << SPA_DATA_MemFd) | (1 << SPA_DATA_MemPtr));
    params[0] = spa_pod_builder_add_object(&b, SPA_TYPE_OBJECT_ParamBuffers, SPA_PARAM_Buffers,
                                           SPA_PARAM_BUFFERS_dataType, SPA_POD_CHOICE_FLAGS_Int(types));
    params[1] = spa_pod_builder_add_object(&b, SPA_TYPE_OBJECT_ParamMeta, SPA_PARAM_Meta, SPA_PARAM_META_type,
                                           SPA_POD_Id(SPA_META_Header), SPA_PARAM_META_size,
                                           SPA_POD_Int(sizeof(struct spa_meta_header)));
    pw_stream_update_params(a->stream, params, 2);
}

static void on_state_changed(void *data, enum pw_stream_state old, enum pw_stream_state state, const char *error) {
    (void)old;
    struct app *a = data;
    logv(a, "stream state %s%s%s", pw_stream_state_as_string(state), error ? ": " : "", error ? error : "");
    if (state == PW_STREAM_STATE_STREAMING) a->stream_was_streaming = true;
    if (state == PW_STREAM_STATE_ERROR) {
        loge("stream error: %s", error ? error : "unknown");
        quit(a, 5);
    } else if (state == PW_STREAM_STATE_UNCONNECTED && a->stream_was_streaming) {
        logv(a, "stream ended");
        quit(a, 0);
    }
}

static void free_drm_desc(void *opaque, uint8_t *data) {
    (void)opaque;
    av_free(data);
}

static int ingest_dmabuf(struct app *a, struct spa_buffer *buf, AVFrame **out) {
    int w = (int)a->info.size.width, h = (int)a->info.size.height;
    if (!graph_matches(a, GRAPH_DMABUF, w, h, a->fmt->av)) {
        int ret = graph_build(a, GRAPH_DMABUF, w, h, a->fmt->av);
        if (ret < 0) return ret;
    }
    AVDRMFrameDescriptor *desc = av_mallocz(sizeof(*desc));
    if (!desc) return AVERROR(ENOMEM);
    uint32_t planes = buf->n_datas;
    if (planes == 0 || planes > AV_DRM_MAX_PLANES) {
        av_free(desc);
        return AVERROR(EINVAL);
    }
    desc->nb_objects = (int)planes;
    desc->nb_layers = 1;
    desc->layers[0].format = a->fmt->drm;
    desc->layers[0].nb_planes = (int)planes;
    for (uint32_t i = 0; i < planes; i++) {
        struct spa_data *d = &buf->datas[i];
        off_t size = (off_t)d->maxsize;
        if (size <= 0) {
            size = lseek((int)d->fd, 0, SEEK_END);
            if (size < 0) size = 0;
        }
        desc->objects[i].fd = (int)d->fd;
        desc->objects[i].size = (size_t)size;
        desc->objects[i].format_modifier = a->modifier;
        desc->layers[0].planes[i].object_index = (int)i;
        desc->layers[0].planes[i].offset = d->chunk->offset;
        desc->layers[0].planes[i].pitch = d->chunk->stride;
    }
    AVFrame *f = av_frame_alloc();
    if (!f) {
        av_free(desc);
        return AVERROR(ENOMEM);
    }
    f->format = AV_PIX_FMT_DRM_PRIME;
    f->width = w;
    f->height = h;
    f->data[0] = (uint8_t *)desc;
    f->buf[0] = av_buffer_create((uint8_t *)desc, sizeof(*desc), free_drm_desc, NULL, 0);
    f->hw_frames_ctx = av_buffer_ref(a->drm_frames);
    f->color_range = AVCOL_RANGE_JPEG;
    f->colorspace = AVCOL_SPC_RGB;
    if (!f->buf[0] || !f->hw_frames_ctx) {
        if (!f->buf[0]) av_free(desc);
        av_frame_free(&f);
        return AVERROR(ENOMEM);
    }
    int ret = graph_run(a, f, out);
    av_frame_free(&f);
    return ret;
}

static void noop_free(void *opaque, uint8_t *data) {
    (void)opaque;
    (void)data;
}

static int ingest_shm(struct app *a, struct spa_buffer *buf, AVFrame **out) {
    struct spa_data *d = &buf->datas[0];
    if (!d->data) return AVERROR(EINVAL);
    int w = (int)a->info.size.width, h = (int)a->info.size.height;
    int stride = d->chunk->stride > 0 ? d->chunk->stride : w * 4;
    uint32_t offset = d->chunk->offset % (d->maxsize ? d->maxsize : 1);
    if ((uint64_t)offset + (uint64_t)stride * (uint64_t)h > d->maxsize) return AVERROR(EINVAL);
    for (int attempt = 0; attempt < 2; attempt++) {
        int kind = a->backend == BACKEND_NVENC ? GRAPH_SW_NVENC : (a->shm_gpu_failed ? GRAPH_SHM_CPU : GRAPH_SHM_GPU);
        int ret = 0;
        if (!graph_matches(a, kind, w, h, a->fmt->av)) ret = graph_build(a, kind, w, h, a->fmt->av);
        if (ret >= 0) {
            AVFrame *f = av_frame_alloc();
            if (!f) return AVERROR(ENOMEM);
            f->format = a->fmt->av;
            f->width = w;
            f->height = h;
            f->data[0] = (uint8_t *)d->data + offset;
            f->linesize[0] = stride;
            // The graph copies into a VA surface before we requeue the buffer.
            f->buf[0] = av_buffer_create(f->data[0], (size_t)stride * (size_t)h, noop_free, NULL, AV_BUFFER_FLAG_READONLY);
            f->color_range = AVCOL_RANGE_JPEG;
            f->colorspace = AVCOL_SPC_RGB;
            ret = f->buf[0] ? graph_run(a, f, out) : AVERROR(ENOMEM);
            av_frame_free(&f);
            if (ret >= 0) return ret;
        }
        if (kind == GRAPH_SHM_CPU || kind == GRAPH_SW_NVENC) return ret;
        loge("GPU upload/convert failed (%s); using CPU conversion", av_err2str(ret));
        a->shm_gpu_failed = true;
        graph_free(a);
    }
    return AVERROR(EINVAL);
}

static void on_process(void *data) {
    struct app *a = data;
    struct pw_buffer *b = NULL, *t;
    while ((t = pw_stream_dequeue_buffer(a->stream)) != NULL) {
        if (b) pw_stream_queue_buffer(a->stream, b);
        b = t;
    }
    if (!b) return;
    int64_t now = mono_ns();
    struct spa_buffer *buf = b->buffer;
    a->st_in++;
    if (!a->have_format || buf->n_datas == 0 || !buf->datas[0].chunk) goto done;
    struct spa_meta_header *mh = spa_buffer_find_meta_data(buf, SPA_META_Header, sizeof(*mh));
    if (mh && (mh->flags & SPA_META_HEADER_FLAG_CORRUPTED)) goto done;
    if (buf->datas[0].chunk->size == 0 || (buf->datas[0].chunk->flags & SPA_CHUNK_FLAG_CORRUPTED)) goto done;

    int64_t capture_ns = now;
    // Mutter stamps buffers on CLOCK_MONOTONIC; use that when plausible.
    if (mh && mh->pts > 0 && now - mh->pts >= 0 && now - mh->pts < 500 * NSEC_PER_MSEC) {
        capture_ns = mh->pts;
        a->st_pts_meta++;
    }

    bool is_dmabuf = buf->datas[0].type == SPA_DATA_DmaBuf;
    AVFrame *out = NULL;
    int ret = is_dmabuf ? ingest_dmabuf(a, buf, &out) : ingest_shm(a, buf, &out);
    if (ret < 0 || !out) {
        if (is_dmabuf) {
            loge("DMA-BUF import failed for modifier 0x%" PRIx64 ": %s", a->modifier, av_err2str(ret));
            graph_free(a);
            drop_modifier(a, a->modifier);
            pw_stream_queue_buffer(a->stream, b);
            a->have_format = false;
            renegotiate(a, NULL, 0);
            return;
        }
        loge("frame conversion failed: %s", av_err2str(ret));
        pw_stream_queue_buffer(a->stream, b);
        quit(a, 5);
        return;
    }
    // Make sure the GPU finished reading the compositor's buffer before it
    // goes back to the compositor.
    if (a->backend == BACKEND_VAAPI && a->va_display) {
        VASurfaceID surface = (VASurfaceID)(uintptr_t)out->data[3];
        VADisplay dpy = a->va_display;
        if (out->hw_frames_ctx) {
            AVHWFramesContext *ofc = (AVHWFramesContext *)out->hw_frames_ctx->data;
            dpy = ((AVVAAPIDeviceContext *)ofc->device_ctx->hwctx)->display;
        }
        vaSyncSurface(dpy, surface);
    }
    av_frame_free(&a->latest);
    a->latest = out;
    a->latest_capture_ns = capture_ns;
    a->latest_encoded = false;
    a->st_conv++;
    a->st_conv_sum_us += (mono_ns() - now) / 1000;

done:
    pw_stream_queue_buffer(a->stream, b);
    if (a->latest && !a->latest_encoded) after_new_frame(a);
}

static const struct pw_stream_events stream_events = {
    PW_VERSION_STREAM_EVENTS,
    .state_changed = on_state_changed,
    .param_changed = on_param_changed,
    .process = on_process,
};

static void on_core_error(void *data, uint32_t id, int seq, int res, const char *message) {
    (void)seq;
    struct app *a = data;
    loge("pipewire error id=%u: %s (%s)", id, message ? message : "", spa_strerror(res));
    if (id == PW_ID_CORE) quit(a, a->stream_was_streaming ? 0 : 4);
}

static const struct pw_core_events core_events = {
    PW_VERSION_CORE_EVENTS,
    .error = on_core_error,
};

// ---------------------------------------------------------------------------
// Control channel

static bool json_int(const char *line, const char *key, long *out) {
    char pat[64];
    snprintf(pat, sizeof(pat), "\"%s\"", key);
    const char *p = strstr(line, pat);
    if (!p) return false;
    p += strlen(pat);
    while (*p == ' ' || *p == '\t') p++;
    if (*p != ':') return false;
    p++;
    char *end = NULL;
    long v = strtol(p, &end, 10);
    if (end == p) return false;
    *out = v;
    return true;
}

static bool json_kind(const char *line, const char *kind) {
    const char *p = strstr(line, "\"kind\"");
    if (!p) return false;
    p = strchr(p + 6, ':');
    if (!p) return false;
    p++;
    while (*p == ' ' || *p == '\t') p++;
    if (*p != '"') return false;
    p++;
    size_t n = strlen(kind);
    return strncmp(p, kind, n) == 0 && p[n] == '"';
}

static void handle_control(struct app *a, const char *line) {
    if (json_kind(line, "stop") || !strcmp(line, "stop")) {
        logv(a, "stop requested");
        quit(a, 0);
        return;
    }
    if (json_kind(line, "keyframe") || !strcmp(line, "keyframe")) {
        a->force_key = true;
        if (a->latest) {
            int64_t now = mono_ns();
            pace_allow(a, now, true);
            encode_latest(a, now, a->latest_encoded);
            schedule_tick(a);
        }
        return;
    }
    if (json_kind(line, "tune")) {
        long v;
        if (json_int(line, "bitrate_kbps", &v) && v >= 100 && v <= 200000) a->want_kbps = (int)v;
        if (json_int(line, "target_fps", &v) && v >= 1 && v <= 240) a->target_fps = (int)v;
        long mw = 0, mh = 0;
        if (json_int(line, "max_width", &mw) && json_int(line, "max_height", &mh) && mw >= 16 && mh >= 16 &&
            mw <= 16384 && mh <= 16384) {
            a->want_max_w = (int)mw;
            a->want_max_h = (int)mh;
        }
        logv(a, "tune -> %d kbps %d fps max %dx%d", a->want_kbps, a->target_fps, a->want_max_w, a->want_max_h);
        return;
    }
    // "cursor" and unknown kinds are ignored: the compositor draws the cursor.
}

static void on_stdin(void *data, int fd, uint32_t mask) {
    struct app *a = data;
    if (mask & SPA_IO_IN) {
        ssize_t n = read(fd, a->ctl_buf + a->ctl_len, sizeof(a->ctl_buf) - 1 - a->ctl_len);
        if (n < 0 && (errno == EINTR || errno == EAGAIN)) return;
        if (n <= 0) {
            logv(a, "control channel closed");
            quit(a, 0);
            return;
        }
        a->ctl_len += (size_t)n;
        a->ctl_buf[a->ctl_len] = 0;
        char *start = a->ctl_buf;
        char *nl;
        while ((nl = strchr(start, '\n')) != NULL) {
            *nl = 0;
            if (nl > start && nl[-1] == '\r') nl[-1] = 0;
            handle_control(a, start);
            start = nl + 1;
        }
        size_t rest = a->ctl_len - (size_t)(start - a->ctl_buf);
        if (rest == sizeof(a->ctl_buf) - 1) rest = 0;  // overlong line: drop
        memmove(a->ctl_buf, start, rest);
        a->ctl_len = rest;
        return;
    }
    if (mask & (SPA_IO_HUP | SPA_IO_ERR)) {
        logv(a, "control channel closed");
        quit(a, 0);
    }
}

static void on_signal(void *data, int sig) {
    struct app *a = data;
    logv(a, "signal %d", sig);
    quit(a, 0);
}

static void on_stats(void *data, uint64_t expirations) {
    (void)expirations;
    struct app *a = data;
    uint64_t enc = a->st_enc;
    loge("stats 5s: in=%" PRIu64 " converted=%" PRIu64 " encoded=%" PRIu64 " repeats=%" PRIu64 " keys=%" PRIu64
         " kbps=%" PRIu64 " lat_avg=%.2fms lat_max=%.2fms conv_avg=%.2fms enc_avg=%.2fms reinit=%" PRIu64
         " meta_pts=%" PRIu64 " paced=%" PRIu64 " %s",
         a->st_in, a->st_conv, enc, a->st_repeat, a->st_keys, a->st_bytes * 8 / 5000,
         enc ? (double)a->st_lat_sum_us / (double)enc / 1000.0 : 0.0, (double)a->st_lat_max_us / 1000.0,
         a->st_conv ? (double)a->st_conv_sum_us / (double)a->st_conv / 1000.0 : 0.0,
         enc ? (double)a->st_enc_sum_us / (double)enc / 1000.0 : 0.0, a->st_reinit, a->st_pts_meta, a->st_paced,
         a->graph_kind == GRAPH_DMABUF ? "dmabuf" : (a->graph_kind == GRAPH_SHM_GPU ? "shm-gpu" : (a->graph_kind == GRAPH_SHM_CPU ? "shm-cpu" : "-")));
    a->st_paced = 0;
    a->st_in = a->st_conv = a->st_enc = a->st_repeat = a->st_keys = a->st_bytes = a->st_reinit = a->st_pts_meta = 0;
    a->st_lat_sum_us = a->st_lat_max_us = a->st_conv_sum_us = a->st_enc_sum_us = 0;
}

// ---------------------------------------------------------------------------
// Main

static void usage(void) {
    fprintf(stderr,
            "Usage: " HELPER_NAME " --probe [--device PATH]\n"
            "       " HELPER_NAME " --node ID [--pipewire-fd N] [--fps N] [--bitrate KBPS]\n"
            "            [--max-width W --max-height H] [--codec h264|h265] [--keepalive-ms N]\n"
            "            [--device PATH] [--no-dmabuf] [--rc vbr|cbr] [--verbose]\n"
            "            [--source-size WxH] [--source-max-fps N/D]\n");
}

static bool parse_int_arg(const char *s, long lo, long hi, long *out) {
    char *end = NULL;
    errno = 0;
    long v = strtol(s, &end, 10);
    if (errno || end == s || *end || v < lo || v > hi) return false;
    *out = v;
    return true;
}

static bool parse_args(int argc, char **argv, struct options *o) {
    memset(o, 0, sizeof(*o));
    o->pw_fd = -1;
    o->fps = 60;
    o->bitrate_kbps = 6000;
    o->codec = CODEC_H264;
    for (int i = 1; i < argc; i++) {
        const char *arg = argv[i];
        const char *val = i + 1 < argc ? argv[i + 1] : NULL;
        long v;
#define NEED_INT(lo, hi)                                    \
    do {                                                    \
        if (!val || !parse_int_arg(val, (lo), (hi), &v)) {  \
            fprintf(stderr, "invalid value for %s\n", arg); \
            return false;                                   \
        }                                                   \
        i++;                                                \
    } while (0)
        if (!strcmp(arg, "--probe")) {
            o->probe = true;
        } else if (!strcmp(arg, "--verbose")) {
            o->verbose = true;
        } else if (!strcmp(arg, "--no-dmabuf")) {
            o->no_dmabuf = true;
        } else if (!strcmp(arg, "--node")) {
            NEED_INT(1, 0x7fffffffL);
            o->node_id = (uint32_t)v;
            o->have_node = true;
        } else if (!strcmp(arg, "--pipewire-fd")) {
            NEED_INT(0, 65535);
            o->pw_fd = (int)v;
        } else if (!strcmp(arg, "--fps")) {
            NEED_INT(1, 240);
            o->fps = (int)v;
        } else if (!strcmp(arg, "--bitrate")) {
            NEED_INT(100, 200000);
            o->bitrate_kbps = (int)v;
        } else if (!strcmp(arg, "--max-width")) {
            NEED_INT(0, 16384);
            o->max_w = (int)v;
        } else if (!strcmp(arg, "--max-height")) {
            NEED_INT(0, 16384);
            o->max_h = (int)v;
        } else if (!strcmp(arg, "--keepalive-ms")) {
            NEED_INT(0, 10000);
            o->keepalive_ms = (int)v;
        } else if (!strcmp(arg, "--baseline")) {
            o->baseline = true;
        } else if (!strcmp(arg, "--chroma444")) {
            o->chroma444 = true;
        } else if (!strcmp(arg, "--intra-refresh")) {
            o->intra_refresh = true;
        } else if (!strcmp(arg, "--codec") && val) {
            if (!strcmp(val, "h264")) {
                o->codec = CODEC_H264;
            } else if (!strcmp(val, "h265") || !strcmp(val, "hevc")) {
                o->codec = CODEC_H265;
            } else if (!strcmp(val, "av1")) {
                o->codec = CODEC_AV1;
            } else {
                fprintf(stderr, "unsupported codec %s\n", val);
                return false;
            }
            i++;
        } else if (!strcmp(arg, "--source-size") && val) {
            if (sscanf(val, "%dx%d", &o->src_w, &o->src_h) != 2 || o->src_w < 16 || o->src_h < 16 ||
                o->src_w > 16384 || o->src_h > 16384) {
                fprintf(stderr, "invalid value for %s\n", arg);
                return false;
            }
            i++;
        } else if (!strcmp(arg, "--source-max-fps") && val) {
            unsigned num = 0, den = 1;
            int got = sscanf(val, "%u/%u", &num, &den);
            if (got < 1 || num == 0 || den == 0 || num > 1000000 || den > 1000000) {
                fprintf(stderr, "invalid value for %s\n", arg);
                return false;
            }
            o->src_fps_num = num;
            o->src_fps_den = den;
            i++;
        } else if (!strcmp(arg, "--rc") && val) {
            o->cbr = !strcmp(val, "cbr");
            i++;
        } else if (!strcmp(arg, "--device") && val) {
            o->device = val;
            i++;
        } else {
            fprintf(stderr, "unknown argument %s\n", arg);
            return false;
        }
#undef NEED_INT
    }
    return o->probe || o->have_node;
}

int main(int argc, char **argv) {
    struct options opt;
    if (!parse_args(argc, argv, &opt)) {
        usage();
        return 2;
    }
    av_log_set_level(opt.verbose ? AV_LOG_WARNING : AV_LOG_ERROR);
    signal(SIGPIPE, SIG_IGN);

    if (opt.probe) {
        // Library chatter must not corrupt the probe line.
        int saved = dup(STDOUT_FILENO);
        dup2(STDERR_FILENO, STDOUT_FILENO);
        pw_init(&argc, &argv);
        fflush(stdout);
        dup2(saved, STDOUT_FILENO);
        close(saved);
        int rc = run_probe(&opt);
        pw_deinit();
        return rc;
    }

    // Claim stdout for TAWF frames only; anything a library prints goes to stderr.
    struct app *a = calloc(1, sizeof(*a));
    if (!a) return 5;
    a->opt = opt;
    a->out_fd = dup(STDOUT_FILENO);
    if (a->out_fd < 0) return 5;
    fcntl(a->out_fd, F_SETFD, FD_CLOEXEC);
    dup2(STDERR_FILENO, STDOUT_FILENO);
    a_opt_src_w = opt.src_w;
    a_opt_src_h = opt.src_h;
    a_opt_src_fps_num = opt.src_fps_num;
    a_opt_src_fps_den = opt.src_fps_den;
    a->target_fps = opt.fps;
    a->want_kbps = opt.bitrate_kbps;
    a->want_max_w = opt.max_w;
    a->want_max_h = opt.max_h;
    a->force_key = true;
    if (!opt.no_dmabuf) {
        a->mods[a->n_mods++] = TA_DRM_FORMAT_MOD_LINEAR;
        a->mods[a->n_mods++] = TA_DRM_FORMAT_MOD_INVALID;
    }

    char dev_path[64] = "";
    a->codec = avcodec_find_encoder_by_name(codec_name(opt.codec));
    if (a->codec) {
        a->va_dev = select_device(opt.device, a->codec, dev_path, sizeof(dev_path));
    }
    if (a->va_dev) {
        a->backend = BACKEND_VAAPI;
        a->va_display = ((AVVAAPIDeviceContext *)((AVHWDeviceContext *)a->va_dev->data)->hwctx)->display;
        logv(a, "VA-API %s (%s), %s", dev_path, va_vendor(a->va_dev), a->codec->name);
    } else {
        // Fallback to NVIDIA NVENC when no VA-API encoder is available.
        const AVCodec *nv = avcodec_find_encoder_by_name(nvenc_codec_name(opt.codec));
        if (!nv || !nvenc_can_encode(nv)) {
            loge("no VA-API or NVENC device can open %s", codec_name(opt.codec));
            return 3;
        }
        a->codec = nv;
        a->backend = BACKEND_NVENC;
        a->n_mods = 0; // NVENC path ingests SHM buffers directly without VA-API DMA-BUF.
        logv(a, "NVIDIA NVENC (%s)", a->codec->name);
    }
    a->pkt = av_packet_alloc();

    pw_init(&argc, &argv);
    a->loop = pw_main_loop_new(NULL);
    struct pw_loop *loop = pw_main_loop_get_loop(a->loop);
    pw_loop_add_signal(loop, SIGINT, on_signal, a);
    pw_loop_add_signal(loop, SIGTERM, on_signal, a);
    a->context = pw_context_new(loop, NULL, 0);
    if (!a->context) {
        loge("pw_context_new failed");
        return 4;
    }
    if (opt.pw_fd >= 0) {
        a->core = pw_context_connect_fd(a->context, fcntl(opt.pw_fd, F_DUPFD_CLOEXEC, 3), NULL, 0);
        close(opt.pw_fd);
    } else {
        a->core = pw_context_connect(a->context, NULL, 0);
    }
    if (!a->core) {
        loge("PipeWire connect failed: %s", strerror(errno));
        return 4;
    }
    pw_core_add_listener(a->core, &a->core_listener, &core_events, a);

    // Control arrives on stdin. Only pollable descriptors can join the loop:
    // a regular file or /dev/null cannot be added to epoll, so run without
    // control (until SIGINT/SIGTERM) instead.
    struct stat st;
    if (fstat(STDIN_FILENO, &st) == 0 && (S_ISFIFO(st.st_mode) || S_ISSOCK(st.st_mode) || isatty(STDIN_FILENO))) {
        a->stdin_src = pw_loop_add_io(loop, STDIN_FILENO, SPA_IO_IN | SPA_IO_HUP | SPA_IO_ERR, false, on_stdin, a);
    } else {
        logv(a, "stdin is not a pipe: control commands disabled");
    }
    a->tick = pw_loop_add_timer(loop, on_tick, a);
    if (opt.verbose) {
        a->stats_timer = pw_loop_add_timer(loop, on_stats, a);
        struct timespec v = { 5, 0 }, iv = { 5, 0 };
        pw_loop_update_timer(loop, a->stats_timer, &v, &iv, false);
    }

    a->stream = pw_stream_new(a->core, "tailassist-capture",
                              pw_properties_new(PW_KEY_MEDIA_TYPE, "Video", PW_KEY_MEDIA_CATEGORY, "Capture",
                                                PW_KEY_MEDIA_ROLE, "Screen", NULL));
    if (!a->stream) {
        loge("pw_stream_new failed");
        return 4;
    }
    pw_stream_add_listener(a->stream, &a->stream_listener, &stream_events, a);
    uint8_t buffer[8192];
    struct spa_pod_builder b = SPA_POD_BUILDER_INIT(buffer, sizeof(buffer));
    const struct spa_pod *params[16];
    int n = build_enum_formats(a, &b, params, 16, NULL, 0);
    int ret = pw_stream_connect(a->stream, PW_DIRECTION_INPUT, opt.node_id,
                                PW_STREAM_FLAG_AUTOCONNECT | PW_STREAM_FLAG_MAP_BUFFERS, params, (uint32_t)n);
    if (ret < 0) {
        loge("pw_stream_connect: %s", spa_strerror(ret));
        return 4;
    }
    logv(a, "connecting to node %u (%s)", opt.node_id, opt.pw_fd >= 0 ? "portal remote" : "default daemon");

    pw_main_loop_run(a->loop);

    int code = a->exit_code;
    if (a->stream) pw_stream_destroy(a->stream);
    if (a->core) pw_core_disconnect(a->core);
    if (a->context) pw_context_destroy(a->context);
    if (a->stdin_src) pw_loop_destroy_source(loop, a->stdin_src);
    if (a->tick) pw_loop_destroy_source(loop, a->tick);
    if (a->stats_timer) pw_loop_destroy_source(loop, a->stats_timer);
    if (a->loop) pw_main_loop_destroy(a->loop);
    av_frame_free(&a->latest);
    graph_free(a);
    if (a->enc) avcodec_free_context(&a->enc);
    av_packet_free(&a->pkt);
    av_buffer_unref(&a->drm_frames);
    av_buffer_unref(&a->drm_dev);
    av_buffer_unref(&a->va_dev);
    logv(a, "exit %d after %" PRIu64 " frames", code, a->tot_enc);
    close(a->out_fd);
    free(a);
    pw_deinit();
    return code;
}
