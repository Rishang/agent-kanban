// Every doc page is an .mdx file in src/pages with this front matter.
// `column` puts it on the home board, `order` sorts it inside the column and the sidebar.
export interface DocMeta {
  title: string;
  description: string;
  column: ColumnId;
  order: number;
  icon: string;
  tag: string;
}

export interface Doc extends DocMeta { href: string }

export type ColumnId = 'start' | 'agents' | 'storage' | 'internals';

export const columns: { id: ColumnId; title: string; color: string }[] = [
  { id: 'start', title: 'Start here', color: 'var(--ht)' },
  { id: 'agents', title: 'Agent workflow', color: 'var(--hs)' },
  { id: 'storage', title: 'Storage providers', color: 'var(--hb)' },
  { id: 'internals', title: 'Under the hood', color: 'var(--hk)' },
];

type Heading = { depth: number; slug: string; text: string };
export type DocModule = { frontmatter: DocMeta; default: any; getHeadings: () => Heading[] };
const modules = import.meta.glob<DocModule>('./content/*.mdx', { eager: true });

// slug (file name without .mdx) → module, for the [slug] route and the search index
export const pages = Object.fromEntries(Object.entries(modules).map(([file, mod]) => [file.slice('./content/'.length, -'.mdx'.length), mod]));

export const docs: (Doc & { slug: string })[] = Object.entries(pages)
  .map(([slug, mod]) => ({ ...mod.frontmatter, slug, href: `${import.meta.env.BASE_URL.replace(/\/$/, '')}/${slug}/` }))
  .sort((a, b) => columns.findIndex((c) => c.id === a.column) - columns.findIndex((c) => c.id === b.column) || a.order - b.order);

export const byColumn = (id: ColumnId) => docs.filter((d) => d.column === id);

export const url = (path = '') => `${import.meta.env.BASE_URL.replace(/\/$/, '')}/${path}`;

export const repo = 'https://github.com/Rishang/agent-kanban';
