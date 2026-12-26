import { Pool } from "pg";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";
import {
	createDatabasePool,
	resolveDatabaseUrl,
} from "../../lib/prisma-connection";

vi.mock("pg", { spy: true });

const URL_VARS = [
	"DATABASE_URL_POOLED",
	"PRISMA_DATABASE_URL",
	"DATABASE_URL",
] as const;
const original = Object.fromEntries(URL_VARS.map((k) => [k, process.env[k]]));
beforeEach(() => {
	for (const key of URL_VARS) delete process.env[key];
	vi.mocked(Pool).mockClear();
});
afterAll(() => {
	for (const key of URL_VARS) {
		if (original[key] === undefined) delete process.env[key];
		else process.env[key] = original[key];
	}
});

describe("resolveDatabaseUrl", () => {
	const pooled =
		"postgres://u:p@pooled.db.prisma.io:5432/postgres?sslmode=require";
	const direct = "postgres://u:p@db.prisma.io:5432/postgres?sslmode=require";
	const accelerate = "prisma+postgres://accelerate.prisma-data.net/?api_key=x";

	it("prefers the pooled URL Vercel sets", () => {
		expect(
			resolveDatabaseUrl({
				DATABASE_URL_POOLED: pooled,
				PRISMA_DATABASE_URL: direct,
				DATABASE_URL: direct,
			}),
		).toBe(pooled);
	});

	it.each(["prisma://accelerate.example/?api_key=test", accelerate])(
		"skips the Accelerate URL %s and falls back to DATABASE_URL",
		(url) => {
			expect(
				resolveDatabaseUrl({ PRISMA_DATABASE_URL: url, DATABASE_URL: direct }),
			).toBe(direct);
		},
	);

	it("returns undefined when only an Accelerate URL is set", () => {
		expect(resolveDatabaseUrl({ PRISMA_DATABASE_URL: accelerate })).toBe(
			undefined,
		);
	});
});

describe("PostgreSQL pool options", () => {
	it("never hands an Accelerate URL to Prisma", () => {
		process.env.PRISMA_DATABASE_URL =
			"prisma+postgres://accelerate.example/?api_key=test";
		process.env.DATABASE_URL = "postgresql://localhost/registry";
		const options = createDatabasePool();
		expect(options).not.toHaveProperty("accelerateUrl");
		expect(Pool).toHaveBeenCalledWith(
			expect.objectContaining({
				connectionString: "postgresql://localhost/registry",
			}),
		);
	});

	it.each([
		"DATABASE_URL_POOLED",
		"PRISMA_DATABASE_URL",
		"DATABASE_URL",
	] as const)(
		"refuses to fall back to PG* defaults when only %s holds an Accelerate URL",
		(key) => {
			process.env[key] = "prisma+postgres://accelerate.example/?api_key=test";
			expect(() => createDatabasePool()).toThrow(/Accelerate URLs/);
			expect(Pool).not.toHaveBeenCalled();
		},
	);

	it("drops statement_timeout for pooled hosts, which reject it at startup", () => {
		const url =
			"postgres://u:p@pooled.db.prisma.io:5432/postgres?sslmode=require&statement_timeout=10000";
		createDatabasePool(url);
		expect(Pool).toHaveBeenCalledWith(
			expect.objectContaining({
				connectionString:
					"postgres://u:p@pooled.db.prisma.io:5432/postgres?sslmode=require",
				statement_timeout: undefined,
			}),
		);
	});

	it.each([
		[
			"an upper-case pooled host",
			"postgres://u:p@POOLED.DB.PRISMA.IO/postgres",
		],
		["the DATABASE_URL_POOLED host", "postgres://u:p@pgb.internal/postgres"],
	])("treats %s as pooled", (_name, url) => {
		process.env.DATABASE_URL_POOLED = "postgres://u:p@pgb.internal/postgres";
		createDatabasePool(url);
		expect(Pool).toHaveBeenCalledWith(
			expect.objectContaining({ statement_timeout: undefined }),
		);
	});

	it("keeps pool and schema settings when using PostgreSQL", () => {
		const url =
			"postgresql://localhost/registry?connection_limit=12&pool_timeout=7&statement_timeout=1500&schema=custom";
		const options = createDatabasePool(url);
		expect(options.options.connectionString).toBe(url);
		expect(Pool).toHaveBeenCalledWith({
			connectionString: url,
			max: 12,
			connectionTimeoutMillis: 7000,
			idleTimeoutMillis: 10000,
			statement_timeout: 1500,
		});
	});

	it("can construct a lazy pool without secrets for contract emission and builds", () => {
		expect(createDatabasePool().totalCount).toBe(0);
		expect(Pool).toHaveBeenCalledWith({
			connectionString: undefined,
			max: 5,
			connectionTimeoutMillis: 5000,
			idleTimeoutMillis: 10000,
			statement_timeout: 10000,
		});
	});
});
