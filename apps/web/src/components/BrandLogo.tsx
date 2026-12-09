import { useId } from 'react';

interface TailAssistLogoProps {
  size?: number | string;
  className?: string;
}

/** Canonical TailAssist artwork; geometry matches scripts/gen-desktop-icons.mjs. */
export function TailAssistLogo({ size = 32, className }: TailAssistLogoProps) {
  const id = useId();

  return (
    <svg
      xmlns="http://www.w3.org/2000/svg"
      width={size}
      height={size}
      viewBox="0 0 512 512"
      fill="none"
      role="img"
      aria-labelledby={`${id}-title`}
      focusable="false"
      className={className}
    >
      <title id={`${id}-title`}>TailAssist</title>
      <defs>
        <linearGradient
          id={`${id}-tile`}
          x1="72"
          y1="32"
          x2="432"
          y2="488"
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#0F1B33" />
          <stop offset="1" stopColor="#070D1A" />
        </linearGradient>
        <radialGradient id={`${id}-light`} cx="140" cy="100" r="420" gradientUnits="userSpaceOnUse">
          <stop stopColor="#223F68" stopOpacity=".34" />
          <stop offset="1" stopColor="#223F68" stopOpacity="0" />
        </radialGradient>
        <linearGradient
          id={`${id}-edge`}
          x1="256"
          y1="20"
          x2="256"
          y2="492"
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#BAE6FD" stopOpacity=".24" />
          <stop offset="1" stopColor="#BAE6FD" stopOpacity=".025" />
        </linearGradient>
        <linearGradient
          id={`${id}-signal`}
          x1="132"
          y1="132"
          x2="370"
          y2="222"
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#38BDF8" />
          <stop offset=".5" stopColor="#0EA5E9" />
          <stop offset="1" stopColor="#6366F1" />
        </linearGradient>
        <linearGradient
          id={`${id}-pointer`}
          x1="244"
          y1="230"
          x2="350"
          y2="390"
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#F0FDFF" />
          <stop offset=".55" stopColor="#BAE6FD" />
          <stop offset="1" stopColor="#818CF8" />
        </linearGradient>
      </defs>
      <rect x="20" y="20" width="472" height="472" rx="112" fill={`url(#${id}-tile)`} />
      <rect x="20" y="20" width="472" height="472" rx="112" fill={`url(#${id}-light)`} />
      <rect
        x="21"
        y="21"
        width="470"
        height="470"
        rx="111"
        stroke={`url(#${id}-edge)`}
        strokeWidth="2"
      />
      <path
        d="M176 132H332A48 48 0 0 1 380 180V220A18 18 0 0 1 344 220V180A12 12 0 0 0 332 168H176A12 12 0 0 0 164 180V296A12 12 0 0 0 176 308H224A18 18 0 0 1 224 344H176A48 48 0 0 1 128 296V180A48 48 0 0 1 176 132Z"
        fill={`url(#${id}-signal)`}
      />
      <circle cx="362" cy="220" r="6" fill="#E0F2FE" fillOpacity=".9" />
      <circle cx="224" cy="326" r="6" fill="#E0F2FE" fillOpacity=".9" />
      <path
        d="M244 230L370 306L320 320L350 372L320 390L288 336L260 368Z"
        fill={`url(#${id}-pointer)`}
      />
      <path
        d="M244 230L370 306L320 320L350 372L336 380.4L303 314Z"
        fill="#38BDF8"
        fillOpacity=".28"
      />
    </svg>
  );
}
