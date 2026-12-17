// Copies Markdown that lives next to the code (docs/, deploy/) into the site,
// so each page has one source of truth and contributors keep editing it in place.
import { mkdir, readdir, readFile, rm, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const siteRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const repoRoot = path.resolve(siteRoot, '..');
const contentRoot = path.join(siteRoot, 'src/content/docs');
const githubBlob = 'https://github.com/open-source-cloud/fuse/blob/main/';
const githubEdit = 'https://github.com/open-source-cloud/fuse/edit/main/';

const adrFiles = (await readdir(path.join(repoRoot, 'docs/adr')))
	.filter((name) => /^\d{4}-.+\.md$/.test(name))
	.sort();

// repo path -> site slug (without leading or trailing slash)
const pages = new Map([
	['docs/API.md', 'fuse/reference/api'],
	['docs/DEPLOYMENT.md', 'fuse/deploy/kubernetes'],
	['deploy/laravel-cloud/README.md', 'fuse/deploy/laravel-cloud'],
	['docs/ROADMAP.md', 'fuse/roadmap'],
	['docs/CONTRIBUTE.md', 'fuse/contributing'],
	['docs/adr/README.md', 'fuse/architecture'],
	...adrFiles.map((name) => [`docs/adr/${name}`, `fuse/architecture/${name.replace(/\.md$/, '')}`]),
]);

function rewriteLink(target, sourcePath) {
	if (/^([a-z]+:|#|\/)/i.test(target)) return target;
	const [file, anchor] = target.split('#');
	const resolved = path.posix.normalize(path.posix.join(path.posix.dirname(sourcePath), file));
	const hash = anchor ? `#${anchor}` : '';
	const slug = pages.get(resolved) ?? pages.get(path.posix.join(resolved, 'README.md'));
	if (slug) return `/${slug}/${hash}`;
	return `${githubBlob}${resolved.replace(/\/$/, '')}${hash}`;
}

function toPage(markdown, sourcePath, order) {
	const lines = markdown.replace(/\r\n/g, '\n').split('\n');
	const h1 = lines.findIndex((line) => line.startsWith('# '));
	const title = h1 >= 0 ? lines[h1].slice(2).trim() : path.basename(sourcePath, '.md');
	if (h1 >= 0) lines.splice(h1, 1);

	const body = lines
		.join('\n')
		// Starlight renders the title as the only h1; later h1s become h2s.
		.replace(/^# /gm, '## ')
		.replace(/(!?\[[^\]]*\]\()([^)\s]+)(\))/g, (_, open, target, close) => open + rewriteLink(target, sourcePath) + close)
		.trim();

	const frontmatter = [
		'---',
		`title: ${JSON.stringify(title)}`,
		`editUrl: ${githubEdit}${sourcePath}`,
		...(order === undefined ? [] : ['sidebar:', `  order: ${order}`]),
		'---',
	];
	return `${frontmatter.join('\n')}\n\n<!-- Generated from ${sourcePath}. Edit that file, not this one. -->\n\n${body}\n`;
}

await rm(path.join(contentRoot, 'fuse/architecture'), { recursive: true, force: true });

for (const [sourcePath, slug] of pages) {
	const markdown = await readFile(path.join(repoRoot, sourcePath), 'utf8');
	const isAdrIndex = sourcePath === 'docs/adr/README.md';
	const out = path.join(contentRoot, isAdrIndex ? `${slug}/index.md` : `${slug}.md`);
	await mkdir(path.dirname(out), { recursive: true });
	await writeFile(out, toPage(markdown, sourcePath, isAdrIndex ? 0 : undefined));
}

console.log(`synced ${pages.size} pages from the repository`);
