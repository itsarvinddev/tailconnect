import { useId } from 'react';
import mark from './pointer-t.json';

interface BrandLogoProps {
  size?: number | string;
  className?: string;
  decorative?: boolean;
}

/** The app and its palette previews supply the colours. The public site uses the original mark. */
export function BrandLogo({ size = 32, className, decorative }: BrandLogoProps) {
  const id = useId();
  return (
    <svg
      xmlns="http://www.w3.org/2000/svg"
      width={size}
      height={size}
      viewBox="0 0 100 100"
      role="img"
      aria-label={decorative ? undefined : 'TailConnect'}
      aria-hidden={decorative}
      focusable="false"
      className={className}
      data-pointer-t=""
    >
      <defs>
        <linearGradient id={`${id}-letter`} x1="0.25" y1="0" x2="0.5" y2="1">
          <stop offset="0" stopColor={`var(--logo-letter-start, ${mark.light.letter[0]})`} />
          <stop offset="0.5" stopColor={`var(--logo-letter, ${mark.light.letter[1]})`} />
          <stop offset="1" stopColor={`var(--logo-letter-end, ${mark.light.letter[2]})`} />
        </linearGradient>
        <linearGradient id={`${id}-pointer`} x1="0.12" y1="0" x2="0.85" y2="1">
          <stop offset="0" stopColor={`var(--logo-pointer-start, ${mark.light.pointer[0]})`} />
          <stop offset="1" stopColor={`var(--logo-pointer, ${mark.light.pointer[1]})`} />
        </linearGradient>
      </defs>
      <g transform={`rotate(${mark.angle} 46 45)`}>
        <path fill={`url(#${id}-letter)`} d={mark.letter} />
        <path fill={`url(#${id}-pointer)`} d={mark.pointer} />
      </g>
    </svg>
  );
}
