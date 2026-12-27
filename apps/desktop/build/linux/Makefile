CC ?= cc
PKG_CONFIG ?= pkg-config
SYS_PKGS := libpipewire-0.3 libva
AV_PKGS := libavfilter libavcodec libavutil
# A prefix from scripts/build-linux-ffmpeg.sh holds only static FFmpeg
# libraries, so the helper carries FFmpeg inside itself and loads on any
# distribution; without it the helper is tied to the build host's FFmpeg.
FFMPEG_PREFIX ?=
OUT ?= tailconnect-linux-capture
VIEWER_OUT ?= tailconnect-linux-viewer

CFLAGS ?= -O2 -g
WARN := -std=gnu11 -Wall -Wextra
HARDEN := -fstack-protector-strong -D_FORTIFY_SOURCE=2 -fPIE
LDHARDEN := -pie -Wl,-z,relro,-z,now -Wl,--as-needed

ifneq ($(FFMPEG_PREFIX),)
AV_PKG_CONFIG := PKG_CONFIG_PATH="$(FFMPEG_PREFIX)/lib/pkgconfig:$$PKG_CONFIG_PATH" $(PKG_CONFIG) --static
else
AV_PKG_CONFIG := $(PKG_CONFIG)
endif
PKG_CFLAGS = $(shell $(AV_PKG_CONFIG) --cflags $(AV_PKGS)) $(shell $(PKG_CONFIG) --cflags $(SYS_PKGS))
PKG_LIBS = $(shell $(AV_PKG_CONFIG) --libs $(AV_PKGS)) $(shell $(PKG_CONFIG) --libs $(SYS_PKGS))
VIEWER_PKGS := libavcodec libavutil
VIEWER_HAS_LIBAV := $(shell $(PKG_CONFIG) --exists $(VIEWER_PKGS) && echo 1 || echo 0)

.PHONY: all viewer check-deps clean

all: $(OUT)

viewer: $(VIEWER_OUT)

check-deps:
	@missing=""; for m in $(SYS_PKGS); do $(PKG_CONFIG) --exists $$m || missing="$$missing $$m"; done; \
	for m in $(AV_PKGS); do $(AV_PKG_CONFIG) --exists $$m || missing="$$missing $$m"; done; \
	if [ -n "$$missing" ]; then echo "missing pkg-config modules:$$missing (install libpipewire-0.3-dev libva-dev libdrm-dev; FFmpeg comes from scripts/build-linux-ffmpeg.sh or libavcodec-dev libavfilter-dev libavutil-dev)" >&2; exit 1; fi

$(OUT): TailConnectLinuxCapture.c Makefile
	@$(PKG_CONFIG) --exists --print-errors $(SYS_PKGS)
	@$(AV_PKG_CONFIG) --exists --print-errors $(AV_PKGS)
	$(CC) $(CFLAGS) $(WARN) $(HARDEN) $(PKG_CFLAGS) -o $@ TailConnectLinuxCapture.c $(LDFLAGS) $(LDHARDEN) $(PKG_LIBS)
ifneq ($(FFMPEG_PREFIX),)
	@if readelf -d $@ | grep -E 'NEEDED.*lib(av|sw)[a-z]+\.so'; then \
		echo "error: $@ still loads a shared FFmpeg library; FFMPEG_PREFIX must hold static libraries only" >&2; rm -f $@; exit 1; fi
endif

$(VIEWER_OUT): TailConnectLinuxViewer.c Makefile
	@if [ "$(VIEWER_HAS_LIBAV)" = "1" ]; then \
		$(CC) $(CFLAGS) $(WARN) $(HARDEN) $$($(PKG_CONFIG) --cflags $(VIEWER_PKGS)) -o $@ TailConnectLinuxViewer.c $(LDFLAGS) $(LDHARDEN) $$($(PKG_CONFIG) --libs $(VIEWER_PKGS)) -ldl; \
	else \
		$(CC) $(CFLAGS) $(WARN) $(HARDEN) -o $@ TailConnectLinuxViewer.c $(LDFLAGS) $(LDHARDEN) -ldl; \
	fi

clean:
	rm -f $(OUT) $(VIEWER_OUT)
