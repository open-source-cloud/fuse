# Docs site

Source of [docs.uranus.com.br](https://docs.uranus.com.br), built with
[Astro Starlight](https://starlight.astro.build) and served as static files by a Cloudflare Worker.

## Where the content lives

- `src/content/docs/` holds the pages written for the site (intro, quickstart, concepts, guides).
- Markdown that lives next to the code stays where it is and is copied in at build time by
  `scripts/sync-repo-docs.mjs`: `docs/API.md`, `docs/DEPLOYMENT.md`, `docs/ROADMAP.md`,
  `docs/CONTRIBUTE.md`, `deploy/laravel-cloud/README.md` and every ADR in `docs/adr/`.
  Edit those files in place; the copies are git-ignored.

## For agents

The build also writes:

- `/llms.txt`, `/llms-full.txt` and `/llms-small.txt` (via `starlight-llms-txt`)
- a Markdown copy of every page at its path plus `.md`, for example `/fuse/quickstart.md`

## Commands

Run from this folder (Node 22+):

```bash
npm install
npm run dev      # local site on http://localhost:4321
npm run build    # sync repo docs, then build to dist/
npm run preview  # serve dist/ through Wrangler, like production
```

## Deploy

Cloudflare Workers Builds, connected to this repository:

- Root directory: `website`
- Build command: `npm run build`
- Deploy command: `npx wrangler deploy`

`wrangler.jsonc` binds the Worker to the custom domain `docs.uranus.com.br`, which needs the
`uranus.com.br` zone in the same Cloudflare account. Pull requests get preview URLs from Workers Builds.
