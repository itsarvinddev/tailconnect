import { useId } from 'react';

interface TailAssistLogoProps {
  size?: number | string;
  className?: string;
}

/** Canonical 3D mark; geometry and materials match gen-desktop-icons.mjs. */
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
          id={`${id}-chassis`}
          x1="68"
          y1="24"
          x2="424"
          y2="496"
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#273E5C" />
          <stop offset=".18" stopColor="#13223C" />
          <stop offset=".62" stopColor="#0B1529" />
          <stop offset="1" stopColor="#030711" />
        </linearGradient>
        <linearGradient
          id={`${id}-rim`}
          x1="80"
          y1="20"
          x2="390"
          y2="492"
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#D0EAF5" stopOpacity=".7" />
          <stop offset=".32" stopColor="#7B9FBF" stopOpacity=".22" />
          <stop offset=".68" stopColor="#12233C" stopOpacity="0" />
          <stop offset="1" stopColor="#6383B0" stopOpacity=".14" />
        </linearGradient>
        <radialGradient id={`${id}-dish`} cx="188" cy="130" r="384" gradientUnits="userSpaceOnUse">
          <stop stopColor="#213855" />
          <stop offset=".55" stopColor="#101C32" />
          <stop offset="1" stopColor="#080F20" />
        </radialGradient>
        <radialGradient
          id={`${id}-bounce`}
          cx="182"
          cy="190"
          r="212"
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#0EA5E9" stopOpacity=".15" />
          <stop offset="1" stopColor="#0EA5E9" stopOpacity="0" />
        </radialGradient>
        <radialGradient
          id={`${id}-indigo-bounce`}
          cx="353"
          cy="275"
          r="159"
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#6366F1" stopOpacity=".14" />
          <stop offset="1" stopColor="#6366F1" stopOpacity="0" />
        </radialGradient>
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
          id={`${id}-tube-side`}
          x1="145"
          y1="132"
          x2="357"
          y2="340"
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#075574" />
          <stop offset=".5" stopColor="#063D89" />
          <stop offset="1" stopColor="#27226F" />
        </linearGradient>
        <radialGradient
          id={`${id}-pearl`}
          cx=".3"
          cy=".24"
          r=".82"
          gradientUnits="objectBoundingBox"
        >
          <stop stopColor="#FFFFFF" />
          <stop offset=".48" stopColor="#EDFDFF" />
          <stop offset=".66" stopColor="#A6EDFF" />
          <stop offset=".83" stopColor="#59B5EF" />
          <stop offset="1" stopColor="#4556B5" />
        </radialGradient>
        <linearGradient
          id={`${id}-pointer-side`}
          x1="251"
          y1="252"
          x2="353"
          y2="395"
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#70B9D9" />
          <stop offset=".5" stopColor="#35799E" />
          <stop offset="1" stopColor="#3F438E" />
        </linearGradient>
        <linearGradient
          id={`${id}-pointer`}
          x1="244"
          y1="230"
          x2="325"
          y2="394"
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#F0FDFF" />
          <stop offset=".42" stopColor="#D2F4FF" />
          <stop offset="1" stopColor="#98C7EF" />
        </linearGradient>
        <linearGradient
          id={`${id}-facet`}
          x1="262"
          y1="244"
          x2="354"
          y2="377"
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#B9EFFF" />
          <stop offset=".5" stopColor="#83C9F7" />
          <stop offset="1" stopColor="#7E8FE0" />
        </linearGradient>
        <linearGradient
          id={`${id}-pointer-edge`}
          x1="244"
          y1="230"
          x2="351"
          y2="387"
          gradientUnits="userSpaceOnUse"
        >
          <stop stopColor="#FFFFFF" stopOpacity=".95" />
          <stop offset=".48" stopColor="#E3FAFF" stopOpacity=".7" />
          <stop offset="1" stopColor="#BFCFFF" stopOpacity=".16" />
        </linearGradient>
        <clipPath id={`${id}-tile-clip`}>
          <rect x="20" y="20" width="472" height="472" rx="112" />
        </clipPath>
        <clipPath id={`${id}-pointer-clip`}>
          <path d="M244 230L370 306L320 320L350 372L320 390L288 336L260 368Z" />
        </clipPath>
        <filter
          id={`${id}-tube-shadow`}
          x="-30%"
          y="-30%"
          width="170%"
          height="180%"
          colorInterpolationFilters="sRGB"
        >
          <feDropShadow dx="6" dy="12" stdDeviation="9" floodColor="#010410" floodOpacity=".72" />
          <feDropShadow dx="1" dy="4" stdDeviation="2" floodColor="#010511" floodOpacity=".55" />
        </filter>
        <filter
          id={`${id}-tube-glow`}
          x="-30%"
          y="-35%"
          width="160%"
          height="180%"
          colorInterpolationFilters="sRGB"
        >
          <feGaussianBlur stdDeviation="9" />
        </filter>
        <filter
          id={`${id}-chassis-surface`}
          x="-10%"
          y="-10%"
          width="120%"
          height="120%"
          colorInterpolationFilters="sRGB"
        >
          <feGaussianBlur in="SourceAlpha" stdDeviation="6" result="height" />
          <feDiffuseLighting
            in="height"
            surfaceScale="12"
            diffuseConstant=".65"
            lightingColor="#FFFFFF"
            result="diffuse"
          >
            <feDistantLight azimuth="232" elevation="48" />
          </feDiffuseLighting>
          <feComposite
            in="diffuse"
            in2="SourceGraphic"
            operator="arithmetic"
            k1=".8"
            k2="0"
            k3=".6"
            k4="0"
            result="lit"
          />
          <feSpecularLighting
            in="height"
            surfaceScale="12"
            specularConstant=".3"
            specularExponent="30"
            lightingColor="#B8DDF3"
            result="specular"
          >
            <feDistantLight azimuth="232" elevation="48" />
          </feSpecularLighting>
          <feComposite in="specular" in2="SourceAlpha" operator="in" result="reflection" />
          <feBlend in="lit" in2="reflection" mode="screen" result="surface" />
          <feComposite in="surface" in2="SourceAlpha" operator="in" />
        </filter>
        <filter
          id={`${id}-tube-surface`}
          x="-15%"
          y="-15%"
          width="130%"
          height="130%"
          colorInterpolationFilters="sRGB"
        >
          <feGaussianBlur in="SourceAlpha" stdDeviation="6" result="height" />
          <feDiffuseLighting
            in="height"
            surfaceScale="24"
            diffuseConstant=".8"
            lightingColor="#FFFFFF"
            result="diffuse"
          >
            <feDistantLight azimuth="232" elevation="48" />
          </feDiffuseLighting>
          <feComposite
            in="diffuse"
            in2="SourceGraphic"
            operator="arithmetic"
            k1=".8"
            k2="0"
            k3=".3"
            k4="0"
            result="lit"
          />
          <feSpecularLighting
            in="height"
            surfaceScale="24"
            specularConstant=".75"
            specularExponent="36"
            lightingColor="#DDF7FF"
            result="specular"
          >
            <feDistantLight azimuth="232" elevation="48" />
          </feSpecularLighting>
          <feComposite in="specular" in2="SourceAlpha" operator="in" result="reflection" />
          <feBlend in="lit" in2="reflection" mode="screen" result="surface" />
          <feComposite in="surface" in2="SourceAlpha" operator="in" />
        </filter>
        <filter id={`${id}-dish-soft`} x="-10%" y="-10%" width="120%" height="120%">
          <feGaussianBlur stdDeviation="3" />
        </filter>
        <filter
          id={`${id}-pointer-shadow`}
          x="-65%"
          y="-45%"
          width="240%"
          height="220%"
          colorInterpolationFilters="sRGB"
        >
          <feDropShadow dx="10" dy="19" stdDeviation="11" floodColor="#010413" floodOpacity=".6" />
          <feDropShadow dx="3" dy="7" stdDeviation="3" floodColor="#020719" floodOpacity=".54" />
        </filter>
        <filter
          id={`${id}-pearl-glow`}
          x="-125%"
          y="-125%"
          width="350%"
          height="350%"
          colorInterpolationFilters="sRGB"
        >
          <feDropShadow dx="0" dy="1" stdDeviation="4" floodColor="#7DD3FC" floodOpacity=".6" />
        </filter>
      </defs>
      <g clipPath={`url(#${id}-tile-clip)`}>
        <rect
          x="20"
          y="20"
          width="472"
          height="472"
          rx="112"
          fill={`url(#${id}-chassis)`}
          filter={`url(#${id}-chassis-surface)`}
        />
        <rect
          x="34"
          y="33"
          width="444"
          height="444"
          rx="98"
          fill={`url(#${id}-dish)`}
          filter={`url(#${id}-dish-soft)`}
        />
        <rect
          x="35"
          y="34"
          width="442"
          height="442"
          rx="97"
          stroke="#020815"
          strokeOpacity=".35"
          strokeWidth="2"
          filter={`url(#${id}-dish-soft)`}
        />
        <rect
          x="20.8"
          y="20.8"
          width="470.4"
          height="470.4"
          rx="111.2"
          stroke={`url(#${id}-rim)`}
          strokeWidth="1.6"
        />
        <rect x="20" y="20" width="472" height="472" fill={`url(#${id}-bounce)`} />
        <rect x="20" y="20" width="472" height="472" fill={`url(#${id}-indigo-bounce)`} />
        <path
          d="M224 326H176A30 30 0 0 1 146 296V180A30 30 0 0 1 176 150H332A30 30 0 0 1 362 180V220"
          transform="translate(0 6)"
          stroke={`url(#${id}-signal)`}
          strokeWidth="37"
          strokeLinecap="round"
          opacity=".33"
          filter={`url(#${id}-tube-glow)`}
        />
        <g filter={`url(#${id}-tube-shadow)`}>
          <path
            d="M176 132H332A48 48 0 0 1 380 180V220A18 18 0 0 1 344 220V180A12 12 0 0 0 332 168H176A12 12 0 0 0 164 180V296A12 12 0 0 0 176 308H224A18 18 0 0 1 224 344H176A48 48 0 0 1 128 296V180A48 48 0 0 1 176 132Z"
            transform="translate(1.5 5)"
            fill={`url(#${id}-tube-side)`}
          />
          <path
            d="M176 132H332A48 48 0 0 1 380 180V220A18 18 0 0 1 344 220V180A12 12 0 0 0 332 168H176A12 12 0 0 0 164 180V296A12 12 0 0 0 176 308H224A18 18 0 0 1 224 344H176A48 48 0 0 1 128 296V180A48 48 0 0 1 176 132Z"
            fill={`url(#${id}-signal)`}
            filter={`url(#${id}-tube-surface)`}
          />
          <g filter={`url(#${id}-pearl-glow)`}>
            <circle cx="362" cy="221.5" r="8.5" fill="#172C76" />
            <circle cx="224" cy="327.5" r="8.5" fill="#075572" />
            <circle cx="362" cy="220" r="8.5" fill={`url(#${id}-pearl)`} />
            <circle cx="224" cy="326" r="8.5" fill={`url(#${id}-pearl)`} />
            <circle cx="359.3" cy="217" r="2.1" fill="#FFFFFF" opacity=".95" />
            <circle cx="221.3" cy="323" r="2.1" fill="#FFFFFF" opacity=".95" />
          </g>
        </g>
        <g filter={`url(#${id}-pointer-shadow)`}>
          <path
            d="M244 230L370 306L320 320L350 372L320 390L288 336L260 368Z"
            transform="translate(2.5 6.5)"
            fill={`url(#${id}-pointer-side)`}
            stroke="#A5B8F2"
            strokeOpacity=".18"
            strokeWidth="1"
            strokeLinejoin="round"
          />
          <path
            d="M244 230L370 306L320 320L350 372L320 390L288 336L260 368Z"
            fill={`url(#${id}-pointer)`}
          />
          <path
            d="M244 230L370 306L320 320L350 372L336 380.4L303 314Z"
            fill={`url(#${id}-facet)`}
          />
          <path
            d="M244 230L303 314L336 380.4"
            stroke={`url(#${id}-pointer-edge)`}
            strokeWidth="1.7"
            strokeLinejoin="round"
          />
          <path
            d="M244 230L370 306L320 320L350 372L320 390L288 336L260 368Z"
            stroke={`url(#${id}-pointer-edge)`}
            strokeWidth="3"
            strokeLinejoin="round"
            clipPath={`url(#${id}-pointer-clip)`}
          />
        </g>
      </g>
    </svg>
  );
}
