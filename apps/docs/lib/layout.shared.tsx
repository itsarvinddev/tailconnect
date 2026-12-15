import type { BaseLayoutProps } from 'fumadocs-ui/layouts/shared';
import { ExternalLink, FileText } from 'lucide-react';
import { Mark } from '@/components/mark';
import { appName, docsRoute, siteUrl } from './shared';

export function baseOptions(): BaseLayoutProps {
  return {
    nav: {
      url: docsRoute,
      title: (
        <span className="docs-brand">
          <Mark />
          {appName}
          <span>Docs</span>
        </span>
      ),
    },
    links: [
      { text: 'Product website', url: siteUrl, icon: <ExternalLink />, external: true },
      { text: 'LLM index', url: '/llms.txt', icon: <FileText />, external: true },
    ],
  };
}
