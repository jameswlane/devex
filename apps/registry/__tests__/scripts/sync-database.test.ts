import { afterAll, beforeAll, describe, expect, it, vi } from "vitest";
import {
	application,
	beforeStatement,
	connectionError,
	db,
	pg,
	statements,
} from "@/__tests__/database";

import {
	runDatabaseSync,
	syncApplications,
	syncConfigs,
	syncStacks,
	updateRegistryStats,
} from "../../scripts/sync-database";

describe("sync-database", () => {
	beforeAll(() => {
		vi.spyOn(console, "log").mockImplementation(() => {});
		vi.spyOn(console, "error").mockImplementation(() => {});
	});
	afterAll(() => {
		vi.restoreAllMocks();
	});

	it("resolves when every record syncs", async () => {
		await expect(syncApplications(db)).resolves.toBeUndefined();
		await expect(syncConfigs(db)).resolves.toBeUndefined();
		await expect(syncStacks(db)).resolves.toBeUndefined();
		expect(
			await db.orm.public.Application.where({ name: "Docker" }).first(),
		).not.toBeNull();
	});

	it("rejects naming the records that failed, after trying the rest", async () => {
		await db.orm.public.Application.create(application("Agoragentic"));
		await pg.exec(`ALTER TABLE applications ADD CHECK (name <> 'Docker')`);
		try {
			await expect(syncApplications(db)).rejects.toThrow(
				/^1 of \d+ applications failed to sync: docker\.yaml$/,
			);
			expect(
				statements.filter((sql) => sql.includes("INSERT")).length,
			).toBeGreaterThan(1);
			expect(statements.some((sql) => sql.includes("DELETE"))).toBe(false);
			expect(
				await db.orm.public.Application.where({ name: "Agoragentic" }).first(),
			).not.toBeNull();
		} finally {
			await pg.exec(
				"ALTER TABLE applications DROP CONSTRAINT applications_name_check",
			);
		}
	});

	it("removes only retired applications by name", async () => {
		await db.orm.public.Application.createAll([
			application("Agoragentic"),
			application("api-only"),
		]);
		await expect(syncApplications(db)).resolves.toBeUndefined();
		expect(
			await db.orm.public.Application.where({ name: "Agoragentic" }).first(),
		).toBeNull();
		expect(
			await db.orm.public.Application.where({ name: "api-only" }).first(),
		).not.toBeNull();
		expect(statements.filter((sql) => sql.includes("DELETE"))).toHaveLength(1);
	});

	it("rejects when configs or stacks fail", async () => {
		beforeStatement.mockImplementation(() => {
			throw connectionError();
		});
		await expect(syncConfigs(db)).rejects.toThrow(/configs failed to sync/);
		await expect(syncStacks(db)).rejects.toThrow(
			"2 of 2 stacks failed to sync: web-development, devops",
		);
	});

	it("rejects when the registry stats update fails", async () => {
		beforeStatement.mockImplementation(() => {
			throw connectionError();
		});
		await expect(updateRegistryStats(db)).rejects.toThrow("connection refused");
	});

	it("still purges caches after a partial write when a later step fails", async () => {
		const order: string[] = [];
		const step1 = vi.fn(async () => {
			order.push("step1");
		});
		const step2 = vi.fn(async () => {
			order.push("step2");
			throw new Error("configs failed");
		});
		const purge = vi.fn(async () => {
			order.push("purge");
		});

		const failures = await runDatabaseSync([step1, step2], purge);

		expect(failures).toEqual(["configs failed"]);
		expect(purge).toHaveBeenCalledTimes(1);
		expect(order).toEqual(["step1", "step2", "purge"]);
	});
});
