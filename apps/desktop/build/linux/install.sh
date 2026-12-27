#!/bin/sh
set -eu

SELF_DIR="$(cd "$(dirname "$0")" && pwd -P)"
if [ -d "$SELF_DIR/share" ]; then
  ASSETS="$SELF_DIR/share"
else
  ASSETS="$SELF_DIR"
fi

DATA_HOME="${XDG_DATA_HOME:-$HOME/.local/share}"
CONFIG_HOME="${XDG_CONFIG_HOME:-$HOME/.config}"
INSTALL_DIR="${TAILCONNECT_INSTALL_DIR:-$HOME/.local/lib/tailconnect}"
BIN_LINK="$HOME/.local/bin/tailconnect"
ENTRY="$DATA_HOME/applications/tailassist.desktop"
ICON_SVG="$DATA_HOME/icons/hicolor/scalable/apps/tailassist.svg"
ICON_PNG="$DATA_HOME/icons/hicolor/256x256/apps/tailassist.png"
OPT_OUT="$CONFIG_HOME/tailassist/no-launcher"
UDEV_RULE="/etc/udev/rules.d/70-tailassist-uinput.rules"

MODE="install"
TARGET=""
QUIET=0
FIRST_RUN=0

usage() {
  cat <<EOF
Usage: install.sh [option]

  (no option)          Install TailConnect for this user in $INSTALL_DIR
                       and add it to the app launcher. Needs no root access.
  --uninstall          Remove that install and its launcher entry.
  --launcher-for FILE  Only add a launcher entry that starts FILE.
  --remove-launcher    Only remove the launcher entry.
  --help               Show this text.
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --uninstall) MODE="uninstall" ;;
    --remove-launcher) MODE="remove-launcher" ;;
    --launcher-for)
      MODE="launcher"
      shift
      TARGET="${1:-}"
      ;;
    --first-run) FIRST_RUN=1 ;;
    --quiet) QUIET=1 ;;
    --help | -h)
      usage
      exit 0
      ;;
    *)
      usage >&2
      exit 2
      ;;
  esac
  shift
done

say() {
  if [ "$QUIET" != "1" ]; then
    printf '%s\n' "$*"
  fi
}

fail() {
  printf 'install.sh: %s\n' "$*" >&2
  exit 1
}

refresh_caches() {
  if command -v update-desktop-database >/dev/null 2>&1; then
    update-desktop-database -q "$DATA_HOME/applications" 2>/dev/null || true
  fi
  if command -v gtk-update-icon-cache >/dev/null 2>&1; then
    gtk-update-icon-cache -q -t -f "$DATA_HOME/icons/hicolor" 2>/dev/null || true
  fi
}

# Linux desktop launchers split a Desktop Entry Exec value at spaces unless it is quoted, and treat %, ", backtick, $ and \ as special.
exec_value() {
  printf '%s' "$1" | sed -e 's/[\\"`$]/\\\\&/g' -e 's/%/%%/g' -e 's/^/"/' -e 's/$/"/'
}

write_launcher() {
  target="$1"
  [ -x "$target" ] || fail "$target is not an executable file"
  [ -f "$ASSETS/tailassist.desktop" ] || fail "tailassist.desktop is missing from $ASSETS"
  mkdir -p "$(dirname "$ENTRY")" "$(dirname "$ICON_SVG")" "$(dirname "$ICON_PNG")"
  cp "$ASSETS/tailassist.svg" "$ICON_SVG"
  cp "$ASSETS/tailassist.png" "$ICON_PNG"
  entry_tmp="$ENTRY.tmp.$$"
  {
    while IFS= read -r line; do
      case "$line" in
        Exec=*)
          printf 'Exec=%s\n' "$(exec_value "$target")"
          printf 'TryExec=%s\n' "$target"
          ;;
        TryExec=*) ;;
        *) printf '%s\n' "$line" ;;
      esac
    done < "$ASSETS/tailassist.desktop"
  } > "$entry_tmp"
  chmod 0644 "$entry_tmp"
  mv -f "$entry_tmp" "$ENTRY"
  refresh_caches
}

remove_launcher() {
  rm -f "$ENTRY" "$ICON_SVG" "$ICON_PNG"
  refresh_caches
}

control_note() {
  say ""
  say "Optional, for letting other people use your mouse and keyboard:"
  say "open TailConnect and choose \"Allow control\". It asks for your password once."
  say "To do the same from a terminal instead, run:"
  say "  sudo sh -c 'install -m 0644 \"$1/70-tailassist-uinput.rules\" $UDEV_RULE && modprobe uinput; udevadm control --reload-rules && udevadm trigger --name-match=uinput'"
}

case "$MODE" in
  launcher)
    [ -n "$TARGET" ] || fail "--launcher-for needs the file to start"
    if [ "$FIRST_RUN" = "1" ]; then
      if [ -e "$OPT_OUT" ]; then
        exit 0
      fi
      if [ -f "$ENTRY" ] && grep -qxF "TryExec=$TARGET" "$ENTRY"; then
        exit 0
      fi
    else
      rm -f "$OPT_OUT"
    fi
    write_launcher "$TARGET"
    say "TailConnect is now in your app launcher. It starts $TARGET"
    ;;

  remove-launcher)
    remove_launcher
    mkdir -p "$(dirname "$OPT_OUT")"
    : > "$OPT_OUT"
    say "Removed TailConnect from your app launcher."
    ;;

  uninstall)
    remove_launcher
    if [ -L "$BIN_LINK" ]; then
      rm -f "$BIN_LINK"
    fi
    if [ -f "$INSTALL_DIR/tailassist-desktop" ]; then
      rm -rf "$INSTALL_DIR"
    fi
    say "Removed TailConnect from $INSTALL_DIR and from your app launcher."
    say "Your settings in $CONFIG_HOME/tailassist were kept. Delete that folder to remove them too."
    if [ -e "$UDEV_RULE" ]; then
      say "To also undo \"Allow control\", run: sudo rm $UDEV_RULE"
    fi
    ;;

  install)
    if [ "$(id -u)" = "0" ]; then
      fail "run this as your own user, without sudo. It installs into your home folder."
    fi
    [ -f "$SELF_DIR/tailassist-desktop" ] || fail "tailassist-desktop is missing. Run install.sh from the unpacked TailConnect folder."
    if [ "$SELF_DIR" != "$INSTALL_DIR" ]; then
      mkdir -p "$INSTALL_DIR/share"
      for name in tailassist-desktop tailassist-agent tailassist-updater tailassist-linux-capture install.sh; do
        if [ -f "$SELF_DIR/$name" ]; then
          # A running TailConnect keeps its old file open, so the Linux kernel only lets the new one be renamed into place.
          cp "$SELF_DIR/$name" "$INSTALL_DIR/.$name.new"
          chmod 0755 "$INSTALL_DIR/.$name.new"
          mv -f "$INSTALL_DIR/.$name.new" "$INSTALL_DIR/$name"
        fi
      done
      for name in LICENSE README.md noVNC-NOTICE.txt FFmpeg-NOTICE.txt; do
        if [ -f "$SELF_DIR/$name" ]; then
          cp "$SELF_DIR/$name" "$INSTALL_DIR/$name"
        fi
      done
      cp "$ASSETS"/* "$INSTALL_DIR/share/"
    fi
    mkdir -p "$(dirname "$BIN_LINK")"
    ln -sfn "$INSTALL_DIR/tailassist-desktop" "$BIN_LINK"
    ASSETS="$INSTALL_DIR/share"
    rm -f "$OPT_OUT"
    write_launcher "$INSTALL_DIR/tailassist-desktop"
    say "TailConnect is installed in $INSTALL_DIR"
    say "Start it from your app launcher (search for TailConnect), or run:"
    say "  $INSTALL_DIR/tailassist-desktop"
    say "It updates itself from Settings, then Updates. To remove it, run:"
    say "  $INSTALL_DIR/install.sh --uninstall"
    control_note "$INSTALL_DIR/share"
    ;;
esac
