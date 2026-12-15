import { createGetUrl } from 'fumadocs-core/source';

export const appName = 'TailConnect';
export const siteUrl = 'https://tailconnect.com';
export const docsRoute = '/docs';
const getImageUrl = createGetUrl('/og/docs');

export function getPageImageUrl(page: { slugs: string[]; locale?: string }) {
  const segments = [...page.slugs, 'image.png'];
  return { segments, url: getImageUrl(segments, page.locale) };
}
