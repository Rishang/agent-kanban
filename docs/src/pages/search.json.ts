// Build-time search index: one entry per doc page with its headings and plain text.
import { docs, pages } from '../docs';

const raw = import.meta.glob<string>('../content/*.mdx', { eager: true, query: '?raw', import: 'default' });

const plain = (mdx: string) => mdx
  .replace(/^---[\s\S]*?---/, '')
  .replace(/^import .*$/gm, '')
  .replace(/^```.*$/gm, '')  // keep code text: commands and env vars are what people search for
  .replace(/<[^>]+>|[#*`>|[\]()]/g, ' ')
  .replace(/\s+/g, ' ')
  .trim();

export function GET() {
  const index = docs.map((d) => ({
    title: d.title,
    description: d.description,
    href: d.href,
    headings: pages[d.slug].getHeadings().filter((h) => h.depth <= 3).map(({ slug, text }) => ({ slug, text })),
    text: plain(raw[`../content/${d.slug}.mdx`] ?? ''),
  }));
  return new Response(JSON.stringify(index), { headers: { 'Content-Type': 'application/json' } });
}
