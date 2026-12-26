import { readdir, readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { PGlite } from "@electric-sql/pglite";
import type { TestProject } from "vitest/node";

const MIGRATIONS = new URL("../prisma/migrations/app/", import.meta.url);

declare module "vitest" {
	interface ProvidedContext {
		registryTemplate: Blob;
		registryWasm: WebAssembly.Module;
	}
}

// Run the committed migrations once against an empty database. Each
// suite reopens its own snapshot instead of running initdb for every file.
export default async function setup(project: TestProject) {
	const { resolve } = createRequire(import.meta.url);
	const wasm = await WebAssembly.compile(
		await readFile(resolve("@electric-sql/pglite/pglite.wasm")),
	);
	project.provide("registryWasm", wasm);
	const pg = await PGlite.create({ pgliteWasmModule: wasm });
	try {
		// Folder names start with a timestamp, so they sort in apply order.
		const names = (await readdir(MIGRATIONS)).filter((name) =>
			/^\d/.test(name),
		);
		for (const name of names.sort()) {
			const ops: { execute: { sql: string; params?: unknown[] }[] }[] =
				JSON.parse(
					await readFile(new URL(`${name}/ops.json`, MIGRATIONS), "utf8"),
				);
			for (const step of ops.flatMap((op) => op.execute))
				await pg.query(step.sql, step.params ?? []);
		}

		project.provide("registryTemplate", await pg.dumpDataDir("none"));
	} finally {
		await pg.close();
	}
}
