import {
  Check,
  Folder,
  type LucideIcon,
  Mic,
  MicOff,
  Monitor,
  MonitorOff,
  MonitorUp,
  MousePointer2,
  PenTool,
  PhoneOff,
  Pin,
  PinOff,
  RotateCcw,
  Trash2,
  Undo2,
  UserCheck,
  UserMinus,
  X,
} from 'lucide-react';
import { type PointerEvent, type ReactNode, useEffect, useRef, useState } from 'react';

import type { Computer } from './Hero';

type SessionProps = { mode: 'remote' | 'support' | 'meet'; computer: Computer };
type End = { end: () => void };
type ToolProps = {
  children: string;
  icon: LucideIcon;
  active?: boolean;
  onClick: () => void;
};

function Tool({ icon: Icon, active, onClick, children }: ToolProps) {
  return (
    <button type="button" aria-pressed={active} onClick={onClick}>
      <Icon aria-hidden size={19} />
      {children}
    </button>
  );
}

function Dock({ children, end }: End & { children: ReactNode }) {
  return (
    <div className="sp-controls">
      <div className="sp-dock">{children}</div>
      <button
        className="sp-end"
        type="button"
        onClick={end}
        aria-label="End demo session"
        title="End"
      >
        <PhoneOff aria-hidden size={22} />
      </button>
    </div>
  );
}

function Status({ children }: { children: ReactNode }) {
  return (
    <span className="sp-status" role="status">
      {children}
    </span>
  );
}

function Drawing({ enabled }: { enabled: boolean }) {
  const [strokes, setStrokes] = useState<string[]>([]);
  const pointer = useRef<number | null>(null);
  function draw(event: PointerEvent<HTMLButtonElement>, start: boolean) {
    if (start) {
      if (event.button !== 0 || pointer.current !== null) return;
      pointer.current = event.pointerId;
      event.currentTarget.setPointerCapture(event.pointerId);
    }
    if (event.pointerId !== pointer.current) return;
    const { left, top, width, height } = event.currentTarget.getBoundingClientRect();
    const x = Math.round(((event.clientX - left) / width) * 1000);
    const y = Math.round(((event.clientY - top) / height) * 1000);
    setStrokes((lines) =>
      start
        ? [...lines.slice(-49), `M${x} ${y}l0 0`]
        : [...lines.slice(0, -1), `${lines.at(-1)}L${x} ${y}`],
    );
  }
  return (
    <>
      <svg aria-hidden className="sp-drawing" viewBox="0 0 1000 1000" preserveAspectRatio="none">
        <path
          d={strokes.join(' ')}
          fill="none"
          stroke="currentColor"
          strokeWidth="4"
          strokeLinecap="round"
          strokeLinejoin="round"
          vectorEffect="non-scaling-stroke"
        />
      </svg>
      {enabled && (
        <>
          <button
            className="sp-pen"
            type="button"
            aria-label="Draw on the screen, or press Enter to mark the peak"
            onPointerDown={(event) => draw(event, true)}
            onPointerMove={(event) => draw(event, false)}
            onLostPointerCapture={() => {
              pointer.current = null;
            }}
            onClick={(event) => {
              if (event.detail === 0)
                setStrokes((lines) => [...lines.slice(-49), 'M400 380Q500 50 600 380Z']);
            }}
          />
          <div className="sp-tools">
            <button
              type="button"
              disabled={!strokes.length}
              aria-label="Undo drawing"
              title="Undo"
              onClick={() => setStrokes((lines) => lines.slice(0, -1))}
            >
              <Undo2 size={18} />
            </button>
            <button
              type="button"
              disabled={!strokes.length}
              aria-label="Clear drawing"
              title="Clear"
              onClick={() => setStrokes([])}
            >
              <Trash2 size={18} />
            </button>
          </div>
        </>
      )}
    </>
  );
}

function FileDemo({ computer, close }: { computer: Computer; close: () => void }) {
  const [step, setStep] = useState<'ready' | 'sending' | 'sent'>('ready');
  useEffect(() => {
    if (step !== 'sending') return;
    const timer = setTimeout(() => setStep('sent'), 1300);
    return () => clearTimeout(timer);
  }, [step]);

  return (
    <div className="sp-panel">
      <button type="button" className="sp-close" aria-label="Close files" onClick={close}>
        <X size={18} />
      </button>
      <img src="/twilight.webp" alt="" width="84" height="52" />
      <strong>Summit.webp</strong>
      <button
        className="sp-submit"
        type="button"
        onClick={() => setStep('sending')}
        aria-disabled={step === 'sending'}
      >
        {step === 'sending' ? 'Sending…' : step === 'sent' ? 'Send again' : `Send to ${computer}`}
      </button>
      <span role="status">
        {step === 'sent' ? (
          <>
            <Check size={16} /> Delivered to {computer}
          </>
        ) : (
          'Sample file transfer'
        )}
      </span>
    </div>
  );
}

function Remote({ computer, end }: End & { computer: Computer }) {
  const [second, setSecond] = useState(false);
  const [tool, setTool] = useState<'pen' | 'files' | null>(null);
  const daylight = (computer === 'Work Mac') !== second;
  return (
    <>
      <div className={daylight ? 'sp-day' : 'sp-dusk'} />
      <Status>
        Controlling {computer} · Display {second ? 2 : 1}
      </Status>
      <Dock end={end}>
        <Tool
          icon={Monitor}
          onClick={() => {
            setSecond(!second);
            setTool(null);
          }}
        >
          Displays
        </Tool>
        <Tool
          icon={PenTool}
          active={tool === 'pen'}
          onClick={() => setTool(tool === 'pen' ? null : 'pen')}
        >
          Pen
        </Tool>
        <Tool
          icon={Folder}
          active={tool === 'files'}
          onClick={() => setTool(tool === 'files' ? null : 'files')}
        >
          Files
        </Tool>
      </Dock>
      <Drawing enabled={tool === 'pen'} key={String(second)} />
      {tool === 'files' && <FileDemo computer={computer} close={() => setTool(null)} />}
    </>
  );
}

function Support({ end }: End) {
  const [access, setAccess] = useState<'waiting' | 'view' | 'control' | 'removed' | 'declined'>(
    'waiting',
  );
  if (access === 'removed' || access === 'declined') {
    return (
      <>
        <div className="sp-day" />
        <Status>{access === 'removed' ? 'Maya left' : 'Request declined'}</Status>
        <Dock end={end}>
          <Tool icon={RotateCcw} onClick={() => setAccess('waiting')}>
            Replay invite
          </Tool>
        </Dock>
      </>
    );
  }

  const waiting = access === 'waiting';
  const control = access === 'control';
  return (
    <>
      <div className="sp-day" />
      <Status>
        {waiting ? 'Waiting for approval' : control ? 'Maya has control' : 'Maya · View only'}
      </Status>
      {waiting && (
        <div className="sp-panel">
          <div className="sp-avatar" />
          <strong>Maya wants to join</strong>
          <span>She’ll start in view-only mode.</span>
        </div>
      )}
      {control && (
        <div className="sp-pointer" aria-hidden>
          <MousePointer2 size={24} />
          <span>Maya</span>
        </div>
      )}
      <Dock end={end}>
        <Tool
          icon={waiting ? UserCheck : MousePointer2}
          onClick={() => setAccess(access === 'view' ? 'control' : 'view')}
        >
          {waiting ? 'Admit' : control ? 'Stop control' : 'Allow control'}
        </Tool>
        <Tool icon={UserMinus} onClick={() => setAccess(waiting ? 'declined' : 'removed')}>
          {waiting ? 'Decline' : 'Remove'}
        </Tool>
      </Dock>
    </>
  );
}

function Meet({ end }: End) {
  const [mic, setMic] = useState(false);
  const [sharing, setSharing] = useState(false);
  const [pin, setPin] = useState<string | null>(null);
  return (
    <>
      {sharing ? (
        <div className="sp-dusk" />
      ) : (
        <div className="sp-people">
          {['Maya', 'Leo'].map((name) => (
            <button
              key={name}
              type="button"
              aria-label={`${pin === name ? 'Unpin' : 'Pin'} ${name}`}
              aria-pressed={pin === name}
              onClick={() => setPin(pin === name ? null : name)}
            >
              <span>
                {pin === name ? <PinOff size={15} /> : <Pin size={15} />}
                {name}
              </span>
            </button>
          ))}
        </div>
      )}
      <Status>
        {sharing ? 'Sharing your screen' : pin ? `${pin} pinned` : 'Meet'} · Mic{' '}
        {mic ? 'on' : 'off'}
      </Status>
      <Dock end={end}>
        <Tool icon={mic ? Mic : MicOff} active={mic} onClick={() => setMic(!mic)}>
          Mic
        </Tool>
        <Tool
          icon={sharing ? MonitorOff : MonitorUp}
          active={sharing}
          onClick={() => setSharing(!sharing)}
        >
          {sharing ? 'Stop sharing' : 'Share'}
        </Tool>
      </Dock>
    </>
  );
}

export function Session({ mode, computer }: SessionProps) {
  const [ended, setEnded] = useState(false);
  const stage = useRef<HTMLElement>(null);
  function toggleSession() {
    setEnded(!ended);
    stage.current?.focus({ preventScroll: true });
  }
  return (
    <section
      className="session-preview"
      ref={stage}
      tabIndex={-1}
      aria-label="Interactive session demo"
    >
      {ended ? (
        <div className="sp-panel">
          <strong role="status">Session ended</strong>
          <button type="button" className="sp-submit" onClick={toggleSession}>
            <RotateCcw size={16} />
            Replay
          </button>
        </div>
      ) : mode === 'remote' ? (
        <Remote computer={computer} end={toggleSession} />
      ) : mode === 'support' ? (
        <Support end={toggleSession} />
      ) : (
        <Meet end={toggleSession} />
      )}
    </section>
  );
}
