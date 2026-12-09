import { useId } from 'react';

interface TailAssistLogoProps {
  size?: number | string;
  className?: string;
}

const RIBBON =
  'M136 131H376A38 38 0 0 1 414 169V181A38 38 0 0 1 376 219H329A25 25 0 0 0 304 244V340A42 42 0 0 1 262 382H250A42 42 0 0 1 208 340V244A25 25 0 0 0 183 219H136A38 38 0 0 1 98 181V169A38 38 0 0 1 136 131Z';
const FACE =
  'M136 131H376A38 38 0 0 1 414 169V181A38 38 0 0 1 376 219H329C273 219 254 302 208 338V244A25 25 0 0 0 183 219H136A38 38 0 0 1 98 181V169A38 38 0 0 1 136 131Z';

/** Standalone folded-ribbon mark matching the desktop logo SVG. */
export function TailAssistLogo({ size = 32, className }: TailAssistLogoProps) {
  const id = useId();
  const ref = (name: string) => `url(#${id}-${name})`;

  return (
    <svg
      xmlns="http://www.w3.org/2000/svg"
      width={size}
      height={size}
      viewBox="76 75 360 360"
      fill="none"
      role="img"
      aria-labelledby={`${id}-title`}
      focusable="false"
      className={className}
    >
      <title id={`${id}-title`}>TailAssist</title>
      <defs>
        <linearGradient
          id={`${id}-depth`}
          x1={127}
          y1={128}
          x2={344}
          y2={391}
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#A1CFFF" />
          <stop offset={1} stopColor="#4166CE" />
        </linearGradient>
        <linearGradient
          id={`${id}-face`}
          x1={132}
          y1={137}
          x2={295}
          y2={350}
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#92CBFF" />
          <stop offset={1} stopColor="#4365DB" />
        </linearGradient>
        <linearGradient
          id={`${id}-fold`}
          x1={204}
          y1={229}
          x2={298}
          y2={383}
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#3658BF" />
          <stop offset={1} stopColor="#6F91F3" />
        </linearGradient>
        <linearGradient
          id={`${id}-rim`}
          x1={136}
          y1={135}
          x2={336}
          y2={357}
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#fff" stopOpacity={0.78} />
          <stop offset={0.55} stopColor="#fff" stopOpacity={0.17} />
          <stop offset={1} stopColor="#fff" stopOpacity={0.58} />
        </linearGradient>
        <clipPath id={`${id}-silhouette`}>
          <path d={RIBBON} />
        </clipPath>
        <filter id={`${id}-crease`} x="-35%" y="-25%" width="180%" height="160%">
          <feGaussianBlur stdDeviation={6} />
        </filter>
      </defs>
      <g transform="rotate(-6 256 256)">
        <path d={RIBBON} transform="translate(3 11)" fill={ref('depth')} />
        <path d={RIBBON} fill={ref('fold')} />
        <path
          d="M329 219C273 219 254 302 208 338"
          clipPath={ref('silhouette')}
          filter={ref('crease')}
          stroke="#172F7B"
          strokeWidth={14}
          opacity={0.63}
        />
        <path
          d={FACE}
          fill={ref('face')}
          stroke={ref('rim')}
          strokeWidth={2}
          strokeLinejoin="round"
        />
      </g>
    </svg>
  );
}
