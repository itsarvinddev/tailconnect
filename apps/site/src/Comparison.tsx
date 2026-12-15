import { ArrowUpRight } from 'lucide-react';
import { useState } from 'react';
import { BrandLogo } from '../../web/src/components/BrandLogo';

const rows = [
  [
    'Getting started',
    'Pick a private computer or host a meeting for up to six.',
    'Choose a computer and enter its PIN.',
    'Start or join a meeting.',
  ],
  [
    'Inviting someone',
    'Send a browser link or QR code. Add a PIN if needed and approve each guest.',
    'Share a single-use support code and approve the connection.',
    'Share a meeting link. Hosts can enable browser joining.',
  ],
  [
    'Handing over control',
    'Guests start in view-only mode. Grant and revoke control per person.',
    'Approving a support request gives the helper full access.',
    'A presenter can grant control while sharing their screen.',
  ],
  [
    'On an iPhone',
    'Use a browser trackpad, pinch to zoom and send modifier keys.',
    'Use a virtual trackpad in the app or browser.',
    'Join a meeting. Remote control is unavailable on iPhone.',
  ],
];

const guides = [
  ['Chrome Remote Desktop', 'https://support.google.com/chrome/answer/1649523?hl=en'],
  [
    'Chrome on iOS',
    'https://support.google.com/chrome/answer/1649523?co=GENIE.Platform%3DiOS&hl=en',
  ],
  [
    'Zoom guest access',
    'https://support.zoom.com/hc/en/article?id=zm_kb&sysparm_article=KB0059553',
  ],
  [
    'Zoom remote control',
    'https://support.zoom.com/hc/en/article?id=zm_kb&sysparm_article=KB0065790',
  ],
];

export function Comparison() {
  const [other, setOther] = useState('chrome');
  return (
    <section id="compare" className="wrap section compare" aria-labelledby="compare-heading">
      <h2 id="compare-heading">How TailConnect compares</h2>
      <p>Control your own computer, invite a helper and host a call in the same app.</p>
      <label>
        Compare with
        <select value={other} onChange={(e) => setOther(e.target.value)}>
          <option value="chrome">Chrome Remote Desktop</option>
          <option value="zoom">Zoom Meetings</option>
        </select>
      </label>
      <table data-compare={other} aria-labelledby="compare-heading">
        <thead>
          <tr>
            <td className="compare-spacer" />
            <th scope="col">
              <span className="compare-brand">
                <BrandLogo size={30} decorative /> TailConnect
              </span>
            </th>
            <th scope="col">Chrome Remote Desktop</th>
            <th scope="col">Zoom Meetings</th>
          </tr>
        </thead>
        <tbody>
          {rows.map(([heading, ours, chrome, zoom]) => (
            <tr key={heading}>
              <th className="row-label" scope="row">
                {heading}
              </th>
              <td>{ours}</td>
              <td>{chrome}</td>
              <td>{zoom}</td>
            </tr>
          ))}
        </tbody>
      </table>
      <div className="references">
        <strong>Product guides</strong>
        {guides.map(([label, link]) => (
          <a href={link} key={link} target="_blank" rel="noreferrer">
            {label}
            <ArrowUpRight size={15} />
          </a>
        ))}
      </div>
    </section>
  );
}
