import { type CSSProperties, useId } from 'react';
import mark from './pointer-t.json';

interface TailAssistLogoProps {
  size?: number | string;
  className?: string;
}

/** Pointer T uses the same paths and gradients as the packaged application icons. */
export function TailAssistLogo({ size = 32, className }: TailAssistLogoProps) {
  const id = useId();
  const stops = (part: 'letter' | 'pointer') =>
    mark.light[part].map((color, index, colors) => (
      <stop
        key={color}
        offset={index / (colors.length - 1)}
        stopColor={color}
        style={{ '--ta-logo-on-dark': mark.dark[part][index] } as CSSProperties}
      />
    ));

  return (
    <svg
      xmlns="http://www.w3.org/2000/svg"
      width={size}
      height={size}
      viewBox="0 0 100 100"
      role="img"
      aria-label="TailAssist"
      focusable="false"
      className={className}
      data-pointer-t=""
    >
      <defs>
        <linearGradient id={`${id}-letter`} x1="0.25" y1="0" x2="0.5" y2="1">
          {stops('letter')}
        </linearGradient>
        <linearGradient id={`${id}-pointer`} x1="0.12" y1="0" x2="0.85" y2="1">
          {stops('pointer')}
        </linearGradient>
      </defs>
      <g transform={`rotate(${mark.angle} 46 45)`}>
        <path fill={`url(#${id}-letter)`} d={mark.letter} />
        <path fill={`url(#${id}-pointer)`} d={mark.pointer} />
      </g>
    </svg>
  );
}
