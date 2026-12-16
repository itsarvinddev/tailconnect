# Builds tailassist-linux-capture, the native PipeWire + VA-API capture helper.
#
#   make -C apps/desktop/build/linux OUT=/abs/path/tailassist-linux-capture
#
# Needs a C11 compiler and the pkg-config modules below (Debian/Ubuntu:
# libpipewire-0.3-dev libspa-0.2-dev libva-dev libavcodec-dev libavutil-dev
# libavfilter-dev). The Go binaries stay CGO_ENABLED=0; this helper is a
# separate executable started next to them.

CC ?= cc
PKG_CONFIG ?= pkg-config
PKGS := libpipewire-0.3 libva libavcodec libavutil libavfilter
OUT ?= tailassist-linux-capture

CFLAGS ?= -O2 -g
WARN := -std=gnu11 -Wall -Wextra
HARDEN := -fstack-protector-strong -D_FORTIFY_SOURCE=2 -fPIE
LDHARDEN := -pie -Wl,-z,relro,-z,now -Wl,--as-needed

PKG_CFLAGS = $(shell $(PKG_CONFIG) --cflags $(PKGS))
PKG_LIBS = $(shell $(PKG_CONFIG) --libs $(PKGS))

.PHONY: all check-deps clean

all: $(OUT)

# Prints the missing pkg-config modules on one line and fails when any is missing.
check-deps:
	@missing=""; for m in $(PKGS); do $(PKG_CONFIG) --exists $$m || missing="$$missing $$m"; done; \
	if [ -n "$$missing" ]; then echo "missing pkg-config modules:$$missing (install libpipewire-0.3-dev libva-dev libavcodec-dev libavfilter-dev libavutil-dev)" >&2; exit 1; fi

$(OUT): TailAssistLinuxCapture.c Makefile
	@$(PKG_CONFIG) --exists --print-errors $(PKGS)
	$(CC) $(CFLAGS) $(WARN) $(HARDEN) $(PKG_CFLAGS) -o $@ TailAssistLinuxCapture.c $(LDFLAGS) $(LDHARDEN) $(PKG_LIBS)

clean:
	rm -f $(OUT)
