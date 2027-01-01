/* eslint-disable security/detect-non-literal-fs-filename -- for Codacy: the tests open paths they build themselves */
import { readdir, readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { PGlite } from "@electric-sql/pglite";
import type { TestProject } from "vitest/node";
import contract from "../prisma/contract/contract.json";

const MIGRATIONS = new URL("../prisma/migrations/app/", import.meta.url);

async function readJson<T>(path: string): Promise<T> {
	return JSON.parse(await readFile(new URL(path, MIGRATIONS), "utf8"));
}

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
		// Follow each migration from the contract it starts at, the way
		// `prisma db migrate` does, until the database matches the contract.
		const names = (await readdir(MIGRATIONS)).filter((name) =>
			/^\d/.test(name),
		);
		const pending = await Promise.all(
			names.map(async (name) => ({
				...(await readJson<{ from: string | null; to: string }>(
					`${name}/migration.json`,
				)),
				name,
			})),
		);
		let current: string | null = null;
		while (current !== contract.storage.storageHash) {
			const index = pending.findIndex(({ from }) => from === current);
			if (index < 0)
				throw new Error(
					"No migration reaches the Prisma contract. Run pnpm db:plan and commit the result.",
				);
			const [migration] = pending.splice(index, 1);
			const ops = await readJson<
				{ execute: { sql: string; params?: unknown[] }[] }[]
			>(`${migration.name}/ops.json`);
			for (const step of ops.flatMap((op) => op.execute))
				await pg.query(step.sql, step.params ?? []);
			current = migration.to;
		}

		project.provide("registryTemplate", await pg.dumpDataDir("none"));
	} finally {
		await pg.close();
	}
}
