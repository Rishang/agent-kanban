# agent-kanban docs (`pages` branch)

Source of the documentation site at <https://rishang.github.io/agent-kanban/>. The app itself lives on `main`.

- `docs/`: an [Astro](https://astro.build) site; each page is an `.mdx` file in `docs/src/content/`.
- `.github/workflows/pages.yml`: builds `docs/` and deploys it to GitHub Pages on every push to this branch.

```sh
cd docs && npm ci && npm run dev    # http://localhost:4321/agent-kanban/
```

One-time setup: repository **Settings → Pages → Source: GitHub Actions**.
How to add or edit a page: see the Development page of the site, or `docs/src/content/development.mdx`.
