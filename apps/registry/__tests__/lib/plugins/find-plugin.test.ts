import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { db, statements } from "@/__tests__/database";

vi.mock("@/lib/error-handler", () => ({
	safeDatabase: (operation: () => Promise<unknown>) => operation(),
}));

import { logger } from "@/lib/logger";
import { findPluginByNameOrShortName } from "@/lib/plugins/find-plugin";
import { redis } from "@/lib/redis";

const plugin = (fields: {
	id?: string;
	name?: string;
	shortName?: string;
	latestVersion?: string | null;
	createdAt?: Date;
	updatedAt?: Date;
	lastSynced?: Date;
	lastDownload?: Date | null;
}) =>
	db.orm.public.Plugin.create({
		id: "p",
		name: "package-manager-apt",
		description: "apt",
		type: "package-manager",
		latestVersion: "0.0.2",
		...fields,
	});
describe("findPluginByNameOrShortName", () => {
	beforeEach(async () => {
		vi.clearAllMocks();
		await redis.disconnect();
		statements.length = 0;
	});

	afterEach(() => {
		vi.restoreAllMocks();
	});

	it("returns the exact name match", async () => {
		const real = await plugin({});
		statements.length = 0;
		await expect(
			findPluginByNameOrShortName("package-manager-apt"),
		).resolves.toEqual(real);
		expect(statements).toHaveLength(1);
		expect(statements[0]).toMatch(/WHERE .*"name".* OR .*"shortName"/i);
	});

	it("keeps the exact name match when two other plugins share it as a short name", async () => {
		await plugin({
			id: "a",
			name: "a",
			shortName: "package-manager-apt",
		});
		await plugin({
			id: "b",
			name: "b",
			shortName: "package-manager-apt",
		});
		const real = await plugin({ latestVersion: "1.2.0" });
		statements.length = 0;
		await expect(
			findPluginByNameOrShortName("package-manager-apt"),
		).resolves.toEqual(real);
	});

	it("falls back to the short name", async () => {
		const real = await plugin({ shortName: "apt" });
		statements.length = 0;
		await expect(findPluginByNameOrShortName("apt")).resolves.toEqual(real);
	});

	it("skips a legacy row that never recorded a release when a real plugin has that short name", async () => {
		await plugin({ id: "legacy", name: "apt", latestVersion: null });
		const real = await plugin({ shortName: "apt" });
		statements.length = 0;
		await expect(findPluginByNameOrShortName("apt")).resolves.toEqual(real);
	});

	it("keeps an unreleased plugin when no other plugin uses its name as a short name", async () => {
		const unreleased = await plugin({
			name: "new-plugin",
			latestVersion: null,
		});
		statements.length = 0;
		await expect(findPluginByNameOrShortName("new-plugin")).resolves.toEqual(
			unreleased,
		);
	});

	it("returns null for an unknown plugin", async () => {
		await expect(findPluginByNameOrShortName("nope")).resolves.toBeNull();
	});

	it("serves a second lookup from cache without calling Prisma", async () => {
		const setSpy = vi.spyOn(redis, "set");
		const real = await plugin({ shortName: "apt" });
		statements.length = 0;

		const first = await findPluginByNameOrShortName("apt");
		const second = await findPluginByNameOrShortName("apt");

		expect(first).toEqual(real);
		expect(second).toEqual(real);
		expect(statements).toHaveLength(1);
		expect(setSpy).toHaveBeenCalledWith(
			"query:plugins:lookup:apt",
			expect.any(String),
			300,
		);
	});

	it("caches a null result with a 60s TTL and avoids hitting Prisma again", async () => {
		const setSpy = vi.spyOn(redis, "set");
		statements.length = 0;

		await expect(findPluginByNameOrShortName("missing")).resolves.toBeNull();
		await expect(findPluginByNameOrShortName("missing")).resolves.toBeNull();

		expect(statements).toHaveLength(1);
		expect(setSpy).toHaveBeenCalledWith(
			"query:plugins:lookup:missing",
			expect.any(String),
			60,
		);
	});

	it("revives Date fields as Date objects on a cache hit", async () => {
		const createdAt = new Date("2026-01-01T00:00:00.000Z");
		const updatedAt = new Date("2026-06-15T12:30:00.000Z");
		const lastSynced = new Date("2026-10-20T08:00:00.000Z");
		const lastDownload = new Date("2026-10-27T18:45:00.000Z");
		await plugin({
			createdAt,
			updatedAt,
			lastSynced,
			lastDownload,
		});
		statements.length = 0;

		await findPluginByNameOrShortName("package-manager-apt");
		const cached = await findPluginByNameOrShortName("package-manager-apt");

		expect(statements).toHaveLength(1);
		expect(cached).not.toBeNull();
		expect(cached?.createdAt).toBeInstanceOf(Date);
		expect(cached?.updatedAt).toBeInstanceOf(Date);
		expect(cached?.lastSynced).toBeInstanceOf(Date);
		expect(cached?.lastDownload).toBeInstanceOf(Date);
		expect(cached?.createdAt.toISOString()).toBe(createdAt.toISOString());
		expect(cached?.updatedAt.toISOString()).toBe(updatedAt.toISOString());
		expect(cached?.lastSynced.toISOString()).toBe(lastSynced.toISOString());
		expect(cached?.lastDownload?.toISOString()).toBe(
			lastDownload.toISOString(),
		);
	});

	it("preserves null lastDownload on a cache hit", async () => {
		const now = new Date("2026-10-27T00:00:00.000Z");
		await plugin({
			createdAt: now,
			updatedAt: now,
			lastSynced: now,
			lastDownload: null,
		});
		statements.length = 0;

		await findPluginByNameOrShortName("package-manager-apt");
		const cached = await findPluginByNameOrShortName("package-manager-apt");

		expect(statements).toHaveLength(1);
		expect(cached?.lastDownload).toBeNull();
		expect(cached?.createdAt).toBeInstanceOf(Date);
	});

	it("falls back to the database and logs a warning when Redis get fails", async () => {
		const warnSpy = vi.spyOn(logger, "warn").mockImplementation(() => {});
		vi.spyOn(redis, "get").mockRejectedValueOnce(new Error("redis down"));
		const real = await plugin({});
		statements.length = 0;

		await expect(
			findPluginByNameOrShortName("package-manager-apt"),
		).resolves.toEqual(real);
		expect(statements).toHaveLength(1);
		expect(warnSpy).toHaveBeenCalled();
	});

	it("falls back to the database and logs a warning on malformed cached JSON", async () => {
		const warnSpy = vi.spyOn(logger, "warn").mockImplementation(() => {});
		await redis.set("query:plugins:lookup:package-manager-apt", "{not-json");
		const real = await plugin({});
		statements.length = 0;

		await expect(
			findPluginByNameOrShortName("package-manager-apt"),
		).resolves.toEqual(real);
		expect(statements).toHaveLength(1);
		expect(warnSpy).toHaveBeenCalled();
	});

	it("still returns the plugin and logs a warning when Redis set fails", async () => {
		const warnSpy = vi.spyOn(logger, "warn").mockImplementation(() => {});
		vi.spyOn(redis, "set").mockRejectedValueOnce(new Error("redis write fail"));
		const real = await plugin({});
		statements.length = 0;

		await expect(
			findPluginByNameOrShortName("package-manager-apt"),
		).resolves.toEqual(real);
		expect(warnSpy).toHaveBeenCalled();
	});
});
