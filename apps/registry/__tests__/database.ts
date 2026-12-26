import { PGlite } from "@electric-sql/pglite";
import { PGLiteSocketServer } from "@electric-sql/pglite-socket";
import { afterAll, beforeAll, beforeEach, inject, vi } from "vitest";
import { createDatabase, type Database } from "@/lib/database";

// One isolated database per test file, shared by its cases.
export let db: Database;
export let pg: PGlite;
export let url: string;
let server: PGLiteSocketServer;
let close: () => Promise<void>;
export const statements: string[] = [];
export const beforeStatement = vi.fn<(sql: string) => void>();
export function connectionError(message = "connection refused") {
	return Object.assign(new Error(message), {
		name: "SqlConnectionError",
		kind: "sql_connection",
	});
}

vi.mock("@/lib/prisma", () => ({
	get prisma() {
		return db;
	},
	ensurePrisma: () => db,
	executeWithRetry: <T>(operation: () => Promise<T>) => operation(),
}));

beforeAll(async () => {
	pg = await PGlite.create({
		pgliteWasmModule: inject("registryWasm"),
		loadDataDir: inject("registryTemplate"),
	});
	server = new PGLiteSocketServer({
		db: pg,
		host: "127.0.0.1",
		port: 0,
		maxConnections: 3,
	});
	await server.start();
	url = `postgresql://postgres@127.0.0.1:${server.getServerConn().split(":").pop()}/postgres?connection_limit=1`;
	const database = createDatabase(url, [
		{
			name: "test-statements",
			familyId: "sql",
			async beforeEncode(plan) {
				statements.push(plan.sql);
				beforeStatement(plan.sql);
			},
		},
	]);
	db = database.client;
	close = database.close;
}, 60000);

export async function clearDatabase() {
	await pg.exec(
		"TRUNCATE plugins, plugin_versions, applications, stacks, configs, registry_stats, sync_logs",
	);
	statements.length = 0;
}
beforeEach(async () => {
	beforeStatement.mockReset();
	await clearDatabase();
});
afterAll(async () => {
	await close?.();
	await server?.stop();
	await pg?.close();
});

export function plugin(name: string) {
	return { name, description: name, type: "tool" };
}
export function application(name: string) {
	return {
		name,
		description: name,
		category: "development",
		tags: [],
		desktopEnvironments: [],
	};
}
