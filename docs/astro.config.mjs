import { defineConfig } from 'astro/config';
import mdx from '@astrojs/mdx';

// Served at https://rishang.github.io/agent-kanban/. Override for a fork or custom domain.
const site = process.env.DOCS_SITE ?? 'https://rishang.github.io';
const base = process.env.DOCS_BASE ?? '/agent-kanban';

export default defineConfig({
  site,
  base,
  trailingSlash: 'always',
  integrations: [mdx()],
  markdown: {
    syntaxHighlight: { type: 'shiki', excludeLangs: ['mermaid'] },
    shikiConfig: { themes: { light: 'one-light', dark: 'one-dark-pro' }, defaultColor: false },
  },
});
