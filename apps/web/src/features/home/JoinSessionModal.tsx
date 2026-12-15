import type { ApprovalState } from '@tailassist/protocol';
import { ArrowRight } from 'lucide-react';
import { useRef, useState } from 'react';
import { Dialog } from '../../components/home/Dialog';
import { Button } from '../../components/ui/Button';
import { api } from '../../lib/api';
import { useHostI18n } from '../../lib/i18n';
import { isSameBrowserOrigin, parseJoinTarget } from '../../lib/remoteTarget';

export type JoinModalResult = {
  kind: 'desktop_room';
  proxyPrefix: string;
  hostLabel: string;
  roomId: string;
  token: string;
  pin?: string;
  participantId?: string;
  approvalState?: ApprovalState;
  displayName?: string;
  directRemote?: boolean;
};

interface JoinSessionModalProps {
  hasLocalAgent: boolean;
  displayName?: string;
  onClose: () => void;
  onResolved: (result: JoinModalResult) => void | Promise<void>;
  onConnectTarget: (target: string, pin?: string) => Promise<void>;
  onConnectTailcat?: (
    address: string,
    opts?: { pin?: string; roomId?: string; token?: string },
  ) => Promise<void>;
}

export function JoinSessionModal({
  hasLocalAgent,
  displayName,
  onClose,
  onResolved,
  onConnectTarget,
  onConnectTailcat,
}: JoinSessionModalProps) {
  const { t } = useHostI18n();
  const [input, setInput] = useState('');
  const [pin, setPin] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const targetField = useRef<HTMLInputElement>(null);
  const pinField = useRef<HTMLInputElement>(null);
  const [invalid, setInvalid] = useState<'target' | 'pin'>();
  const report = (field: 'target' | 'pin', text: string) => {
    setError(text);
    setInvalid(field);
    (field === 'target' ? targetField : pinField).current?.focus();
  };
  const clearError = () => {
    setInvalid(undefined);
    setError('');
  };
  const handleSubmit = async (event: React.FormEvent) => {
    event.preventDefault();
    if (busy) return;
    // A meeting PIN alone cannot identify a remote host.
    if (/^\d{3}\s?\d{3}$/.test(input.trim())) {
      setPin(input.trim());
      setInput('');
      return report('target', t('home.needAddress'));
    }
    const parsed = parseJoinTarget(input);
    if (!parsed) return report('target', t('home.targetHint'));
    const digits = pin.replace(/\D/g, '');
    if (digits && digits.length !== 6) return report('pin', t('home.invalidPin'));
    clearError();
    setBusy(true);
    try {
      if (parsed.kind === 'tailcat') {
        if (!hasLocalAgent || !onConnectTailcat) return setError(t('home.agentRequired'));
        await onConnectTailcat(parsed.address, {
          pin: parsed.pin || digits || undefined,
          roomId: parsed.roomId,
          token: parsed.token,
        });
        return;
      }
      if (parsed.kind === 'direct_host') {
        if (!hasLocalAgent) {
          const url = /^https?:\/\//i.test(parsed.target)
            ? parsed.target
            : `https://${parsed.target}`;
          window.open(url, '_blank', 'noopener,noreferrer');
          onClose();
          return;
        }
        await onConnectTarget(parsed.target, digits);
        return;
      }
      const { scheme, host, roomId, token } = parsed;
      let hostLabel = host;
      let proxyPrefix = '';
      if (!isSameBrowserOrigin(scheme, host)) {
        if (!hasLocalAgent) {
          const dest = new URL(`${scheme}://${host}/`);
          dest.searchParams.set('room', roomId);
          dest.searchParams.set('token', token);
          // Keep manually entered PINs out of browser history. The remote page asks for its PIN.
          window.location.href = dest.toString();
          return;
        }
        const probe = await api.probeRemoteHost(`${scheme}://${host}`);
        if (!probe.reachable || !probe.proxy_prefix) {
          setError([t('home.unreachable', { name: host }), probe.error].filter(Boolean).join(' '));
          return;
        }
        proxyPrefix = probe.proxy_prefix;
        hostLabel = probe.target || host;
      }
      await onResolved({
        kind: 'desktop_room',
        proxyPrefix,
        hostLabel,
        roomId,
        token,
        pin: parsed.pin || digits || undefined,
        displayName: displayName?.trim() || undefined,
      });
    } catch (err) {
      setError(err instanceof Error ? err.message : t('home.tryAgain'));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog title={t('home.joinCode')} onClose={onClose}>
      <form onSubmit={handleSubmit} className="space-y-4">
        <p id="join-target-help" className="text-ink-2">
          {t('home.targetHint')}
        </p>
        <label className="block font-medium">
          {t('home.target')}
          <input
            ref={targetField}
            id="join-target-input"
            aria-invalid={invalid === 'target'}
            aria-describedby={invalid === 'target' ? 'join-error' : 'join-target-help'}
            data-selectable
            value={input}
            onChange={(event) => {
              setInput(event.target.value);
              if (invalid !== 'pin') clearError();
            }}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            className="mt-2 h-12 w-full rounded-xl bg-inset px-4 text-base aria-invalid:ring-2 aria-invalid:ring-danger"
          />
        </label>
        <label className="block font-medium">
          {t('home.optionalPin')}
          <input
            ref={pinField}
            id="partner-pin-input"
            aria-invalid={invalid === 'pin'}
            aria-describedby={invalid === 'pin' ? 'join-error' : undefined}
            data-selectable
            inputMode="numeric"
            autoComplete="one-time-code"
            value={pin}
            onChange={(event) => {
              const value = event.target.value.replace(/[^0-9 ]/g, '');
              setPin(value);
              if (
                !invalid ||
                (invalid === 'pin' && (!value.trim() || value.replace(/\D/g, '').length === 6))
              )
                clearError();
            }}
            maxLength={7}
            className="mt-2 h-12 w-full rounded-xl bg-inset px-4 text-base aria-invalid:ring-2 aria-invalid:ring-danger tabular-nums"
          />
        </label>
        {error && (
          <p id="join-error" role="alert" data-selectable className="text-danger-text">
            {error}
          </p>
        )}
        <div className="flex flex-wrap justify-end gap-2 pt-2">
          <Button onClick={onClose}>{t('common.cancel')}</Button>
          <Button type="submit" variant="primary" disabled={busy || !input.trim()}>
            {t(busy ? 'home.connecting' : 'home.join')}
            <ArrowRight size={16} />
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
