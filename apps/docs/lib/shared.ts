import { createGetUrl } from 'fumadocs-core/source';

export const appName = 'TailConnect';
export const siteUrl = 'https://tailconnect.com';
export const docsRoute = '/docs';
export const docsLicense = {
  attribution: 'Text and diagrams © TailConnect contributors',
  name: 'CC BY 4.0',
  url: 'https://creativecommons.org/licenses/by/4.0/',
};
export const markdownLicense = `${docsLicense.attribution} · [${docsLicense.name}](${docsLicense.url})`;
const getImageUrl = createGetUrl('/og/docs');

export function getPageImageUrl(page: { slugs: string[]; locale?: string }) {
  const segments = [...page.slugs, 'image.png'];
  return { segments, url: getImageUrl(segments, page.locale) };
}
