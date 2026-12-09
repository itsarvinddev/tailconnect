import { useId } from 'react';

interface TailAssistLogoProps {
  size?: number | string;
  className?: string;
}

type GradientStop = [offset: number, color: string, opacity?: number];

const GLASS_GRADIENTS: {
  name: string;
  x2: number;
  y2: number;
  stops: GradientStop[];
}[] = [
  {
    name: 'rear-side',
    x2: 0.8,
    y2: 1,
    stops: [
      [0, '#3C58B4'],
      [0.7, '#293A92'],
      [1, '#232F76'],
    ],
  },
  {
    name: 'rear-face',
    x2: 0.8,
    y2: 1,
    stops: [
      [0, '#80A7F6'],
      [0.47, '#3F59B8'],
      [1, '#26377B'],
    ],
  },
  {
    name: 'rear-rim',
    x2: 1,
    y2: 1,
    stops: [
      [0, '#98BCF5'],
      [0.45, '#6789E7', 0.48],
      [1, '#8999FF', 0.62],
    ],
  },
  {
    name: 'front-side',
    x2: 1,
    y2: 0.8,
    stops: [
      [0, '#52B8CB'],
      [0.46, '#2769AE'],
      [1, '#2463B5'],
    ],
  },
  {
    name: 'front-face',
    x2: 0.83,
    y2: 1,
    stops: [
      [0, '#A1F6FA'],
      [0.27, '#76D7F1'],
      [0.62, '#4DA9E9'],
      [1, '#2964CA'],
    ],
  },
  {
    name: 'front-rim',
    x2: 1,
    y2: 1,
    stops: [
      [0, '#CEFCFF'],
      [0.49, '#9EEBFF', 0.8],
      [1, '#72B5FF', 0.37],
    ],
  },
  {
    name: 'catchlight',
    x2: 0.62,
    y2: 1,
    stops: [
      [0, '#E2F9FF', 0.34],
      [0.45, '#A4D7FF', 0.07],
      [1, '#A4D7FF', 0.34],
    ],
  },
  {
    name: 'camera',
    x2: 0.76,
    y2: 1,
    stops: [
      [0, '#183C78'],
      [0.48, '#225695'],
      [1, '#2B79BB'],
    ],
  },
  {
    name: 'camera-rim',
    x2: 0.55,
    y2: 1,
    stops: [
      [0, '#244B90'],
      [0.5, '#72B3DE'],
      [1, '#AEF3FF'],
    ],
  },
];

const TILE_PATH =
  'M256 20C344 20 417 20 454.5 57.5C492 95 492 168 492 256C492 344 492 417 454.5 454.5C417 492 344 492 256 492C168 492 95 492 57.5 454.5C20 417 20 344 20 256C20 168 20 95 57.5 57.5C95 20 168 20 256 20Z';
const PROJECTION = '0.883 -0.204 0.046 0.934';

/** Vector counterpart of the glass display mark in gen-desktop-icons.mjs. */
export function TailAssistLogo({ size = 32, className }: TailAssistLogoProps) {
  const id = useId();
  const paint = (name: string) => `url(#${id}-${name})`;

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
        <radialGradient id={`${id}-tile`} cx={210} cy={155} r={372} gradientUnits="userSpaceOnUse">
          <stop stopColor="#17243E" />
          <stop offset={0.56} stopColor="#131C30" />
          <stop offset={1} stopColor="#090E1A" />
        </radialGradient>
        <linearGradient
          id={`${id}-tile-rim`}
          x1={98}
          y1={20}
          x2={426}
          y2={492}
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#52698A" stopOpacity={0.72} />
          <stop offset={0.46} stopColor="#405575" stopOpacity={0.35} />
          <stop offset={1} stopColor="#1B2B47" stopOpacity={0.48} />
        </linearGradient>
        {GLASS_GRADIENTS.map(({ name, x2, y2, stops }) => (
          <linearGradient key={name} id={`${id}-${name}`} x2={x2} y2={y2}>
            {stops.map(([offset, color, opacity]) => (
              <stop key={offset} offset={offset} stopColor={color} stopOpacity={opacity} />
            ))}
          </linearGradient>
        ))}
        <radialGradient id={`${id}-lens`} cx={0.38} cy={0.32} r={0.65}>
          <stop stopColor="#E7FFFF" />
          <stop offset={0.38} stopColor="#85D9FF" />
          <stop offset={1} stopColor="#2B77B8" />
        </radialGradient>
        <filter
          id={`${id}-shadow`}
          x="-18%"
          y="-18%"
          width="146%"
          height="151%"
          colorInterpolationFilters="sRGB"
        >
          <feDropShadow dx={5} dy={11} stdDeviation={9} floodColor="#020713" floodOpacity={0.58} />
        </filter>
      </defs>
      <path d={TILE_PATH} fill={paint('tile')} stroke={paint('tile-rim')} strokeWidth={1.5} />
      <g filter={paint('shadow')}>
        <g transform={`matrix(${PROJECTION} 208 221)`}>
          <path
            d="M-93 -53H93L104.651 -43.237V62.763H-81.349L-93 53Z"
            fill={paint('rear-side')}
            stroke={paint('rear-side')}
            strokeWidth={40}
            strokeLinejoin="round"
          />
          <rect x={-113} y={-73} width={226} height={146} rx={20} fill={paint('rear-face')} />
          <rect
            x={-112}
            y={-72}
            width={224}
            height={144}
            rx={19}
            stroke={paint('rear-rim')}
            strokeWidth={2}
          />
          <rect
            x={-106}
            y={-66}
            width={212}
            height={132}
            rx={13}
            stroke={paint('catchlight')}
            strokeWidth={1.7}
          />
        </g>
        <g transform={`matrix(${PROJECTION} 289 280)`}>
          <path
            d="M-98 -56H98L109.651 -46.237V65.763H-86.349L-98 56Z"
            fill={paint('front-side')}
            stroke={paint('front-side')}
            strokeWidth={44}
            strokeLinejoin="round"
          />
          <rect x={-120} y={-78} width={240} height={156} rx={22} fill={paint('front-face')} />
          <rect
            x={-119}
            y={-77}
            width={238}
            height={154}
            rx={21}
            stroke={paint('front-rim')}
            strokeWidth={2}
          />
          <rect
            x={-113}
            y={-71}
            width={226}
            height={142}
            rx={15}
            stroke={paint('catchlight')}
            strokeWidth={1.7}
          />
          <g transform="translate(0 -4)">
            <path
              d="M-48 -31H8Q21 -31 21 -18V-13L58 -26Q66 -29 66 -20V20Q66 29 58 26L21 13V18Q21 31 8 31H-48Q-61 31 -61 18V-18Q-61 -31 -48 -31Z"
              fill={paint('camera')}
              stroke={paint('camera-rim')}
              strokeWidth={2.6}
            />
            <circle cx={-22} cy={0} r={12.5} fill="#2B619C" />
            <circle cx={-22} cy={0} r={8} fill={paint('lens')} />
          </g>
        </g>
      </g>
    </svg>
  );
}
