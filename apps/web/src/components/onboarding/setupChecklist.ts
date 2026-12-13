import type { HealthResponse, TailnetStatusResponse } from '@tailassist/protocol';
import { ApiError } from '../../lib/api';
import { isMacControlRestricted, macControlLimit } from '../../lib/hostServices';

const SAFE_EXTERNAL_URL_RE = /^https?:\/\//i;

export async function openExternalWithFallback(
  url: string,
  opts: {
    hostname: string;
    openViaHost: (target: string) => Promise<{ opened: boolean }>;
    openWindow: (target: string) => void;
  },
): Promise<void> {
  if (!SAFE_EXTERNAL_URL_RE.test(url)) {
    throw new Error('Blocked unsafe external URL.');
  }
  const host = opts.hostname.toLowerCase();
  const isLocalHost =
    host === '127.0.0.1' || host === 'localhost' || host === '::1' || host === '[::1]';
  if (isLocalHost) {
    try {
      const res = await opts.openViaHost(url);
      if (res.opened) {
        return;
      }
      return;
    } catch (err) {
      // Never bypass a security/policy rejection (e.g. HTTP 400) with window.open.
      if (err instanceof ApiError && err.status !== 404 && err.status !== 501) {
        throw err;
      }
      // Fall back to window.open only when the local launcher endpoint is unavailable.
    }
  }
  opts.openWindow(url);
}

export type SetupStepId = 'tailscale' | 'screen' | 'control' | 'funnel';

export type SetupStepAction =
  | 'tailscale_login'
  | 'open_screen_settings'
  | 'open_accessibility_settings'
  | 'toggle_funnel'
  | 'open_tailscale_dns'
  | 'none';

export interface SetupChecklistStep {
  id: SetupStepId;
  title: string;
  description: string;
  done: boolean;
  optional: boolean;
  action: SetupStepAction;
  actionLabel?: string;
  externalUrl?: string;
}

export interface SetupChecklistSummary {
  steps: SetupChecklistStep[];
  requiredDone: number;
  requiredTotal: number;
  allRequiredReady: boolean;
  hostPlatform: 'darwin' | 'linux' | 'windows' | 'unknown';
}

export function detectHostPlatform(hostOS?: string): 'darwin' | 'linux' | 'windows' | 'unknown' {
  const norm = (hostOS ?? '').toLowerCase();
  if (norm.includes('darwin') || norm.includes('mac')) return 'darwin';
  if (norm.includes('windows') || norm.includes('win')) return 'windows';
  if (norm.includes('linux')) return 'linux';
  return 'unknown';
}

export function computeSetupChecklist(
  health: HealthResponse | null,
  tailnetStatus: TailnetStatusResponse | null,
): SetupChecklistSummary {
  const hostPlatform = detectHostPlatform(health?.host_os);
  const isTailnetMode = tailnetStatus?.mode === 'tailnet';
  const tailscaleDone = !isTailnetMode || Boolean(tailnetStatus?.ready);

  const screenDone =
    hostPlatform === 'darwin'
      ? health?.screen_recording_ready === true
      : health?.capture_ready !== false;

  const controlLimit = macControlLimit(health?.input_backend, health?.input_ready);
  const controlDone = health?.input_ready === true && !isMacControlRestricted(controlLimit);
  const funnelActive = Boolean(tailnetStatus?.funnel_active);
  const funnelCapable = Boolean(tailnetStatus?.capabilities?.funnel_capable);
  const magicDNSEnabled = Boolean(tailnetStatus?.capabilities?.magic_dns_enabled);
  const httpsEnabled = Boolean(tailnetStatus?.capabilities?.https_enabled);

  const tailscaleStep: SetupChecklistStep = {
    id: 'tailscale',
    title: 'Connect Tailscale',
    description: tailscaleDone
      ? isTailnetMode
        ? `Connected as ${tailnetStatus?.magic_dns_name || tailnetStatus?.hostname || 'tailnet node'}`
        : 'Running in local network mode'
      : 'Sign in once so your devices find each other over private WireGuard.',
    done: tailscaleDone,
    optional: false,
    action: tailscaleDone ? 'none' : 'tailscale_login',
    actionLabel: tailscaleDone ? undefined : 'Sign in to Tailscale',
    externalUrl: !tailscaleDone ? tailnetStatus?.auth_url || undefined : undefined,
  };

  let screenDesc = 'Native screen & audio capture is ready.';
  if (!screenDone) {
    if (hostPlatform === 'darwin') {
      screenDesc =
        'Allow Screen & System Audio Recording for TailAssist.app to stream crisp video & desktop audio.';
    } else if (hostPlatform === 'windows') {
      screenDesc =
        health?.capture_hint ||
        'Bundle ffmpeg.exe alongside TailAssist or use browser Share Screen inside a session.';
    } else {
      screenDesc =
        health?.capture_hint ||
        'Install PipeWire/GStreamer (Wayland) or ffmpeg (X11) for native desktop streaming.';
    }
  } else if (hostPlatform === 'darwin' && health?.audio_ready) {
    screenDesc = 'Native ScreenCaptureKit video + system audio ready (zero plugins).';
  }

  const screenStep: SetupChecklistStep = {
    id: 'screen',
    title: hostPlatform === 'darwin' ? 'Screen & Audio Recording' : 'Screen Sharing Capture',
    description: screenDesc,
    done: screenDone,
    optional: false,
    action: !screenDone && hostPlatform === 'darwin' ? 'open_screen_settings' : 'none',
    actionLabel: !screenDone && hostPlatform === 'darwin' ? 'Enable Screen Recording' : undefined,
  };

  let controlDesc = 'Remote mouse & keyboard input is enabled.';
  if (controlLimit === 'unlock') {
    controlDesc =
      health?.input_hint ||
      'The Mac is locked. Remote unlock is on: type the Mac password to unlock it.';
  } else if (controlLimit) {
    controlDesc = health?.input_hint || 'Unlock the Mac locally to resume full control.';
  } else if (!controlDone) {
    controlDesc =
      health?.input_hint ||
      (hostPlatform === 'darwin'
        ? 'Allow Accessibility (Device Control and Data Access) for TailAssist.app.'
        : 'Grant local input device access (/dev/uinput on Linux) to allow remote clicks & typing.');
  }

  const controlStep: SetupChecklistStep = {
    id: 'control',
    title: 'Remote Mouse & Keyboard',
    description: controlDesc,
    done: controlDone,
    optional: false,
    action:
      !controlDone && !controlLimit && (hostPlatform === 'darwin' || hostPlatform === 'linux')
        ? 'open_accessibility_settings'
        : 'none',
    actionLabel:
      !controlDone && !controlLimit
        ? hostPlatform === 'darwin'
          ? 'Open Accessibility Settings'
          : hostPlatform === 'linux'
            ? 'Open System Settings'
            : undefined
        : undefined,
  };

  let funnelAction: SetupStepAction = 'none';
  let funnelActionLabel: string | undefined;
  let funnelUrl: string | undefined;
  let funnelDesc =
    'Enable to let anyone outside your Tailscale account join via browser or app + PIN.';

  if (funnelActive) {
    funnelDesc = `Public Funnel link active (${tailnetStatus?.funnel_url || 'port 8443'}). Guests still require your 6-digit PIN & approval.`;
    funnelAction = 'toggle_funnel';
    funnelActionLabel = 'Disable Funnel';
  } else if (!isTailnetMode || !tailnetStatus?.ready) {
    funnelDesc = 'Sign in to Tailscale first to share sessions outside your account.';
  } else if (funnelCapable) {
    funnelAction = 'toggle_funnel';
    funnelActionLabel = 'Enable Funnel';
  } else if (!magicDNSEnabled || !httpsEnabled) {
    funnelDesc = 'Enable MagicDNS & HTTPS Certificates once in your Tailscale Admin DNS settings.';
    funnelAction = 'open_tailscale_dns';
    funnelActionLabel = 'Tailscale DNS Settings';
    funnelUrl = 'https://login.tailscale.com/admin/dns';
  } else {
    funnelDesc =
      'HTTPS is ready! Grant "funnel" in Tailscale Access controls (nodeAttrs) to allow external guests.';
    funnelAction = 'open_tailscale_dns';
    funnelActionLabel = 'Tailscale Access Controls';
    funnelUrl = 'https://login.tailscale.com/admin/acls/file';
  }

  const funnelStep: SetupChecklistStep = {
    id: 'funnel',
    title: 'External Guests (Tailscale Funnel)',
    description: funnelDesc,
    done: funnelActive,
    optional: true,
    action: funnelAction,
    actionLabel: funnelActionLabel,
    externalUrl: funnelUrl,
  };

  const steps = [tailscaleStep, screenStep, controlStep, funnelStep];
  const requiredSteps = steps.filter((s) => !s.optional);
  const requiredDone = requiredSteps.filter((s) => s.done).length;

  return {
    steps,
    requiredDone,
    requiredTotal: requiredSteps.length,
    allRequiredReady: requiredDone === requiredSteps.length,
    hostPlatform,
  };
}
