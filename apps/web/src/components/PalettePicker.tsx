import { Check } from 'lucide-react';
import { useId } from 'react';
import { useHostI18n } from '../lib/i18n';
import { PALETTE_SWATCHES, PALETTES, type Palette, useTheme } from '../lib/theme';

const names: Record<Palette, string> = {
  'sea-glass': 'Sea Glass',
  dusk: 'Dusk',
  'paper-crane': 'Paper Crane',
  ribbon: 'Ribbon',
};

export function PalettePicker() {
  const { t } = useHostI18n();
  const { palette, resolved, setPalette } = useTheme();
  const name = useId();
  return (
    <fieldset
      aria-label={t('settings.colour')}
      className="grid min-w-0 grid-cols-2 gap-3 @lg:grid-cols-4 @lg:gap-4"
    >
      {PALETTES.map((id) => {
        const { ground, accent } = PALETTE_SWATCHES[id][resolved];
        return (
          <label key={id} className="group relative min-w-0 cursor-pointer text-center">
            <input
              type="radio"
              name={name}
              value={id}
              checked={id === palette}
              onChange={() => setPalette(id)}
              className="peer sr-only"
            />
            <span
              style={{ backgroundColor: ground, color: accent }}
              className="relative flex h-20 items-center justify-center rounded-media ring-1 ring-line-strong transition-transform duration-150 ease-out peer-checked:ring-2 peer-checked:ring-accent peer-checked:ring-offset-2 peer-checked:ring-offset-surface peer-focus-visible:outline-2 peer-focus-visible:outline-offset-[6px] peer-focus-visible:outline-accent group-hover:-translate-y-0.5 motion-reduce:transform-none motion-reduce:transition-none @lg:h-24"
            >
              <span className="size-10 rounded-full bg-current @lg:size-12" />
              {id === palette && (
                <Check
                  size={20}
                  aria-hidden
                  strokeWidth={2}
                  style={{ color: ground }}
                  className="absolute"
                />
              )}
            </span>
            <span className="mt-2.5 block text-sm font-medium text-ink-2 peer-checked:font-semibold peer-checked:text-ink">
              {names[id]}
            </span>
          </label>
        );
      })}
    </fieldset>
  );
}
