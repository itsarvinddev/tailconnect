/**
 * Source-of-truth English string table for the TailAssist web UI.
 *
 * Keys are flat and namespaced with dots (`session.viewOnly`). Every other
 * locale file under `src/locales/` is typed as `LocaleDict`, so it may only
 * contain keys that exist here and may omit any key it has not translated yet
 * (`t()` falls back to English, then to the key itself).
 *
 * Placeholders use `{name}` syntax and are substituted by `t(key, vars)`.
 */
export const en = {
  // ── Shared chrome ────────────────────────────────────────────────────────
  'common.copy': 'Copy',
  'common.copied': 'Copied!',
  'common.close': 'Close',
  'common.cancel': 'Cancel',
  'common.retry': 'Retry',
  'common.language': 'Language',
  'common.loading': 'Loading…',
  'common.on': 'On',
  'common.off': 'Off',

  // ── Viewer session ───────────────────────────────────────────────────────
  'session.remoteSession': 'Remote Session',
  'session.remoteScreen': 'Remote screen',
  'session.connecting': 'Connecting directly via WebRTC…',
  'session.connected': 'Connected',
  'session.waitingForHost': 'Connected — waiting for the host to share their screen…',
  'session.videoStartsAutomatically': 'Video starts the moment the host picks a display.',
  'session.dropFilesHint': 'Drop files here anytime to send them to the host.',
  'session.viewOnly': 'View Only',
  'session.controlOn': 'Control On',
  'session.direct': 'Direct',
  'session.relay': 'Relay',
  'session.fitToScreen': 'Fit to screen',
  'session.nativePixels': '1:1 native pixels',
  'session.fullscreen': 'Fullscreen',
  'session.leave': 'Leave',
  'session.controlGranted': 'Host granted remote input control',
  'session.controlRevoked': 'Host switched the session to View-Only',
  'session.panicCut': 'Host triggered Panic Cut — all remote input revoked',
  'session.inputUnavailable': 'Host OS input is unavailable on this machine',
  'session.zoomReset': 'Reset zoom',

  // ── Touch / mobile controls ──────────────────────────────────────────────
  'touch.cursor.label': 'Remote pointer',
  'touch.mode.trackpad': 'Trackpad',
  'touch.mode.direct': 'Direct touch',
  'touch.mode.toggle': 'Pointer mode',
  'touch.dock.left': 'Left click',
  'touch.dock.right': 'Right click',
  'touch.dock.wheel': 'Scroll wheel — drag to scroll, tap for middle click',
  'touch.dock.middle': 'Middle click',
  'touch.keys.escape': 'Esc',
  'touch.keys.tab': 'Tab',
  'touch.keys.keyboard': 'Keyboard',
  'touch.keys.hide': 'Hide keys',
  'touch.keys.enter': 'Enter',
  'touch.keys.backspace': 'Backspace',
  'touch.modifiers.ctrl': 'Ctrl',
  'touch.modifiers.alt': 'Alt',
  'touch.modifiers.shift': 'Shift',
  'touch.modifiers.meta': 'Super',
  'touch.hint.tap': 'Tap to click',
  'touch.hint.longPress': 'Long-press to drag',
  'touch.hint.twoFingerTap': 'Two-finger tap for right click',
  'touch.hint.pinch': 'Pinch to zoom, two fingers to scroll',
  'touch.hint.title': 'Touch controls',

  // ── Stream statistics HUD ────────────────────────────────────────────────
  'hud.title': 'Stream stats',
  'hud.codec': 'Codec',
  'hud.fps': 'FPS',
  'hud.rtt': 'RTT',
  'hud.bitrate': 'Bitrate',
  'hud.loss': 'Loss',
  'hud.resolution': 'Resolution',
  'hud.frames': 'Frames',
  'hud.dropped': 'Dropped',
  'hud.jitter': 'Jitter',
  'hud.path': 'Path',
  'hud.direct': 'Direct P2P',
  'hud.relay': 'Relayed',
  'hud.show': 'Show stream stats',
  'hud.hide': 'Hide stream stats',
  'hud.noData': 'Waiting for the first frames…',
  'hud.encoder': 'Host encoder',
  'hud.decoder': 'Browser decoder',
  'hud.requestKeyframe': 'Request keyframe',
  'hud.keyframeRequested': 'Keyframe requested',

  // ── Slow-connect diagnostics ─────────────────────────────────────────────
  'diag.title': 'Connection diagnostics',
  'diag.iceChecking':
    'ICE is still negotiating — check that UDP is allowed between this device and the host.',
  'diag.waitingFrames': 'Peer connection is up — waiting for the first video frame.',
  'diag.packetsNoDecode': 'Packets are arriving but nothing is decoding — requesting a keyframe.',
  'diag.copyForAI': 'Copy diagnostics for AI',
  'diag.copied': 'Diagnostics copied — paste them into your assistant.',
  'diag.redacted': 'Tokens, IPs and tailnet names are redacted.',
  'diag.stalled': 'The stream looks stalled.',
  'diag.keyframeRequested': 'Asked the host for a fresh keyframe.',
  'diag.reconnect': 'Reconnect',

  // ── Sharing / invite ─────────────────────────────────────────────────────
  'share.pin': 'PIN',
  'share.copyLink': 'Copy Invite Link',
  'share.copiedLink': 'Copied!',
  'share.ipLink': 'IP Link',
  'share.copiedIp': 'Copied IP!',
  'share.qr': 'Show QR code',
  'share.qrTitle': 'Scan to join',
  'share.qrHint': 'Scan with your phone or tablet camera to open this session.',

  // ── Meet microphone noise suppression ───────────────────────────────────────
  'meet.noiseSuppression': 'Noise suppression',
  'meet.noise.off': 'Off (browser only)',
  'meet.noise.rnnoise': 'Balanced (RNNoise)',
  'meet.noise.rnnoise_gate': 'Balanced + gate',
  'meet.noise.gtcrn': 'Enhanced (GTCRN)',
  'meet.noise.ultra': 'Ultra (DeepFilterNet3)',
  'meet.noise.ultraInstall': 'Install Ultra pack',
  'meet.noise.hint': 'Runs locally in this browser — no audio leaves your device.',
  'meet.noise.unsupported': 'AI noise suppression needs HTTPS or localhost.',
  'meet.cleanIncoming': 'Clean incoming voice',
  'meet.devices': 'Audio & video devices',
  'meet.deviceDefault': 'System default',
  'meet.mic': 'Microphone',
  'meet.cam': 'Camera',
  'meet.speaker': 'Speaker',
  'meet.testMic': 'Test mic',
  'meet.stopTest': 'Stop test',
  'meet.hearSelf': 'Hear myself',

  // ── Live screen annotations & laser pointer ─────────────────────────────────
  'annotate.laser': 'Laser pointer',
  'annotate.draw': 'Draw on screen',
  'annotate.undo': 'Undo stroke',
  'annotate.clear': 'Clear drawings',

  // ── Meet cinema stage layouts ───────────────────────────────────────────────
  'stage.screen': 'Screen view',
  'stage.grid': 'Meet gallery grid',
  'stage.spotlight': 'Meet spotlight',
  'stage.pin': 'Pin participant',
  'stage.unpin': 'Unpin participant',
  'stage.meetEmptyTitle': 'No active voice or video',
  'stage.meetEmptyHint': 'Turn on Mic or Cam to appear in the Meet gallery or spotlight stage.',

  // ── Local WebM session recording ────────────────────────────────────────────
  'record.start': 'Record session locally (WebM)',
  'record.stop': 'Stop recording & save WebM',
  'record.saved': 'Saved local recording: {filename} ({size})',
  'record.noVideo': 'Start or wait for screen video before recording.',
  'record.unsupported': 'Local WebM recording is not supported in this browser.',

  // ── Stream quality override & instant screenshot ────────────────────────────
  'quality.label': 'Stream quality',
  'quality.auto': 'Auto',
  'quality.ultra': 'Ultra (120fps)',
  'quality.high': 'Crisp (4K/60)',
  'quality.balanced': 'Balanced (1080p)',
  'quality.low': 'Low (720p/15)',
  'quality.clarity': 'Text clarity (5fps)',
  'shot.capture': 'Save PNG screenshot',
  'shot.saved': 'Saved screenshot ({width}×{height})',
  'shot.savedCopied': 'Saved & copied screenshot ({width}×{height})',
  'shot.noVideo': 'Wait for screen video before taking a screenshot.',

  // ── Push-to-Talk & keyboard shortcuts ───────────────────────────────────────
  'meet.ptt': 'Push-to-Talk (Space)',
  'meet.pttHold': 'Hold Space to talk',
  'meet.pttLive': 'Transmitting…',
  'shortcuts.title': 'Keyboard shortcuts',
  'shortcuts.groupMeet': 'Voice & Meet',
  'shortcuts.groupStage': 'Stage & Capture',
  'shortcuts.groupSafety': 'Safety & Navigation',
  'shortcuts.ptt': 'Hold to talk (when Push-to-Talk is on)',
  'shortcuts.mic': 'Toggle microphone',
  'shortcuts.cam': 'Toggle camera',
  'shortcuts.stageViews': 'Switch Screen / Grid / Spotlight',
  'shortcuts.hud': 'Toggle stream telemetry HUD',
  'shortcuts.panicCut': 'Instant Panic Cut (revoke all control)',
  'shortcuts.escape': 'Exit tool or close dialog',
  'shortcuts.note':
    'Shortcuts pause automatically while typing or during active remote keyboard control.',
} as const;

export type TranslationKey = keyof typeof en;

/** A locale table: every key optional, unknown keys rejected at compile time. */
export type LocaleDict = Partial<Record<TranslationKey, string>>;
