import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { PGlite } from "@electric-sql/pglite";
import type { TestProject } from "vitest/node";
import baseline from "../prisma/migrations/app/20261226T1955_baseline/ops.json";

declare module "vitest" {
	interface ProvidedContext {
		registryTemplate: Blob;
		registryWasm: WebAssembly.Module;
	}
}

// Run the baseline's generated SQL once against an empty database. Each
// suite reopens its own snapshot instead of running initdb for every file.
export default async function setup(project: TestProject) {
	const { resolve } = createRequire(import.meta.url);
	const wasm = await WebAssembly.compile(
		await readFile(resolve("@electric-sql/pglite/pglite.wasm")),
	);
	project.provide("registryWasm", wasm);
	const pg = await PGlite.create({ pgliteWasmModule: wasm });
	try {
		for (const op of baseline) {
			for (const step of op.execute)
				await pg.query(step.sql, "params" in step ? step.params : []);
		}

		project.provide("registryTemplate", await pg.dumpDataDir("none"));
	} finally {
		await pg.close();
	}
}
