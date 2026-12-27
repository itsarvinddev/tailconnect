import type { CaptureStatusResponse, DisplayInfo } from '@tailconnect/protocol';

export function nextDisplaySelection(
  selected: string,
  previousActive: string | undefined,
  next: Pick<
    CaptureStatusResponse,
    'display_server' | 'active_display_id' | 'displays' | 'streaming' | 'recovering'
  >,
): string {
  const active = next.active_display_id;
  if (next.streaming && active) return active;
  const mac = next.display_server === 'quartz';
  if (mac && (next.recovering || active !== previousActive)) return active || '';
  if (next.displays.some((d) => d.id === selected)) return selected;
  if (mac) return selected === 'display-0' ? active || '' : selected;
  return active || next.displays[0]?.id || selected;
}

export function localShareDisplay(status: {
  display_server?: string;
  display_id?: string;
  displays?: DisplayInfo[];
}): string | undefined {
  const primary = status.displays?.find((d) => d.primary)?.id;
  if (status.display_server !== 'quartz') return primary || 'display-0';
  const selected = status.display_id || primary;
  return status.displays?.find((d) => d.id === selected)?.id;
}

export interface MonitorTileLayout {
  display: DisplayInfo;
  index: number;
  leftPct: number;
  topPct: number;
  widthPct: number;
  heightPct: number;
}

export interface MonitorMapLayout {
  tiles: MonitorTileLayout[];
  aspectRatio: number;
}

export function computeMonitorLayout(displays: DisplayInfo[]): MonitorMapLayout {
  if (displays.length === 0) {
    return { tiles: [], aspectRatio: 16 / 9 };
  }

  const allOriginZero =
    displays.length > 1 && displays.every((d) => (d.x ?? 0) === 0 && (d.y ?? 0) === 0);

  let autoX = 0;
  const positioned = displays.map((display, index) => {
    const w = Math.max(1, display.width || 1920);
    const h = Math.max(1, display.height || 1080);
    const x = allOriginZero ? autoX : (display.x ?? 0);
    const y = allOriginZero ? 0 : (display.y ?? 0);
    autoX += w;
    return { display, index, x, y, w, h };
  });

  const minX = Math.min(...positioned.map((p) => p.x));
  const minY = Math.min(...positioned.map((p) => p.y));
  const maxX = Math.max(...positioned.map((p) => p.x + p.w));
  const maxY = Math.max(...positioned.map((p) => p.y + p.h));

  const totalW = Math.max(1, maxX - minX);
  const totalH = Math.max(1, maxY - minY);
  const rawAspect = totalW / totalH;
  const aspectRatio = Math.max(1.2, Math.min(4.2, rawAspect));

  const tiles: MonitorTileLayout[] = positioned.map((p) => ({
    display: p.display,
    index: p.index,
    leftPct: ((p.x - minX) / totalW) * 100,
    topPct: ((p.y - minY) / totalH) * 100,
    widthPct: (p.w / totalW) * 100,
    heightPct: (p.h / totalH) * 100,
  }));

  return { tiles, aspectRatio };
}

export function formatDisplaySummary(display: DisplayInfo): string {
  const res = `${display.width}×${display.height}`;
  if (display.scale && display.scale > 1.05) {
    const rounded = Number.isInteger(display.scale)
      ? `${display.scale}x`
      : `${display.scale.toFixed(1)}x`;
    return `${res} · ${rounded}`;
  }
  return res;
}
