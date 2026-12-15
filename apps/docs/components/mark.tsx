import mark from '../../web/src/components/pointer-t.json';

export function Mark({ size = 29 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 100 100" aria-hidden="true">
      <path d={mark.tile} fill="#154ff4" />
      <g transform={`translate(7 7) scale(0.86) rotate(${mark.angle} 46 45)`}>
        <path d={mark.compactLetter} fill="white" />
        <path d={mark.pointer} fill="#77ffe1" />
      </g>
    </svg>
  );
}
