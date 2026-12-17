// @ts-check
import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';
import starlightLlmsTxt from 'starlight-llms-txt';

export default defineConfig({
	site: 'https://docs.uranus.com.br',
	trailingSlash: 'ignore',
	integrations: [
		starlight({
			title: 'Uranus Docs',
			description:
				'Documentation for Fuse, the open-source workflow engine by Uranus Technologies. Written for people and for AI agents.',
			logo: {
				light: '../docs/images/brand/fuse-logo-light.svg',
				dark: '../docs/images/brand/fuse-logo-dark.svg',
				replacesTitle: true,
			},
			favicon: '/favicon.svg',
			social: [
				{ icon: 'github', label: 'GitHub', href: 'https://github.com/open-source-cloud/fuse' },
			],
			editLink: {
				baseUrl: 'https://github.com/open-source-cloud/fuse/edit/main/website/',
			},
			lastUpdated: true,
			head: [
				{
					tag: 'link',
					attrs: { rel: 'alternate', type: 'text/plain', title: 'llms.txt', href: '/llms.txt' },
				},
			],
			sidebar: [
				{
					label: 'Fuse',
					items: [
						{ label: 'What is Fuse', slug: 'fuse' },
						{ label: 'Quickstart', slug: 'fuse/quickstart' },
						{ label: 'How it works', slug: 'fuse/concepts' },
						{ label: 'For AI agents', slug: 'fuse/agents' },
					],
				},
				{
					label: 'Deploy',
					items: [
						{ label: 'Docker', slug: 'fuse/deploy/docker' },
						{ label: 'Kubernetes', slug: 'fuse/deploy/kubernetes' },
						{ label: 'Laravel Cloud', slug: 'fuse/deploy/laravel-cloud' },
					],
				},
				{
					label: 'Reference',
					items: [{ label: 'HTTP API', slug: 'fuse/reference/api' }],
				},
				{
					label: 'Architecture decisions',
					collapsed: true,
					items: [{ autogenerate: { directory: 'fuse/architecture' } }],
				},
				{
					label: 'Project',
					items: [
						{ label: 'Roadmap', slug: 'fuse/roadmap' },
						{ label: 'Contributing', slug: 'fuse/contributing' },
					],
				},
			],
			plugins: [
				starlightLlmsTxt({
					projectName: 'Fuse',
					description:
						'Fuse is an open-source workflow engine written in Go and built on the ergo actor model. You describe a workflow as a JSON graph of nodes and edges, send it to the engine over HTTP, and the engine runs each step as an isolated actor with retries, timeouts and durable state.',
					details: [
						'Every page on this site is also available as plain Markdown: add `.md` to the page path (for example `/fuse/quickstart.md`).',
						'The engine is driven through its HTTP API (default port 9090). Start with the Quickstart, then the HTTP API reference.',
						'Source code: https://github.com/open-source-cloud/fuse (Apache-2.0).',
						[
							'Key pages:',
							'- [What is Fuse](https://docs.uranus.com.br/fuse.md)',
							'- [Quickstart](https://docs.uranus.com.br/fuse/quickstart.md)',
							'- [How it works](https://docs.uranus.com.br/fuse/concepts.md)',
							'- [HTTP API](https://docs.uranus.com.br/fuse/reference/api.md)',
							'- [For AI agents](https://docs.uranus.com.br/fuse/agents.md)',
							'- [Architecture decisions](https://docs.uranus.com.br/fuse/architecture.md)',
						].join('\n'),
					].join('\n\n'),
					promote: ['fuse', 'fuse/quickstart', 'fuse/concepts', 'fuse/reference/**'],
					demote: ['fuse/architecture/**', 'fuse/contributing'],
					exclude: ['index'],
				}),
			],
		}),
	],
});
