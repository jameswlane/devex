import { loader } from "fumadocs-core/source";
import { defineDocs } from "fumadocs-mdx/macro";

// Compiled by the fumadocs-mdx bundler plugin (see next.config.mjs).
// `async: false` keeps `page.data.body` and `page.data.toc` available
// without awaiting `page.data.load()`.
const docs = defineDocs({
	dir: "content/docs",
	docs: { async: false },
});

// See https://fumadocs.dev/docs/headless/source-api for more info
export const source = loader({
	// it assigns a URL to your pages
	baseUrl: "/",
	source: docs.toFumadocsSource(),
});
