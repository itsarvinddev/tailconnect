import { Check } from 'lucide-react';
import { useId } from 'react';
import { useHostI18n } from '../lib/i18n';
import { PALETTES, type Palette, useTheme } from '../lib/theme';
import { TailAssistLogo } from './BrandLogo';

const names: Record<Palette, string> = {
  'pointer-t': 'Pointer T',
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
      className="grid min-w-0 gap-3 @xl:grid-cols-5 @2xl:gap-4"
    >
      {PALETTES.map((id) => (
        <label
          key={id}
          className="group relative flex min-w-0 cursor-pointer items-center gap-4 @xl:flex-col @xl:gap-2.5"
        >
          <input
            type="radio"
            name={name}
            value={id}
            checked={id === palette}
            onChange={() => setPalette(id)}
            className="peer sr-only"
          />
          <span className="block w-24 shrink-0 rounded-xl ring-1 ring-line-strong transition-transform duration-150 ease-out peer-checked:ring-2 peer-checked:ring-accent peer-checked:ring-offset-2 peer-checked:ring-offset-surface peer-focus-visible:outline-2 peer-focus-visible:outline-offset-[6px] peer-focus-visible:outline-accent group-hover:-translate-y-0.5 motion-reduce:transform-none motion-reduce:transition-none @xl:w-full">
            {/* Each miniature inherits the real theme variables for the current mode. */}
            <span
              aria-hidden
              data-palette={id}
              data-theme={resolved}
              className="flex h-14 overflow-hidden rounded-[inherit] bg-canvas @xl:h-20 @2xl:h-24"
            >
              <span className="flex w-1/4 flex-col items-center gap-1.5 border-r border-line bg-rail pt-[7%]">
                <TailAssistLogo size={17} className="shrink-0 @2xl:size-6" />
                <span className="h-1 w-3/5 rounded-full bg-accent" />
                <span className="h-1 w-3/5 rounded-full bg-line-strong" />
              </span>
              <span className="flex flex-1 flex-col justify-center gap-1.5 p-[7%]">
                <span className="h-1 w-3/5 rounded-full bg-ink" />
                <span className="flex h-1/2 items-center justify-between rounded-md border border-line bg-surface px-[8%]">
                  <span className="h-1 w-1/3 rounded-full bg-ink-3" />
                  <span className="h-2 w-2/5 rounded-full bg-accent @xl:h-2.5" />
                </span>
              </span>
            </span>
          </span>
          <span className="flex items-center gap-1 text-sm font-medium text-ink-2 peer-checked:font-semibold peer-checked:text-ink">
            {id === palette && (
              <Check
                size={14}
                aria-hidden
                strokeWidth={2.5}
                className="shrink-0 text-accent-text"
              />
            )}
            {names[id]}
          </span>
        </label>
      ))}
    </fieldset>
  );
}
