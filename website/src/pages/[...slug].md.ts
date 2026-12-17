import type { APIRoute, GetStaticPaths } from 'astro';
import { getCollection, type CollectionEntry } from 'astro:content';

// Every page is also served as plain Markdown at its path plus `.md`,
// so agents can read the source without parsing HTML.
export const getStaticPaths: GetStaticPaths = async () => {
	const entries = await getCollection('docs');
	return entries.map((entry) => ({ params: { slug: entry.id }, props: { entry } }));
};

export const GET: APIRoute<{ entry: CollectionEntry<'docs'> }> = ({ props }) => {
	const { title, description } = props.entry.data;
	const parts = [`# ${title}`];
	if (description) parts.push(`> ${description}`);
	parts.push((props.entry.body ?? '').trim());
	return new Response(parts.join('\n\n') + '\n', {
		headers: { 'Content-Type': 'text/markdown; charset=utf-8' },
	});
};
