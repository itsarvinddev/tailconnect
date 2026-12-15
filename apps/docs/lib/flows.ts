// One source for illustrated steps, accessible reading order and the Markdown editions.
export type Stop = [
  icon:
    | 'screen'
    | 'laptop'
    | 'camera'
    | 'network'
    | 'file'
    | 'check'
    | 'person'
    | 'audio'
    | 'search'
    | 'chart'
    | 'book'
    | 'code',
  title: string,
  detail: string,
];
type Flow = { title: string; steps: [Stop, Stop, Stop] };
export const flows: Record<string, Flow> = {
  '/docs/getting-started/first-connection': {
    title: 'Your first connection',
    steps: [
      ['screen', 'Host', 'Keep the desktop awake and ready to share.'],
      ['network', 'Tailnet', 'Sign in on both devices with the same account.'],
      ['laptop', 'Viewer', 'Choose the desktop in Computers and connect.'],
    ],
  },
  '/docs/connections/guest-access': {
    title: 'A guest’s path into a meeting',
    steps: [
      ['person', 'Host', 'Copy the invitation for the intended network.'],
      ['laptop', 'Guest', 'Open the link and request to join.'],
      ['check', 'Host', 'Check the name and admit the guest for viewing.'],
    ],
  },
  '/docs/sessions/screen-sharing': {
    title: 'What a viewer sees',
    steps: [
      ['screen', 'Display', 'The selected screen fills the main view.'],
      ['camera', 'Camera', 'The presenter appears in a movable tile.'],
      ['audio', 'Sound', 'Check shared audio separately from the microphone.'],
    ],
  },
  '/docs/sessions/files-and-clipboard': {
    title: 'From attachment to saved file',
    steps: [
      ['file', 'Sender', 'Attach the file and send it to the room.'],
      ['check', 'Host', 'Finish the upload and verify the transfer.'],
      ['laptop', 'Recipient', 'Save a copy before the room closes.'],
    ],
  },
  '/docs/sessions/quality': {
    title: 'Finding the slowest step',
    steps: [
      ['screen', 'Capture', 'Compare the source refresh rate with the target.'],
      ['network', 'Transport', 'Check the route, loss and round-trip time.'],
      ['chart', 'Playback', 'Measure received frames while the picture moves.'],
    ],
  },
  '/docs/developers/architecture': {
    title: 'How a meeting starts',
    steps: [
      ['laptop', 'Client', 'The desktop or browser opens the room.'],
      ['code', 'Host', 'The Go service handles admission and signaling.'],
      ['network', 'WebRTC', 'Peers exchange media with the host.'],
    ],
  },
  '/docs/reference/ai-agents': {
    title: 'Choosing context for a question',
    steps: [
      ['search', 'Find', 'Start with the topic index in llms.txt.'],
      ['book', 'Read', 'Load the relevant Markdown page or section.'],
      ['check', 'Verify', 'Cite the guide and check the installed version.'],
    ],
  },
  '/docs/developers/documentation': {
    title: 'One guide, three places to read it',
    steps: [
      ['file', 'MDX', 'Edit the page and its navigation entry.'],
      ['code', 'Build', 'Export HTML, local search and Markdown.'],
      ['check', 'Verify', 'Check the website and both LLM indexes.'],
    ],
  },
};

export function describeFlow(url: string) {
  const flow = flows[url];
  if (!flow) return '';
  const steps = flow.steps.map(([, title, detail], i) => `${i + 1}. **${title}** — ${detail}`);
  return [`**${flow.title}**`, '', ...steps].join('\n');
}
