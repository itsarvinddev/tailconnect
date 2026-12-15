import { Mic, MicOff, MonitorUp, MonitorX, PhoneCall, Video, VideoOff } from 'lucide-react';
import type { ReactNode } from 'react';
import { Button } from '../../components/ui/Button';
import { useI18n } from '../../lib/i18n';
import type { SessionPresence } from '../../lib/sessionWindow';

function Status({ on, icon, label }: { on: boolean; icon: ReactNode; label: string }) {
  return (
    <span
      role="img"
      aria-label={label}
      title={label}
      className={`inline-flex h-7 w-7 items-center justify-center rounded-full ${
        on ? 'bg-accent-soft text-accent-text' : 'bg-inset text-ink-3'
      }`}
    >
      {icon}
    </span>
  );
}

/**
 * Shown on the dashboard while a call or Remote Access session runs in its own
 * window: what is live (mic, camera, share) and a way back to it. A window
 * still connecting or waiting to be let in shows as connecting.
 */
export function ActiveCallBanner({
  sessions,
  onReturn,
}: {
  sessions: SessionPresence[];
  onReturn: (session: SessionPresence) => void;
}) {
  const { t } = useI18n();
  if (sessions.length === 0) return null;
  return (
    <>
      {sessions.map((session) => {
        const name =
          session.label ||
          t(session.remote ? 'sessionWindow.activeRemote' : 'sessionWindow.activeCall');
        return (
          <section
            key={session.windowId}
            aria-live="polite"
            data-testid="active-call-banner"
            className="flex flex-wrap items-center justify-between gap-3 bg-accent-soft/60 px-5 py-3 text-sm"
          >
            <div className="flex min-w-0 flex-1 basis-56 items-center gap-3">
              <PhoneCall size={18} className="shrink-0 text-accent-text" aria-hidden />
              <div className="min-w-0 [overflow-wrap:anywhere]">
                <p className="font-semibold">
                  {t(session.remote ? 'sessionWindow.activeRemote' : 'sessionWindow.activeCall')}
                </p>
                <p className="text-ink-2">
                  {session.connecting
                    ? `${name} · ${t('call.connecting')}`
                    : t('sessionWindow.inWindow', { name })}
                </p>
              </div>
            </div>
            <div className="flex items-center gap-2">
              {!session.connecting && (
                <>
                  <Status
                    on={session.micOn}
                    icon={session.micOn ? <Mic size={15} /> : <MicOff size={15} />}
                    label={t(session.micOn ? 'sessionWindow.micOn' : 'sessionWindow.micOff')}
                  />
                  <Status
                    on={session.camOn}
                    icon={session.camOn ? <Video size={15} /> : <VideoOff size={15} />}
                    label={t(session.camOn ? 'sessionWindow.camOn' : 'sessionWindow.camOff')}
                  />
                  <Status
                    on={session.sharing}
                    icon={session.sharing ? <MonitorUp size={15} /> : <MonitorX size={15} />}
                    label={t(
                      session.sharing ? 'sessionWindow.sharing' : 'sessionWindow.notSharing',
                    )}
                  />
                </>
              )}
              <Button variant="primary" size="sm" onClick={() => onReturn(session)}>
                {t('sessionWindow.return')}
              </Button>
            </div>
          </section>
        );
      })}
    </>
  );
}
