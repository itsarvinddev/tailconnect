import {
  Cable,
  ChevronDown,
  FolderOpen,
  Languages,
  MonitorCog,
  MousePointer2,
  Radio,
  ShieldCheck,
  SlidersHorizontal,
  Smartphone,
  Video,
} from 'lucide-react';
import { useRef } from 'react';

const groups = [
  {
    title: 'Your computers',
    icon: Radio,
    copy: 'See which computers are online and keep optional screen previews on your viewing device. Save your own devices for unattended access, wake supported machines with Wake-on-LAN, or invite a device from another Tailscale network.',
  },
  {
    title: 'Connection options',
    icon: Cable,
    copy: 'Connect through built-in Tailscale, a direct HTTPS link on a LAN or VPN, or an account-free Tailcat code between two TailConnect apps. Rotate links and codes when access changes. Temporary browser invites also work by QR code.',
  },
  {
    title: 'Access and privacy',
    icon: ShieldCheck,
    copy: 'Add a six-digit PIN to an invite. Start guests in view-only mode, grant control individually or set rules for trusted people. Panic Cut stops all remote input. Optional Mac and Windows helpers support remote unlock for approved users, with Windows elevation support. Privacy Screen can hide the local display on supported hosts.',
  },
  {
    title: 'Displays, audio and video',
    icon: MonitorCog,
    copy: 'Switch monitors, create a virtual display, match the viewer’s resolution and restore the original size. Stream desktop audio alongside adaptive video. Choose a quality profile, check live stats and use hardware H.264, HEVC or HDR video where supported.',
  },
  {
    title: 'Touch and keyboard',
    icon: Smartphone,
    copy: 'Tap directly or use your phone as a trackpad. Pinch to zoom, drag with a finger and use the modifier bar for keyboard shortcuts. Follow the remote cursor and remap Command and Control when switching platforms.',
  },
  {
    title: 'Files and clipboard',
    icon: FolderOpen,
    copy: 'Sync text, formatted content and images both ways. Download copied files or drop files and folders into Downloads, onto the desktop, onto the clipboard or into a supported window. Interrupted uploads can resume, with SHA-256 checks for file integrity.',
  },
  {
    title: 'Meetings and collaboration',
    icon: Video,
    copy: 'Host voice and video calls for up to six people. Share a screen, chat and see who’s present. Follow the active speaker, pin a participant, switch layouts, use push-to-talk and filter background noise. Point with a laser, draw together, save a snapshot or record a session locally.',
  },
  {
    title: 'Appearance and languages',
    icon: Languages,
    copy: 'Choose Pointer T, Sea Glass, Dusk, Paper Crane or Ribbon in light, dark or system mode. The app speaks English, French, German, Japanese, Korean, Portuguese, Spanish, and Simplified and Traditional Chinese.',
  },
  {
    title: 'Host tools and updates',
    icon: SlidersHorizontal,
    copy: 'Check permissions and capture readiness, review local activity and get desktop alerts. Inspect or disable usage reports. TailConnect verifies update downloads and can roll back a failed startup. A headless agent and command-line tools are available for managed setups.',
  },
];

const questions = [
  [
    'Where can I run TailConnect?',
    'Install the desktop app on the Mac, Windows or Linux computer you want to access. View it from another computer, a phone or a tablet. Features such as virtual displays, hardware video and remote unlock depend on the host and its permissions.',
  ],
  [
    'Do guests need to install anything?',
    'A guest can open a temporary link in a browser, enter a PIN if required and wait for the host to admit them. To let someone control your own computer, run TailConnect on that computer and grant them control.',
  ],
  [
    'Do I need a Tailscale account?',
    'A private tailnet uses a Tailscale sign-in. Guests joining a public browser link don’t need one. For account-free access between two TailConnect installations, turn on Tailcat and share a code.',
  ],
  [
    'Is the connection always direct?',
    'TailConnect tries to connect devices directly using WebRTC. Some networks need a relay. Your host runs the session and handles small-group calls, so you don’t need to set up a separate meeting server.',
  ],
  [
    'Can I stop remote control?',
    'Yes. You can revoke a guest’s control while keeping them in the room, remove them, or use Panic Cut to stop all remote input at once. Unattended access is a separate option for your own devices.',
  ],
  [
    'What usage data leaves my device?',
    'Usage reports include information such as app version, platform and connection type. They exclude typed text, clipboard contents and file names. You can inspect the report and turn off sharing in Settings.',
  ],
];

export function Features() {
  const cursor = useRef<HTMLSpanElement>(null);
  return (
    <section id="features" className="features section" aria-labelledby="features-heading">
      <div className="wrap split">
        <div className="feature-intro">
          <h2 id="features-heading">Inside TailConnect</h2>
          <figure
            className="office"
            onPointerMove={(event) => {
              if (event.pointerType === 'touch' || !cursor.current) return;
              const box = event.currentTarget.getBoundingClientRect();
              const x = (event.clientX - box.left) / box.width;
              const y = (event.clientY - box.top) / box.height;
              cursor.current.style.left = `${30 + x * 33}%`;
              cursor.current.style.top = `${50 + y * 14}%`;
            }}
            onPointerLeave={() => cursor.current?.removeAttribute('style')}
          >
            <img
              src="/office.webp"
              alt="An alpine home office with a sleeping cat beside the computer"
              width="1254"
              height="1254"
              loading="lazy"
            />
            <span ref={cursor} aria-hidden="true">
              <MousePointer2 size={22} fill="currentColor" />
              <b>You</b>
            </span>
          </figure>
        </div>
        <div className="topics">
          {groups.map(({ title, icon: Icon, copy }, index) => (
            <details key={title} open={index === 0}>
              <summary>
                <Icon size={22} />
                {title}
                <ChevronDown className="chevron" size={20} />
              </summary>
              <p>{copy}</p>
            </details>
          ))}
        </div>
      </div>
    </section>
  );
}

export function Questions() {
  return (
    <section id="faq" className="wrap section split questions" aria-labelledby="faq-heading">
      <h2 id="faq-heading">Frequently asked questions</h2>
      <div>
        {questions.map(([title, copy]) => (
          <details key={title}>
            <summary>
              {title}
              <ChevronDown className="chevron" size={20} />
            </summary>
            <p>{copy}</p>
          </details>
        ))}
      </div>
    </section>
  );
}
