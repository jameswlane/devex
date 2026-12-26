import { describe, expect, it, vi } from "vitest";
import {
	beforeStatement,
	connectionError,
	db,
	statements,
} from "@/__tests__/database";
import { invalidateOnDataChange } from "@/lib/cache-invalidation";
import { recordPluginRelease } from "@/lib/releases/record";
import { payload } from "./fixture";

vi.mock("@/lib/cache-invalidation", () => ({
	invalidateOnDataChange: vi.fn<typeof invalidateOnDataChange>(),
}));
const plugin = {
	id: "plugin-id",
	name: payload.plugin,
	description: "old description",
	type: "package-manager",
	version: "1.0.0",
	latestVersion: "1.0.0",
};
const current = () =>
	db.orm.public.Plugin.where({ name: payload.plugin }).firstOrThrow();
const release = () =>
	db.orm.public.PluginVersion.where({
		version: payload.version,
	}).firstOrThrow();

describe("recordPluginRelease", () => {
	it("creates a missing plugin from metadata and records its first stable version", async () => {
		const result = await recordPluginRelease(db, payload, "webhook");
		const stored = await current();
		expect(result).toEqual({
			pluginId: stored.id,
			versionCreated: true,
			latestChanged: true,
		});
		expect(stored).toMatchObject({
			name: payload.plugin,
			description: payload.metadata.description,
			platforms: ["linux"],
			provides: ["apt"],
			roles: ["system-packages"],
			requires: [],
		});
		expect(await release()).toMatchObject({
			pluginId: stored.id,
			version: payload.version,
			binaries: payload.binaries,
			provides: ["apt"],
			roles: ["system-packages"],
			requires: [],
			source: "webhook",
		});
	});
	it("moves latest for a newer stable release", async () => {
		const old = await db.orm.public.Plugin.create({
			...plugin,
			updatedAt: new Date(0),
		});
		await recordPluginRelease(db, payload, "webhook");
		const stored = await current();
		expect(stored).toMatchObject({
			id: plugin.id,
			version: payload.version,
			latestVersion: payload.version,
			binaries: payload.binaries,
			description: payload.metadata.description,
		});
		expect(stored.updatedAt.getTime()).toBeGreaterThan(old.updatedAt.getTime());
	});
	it("stores distros in supports, where the query endpoint filters", async () => {
		await recordPluginRelease(
			db,
			{
				...payload,
				metadata: {
					...payload.metadata,
					supports: { install: true },
					distributions: ["debian", "ubuntu"],
				},
			},
			"webhook",
		);
		const data = await current();
		expect(data.supports).toEqual({
			install: true,
			distributions: ["debian", "ubuntu"],
		});
		expect(data).not.toHaveProperty("distributions");
	});
	it("stores detect executables in supports, which registry.json serves (#1034)", async () => {
		await recordPluginRelease(
			db,
			{
				...payload,
				metadata: {
					...payload.metadata,
					supports: { install: true },
					detect: ["xbps-install"],
				},
			},
			"webhook",
		);
		const data = await current();
		expect(data.supports).toEqual({ install: true, detect: ["xbps-install"] });
		expect(data).not.toHaveProperty("detect");
	});
	it("stores item_from_operand rules in supports, which registry.json serves (#1036)", async () => {
		const rule = {
			match: "([a-z]+/[a-z]+)/[a-z]+",
			item: { packages: ["$0"], tap: { name: "$1" } },
		};
		await recordPluginRelease(
			db,
			{
				...payload,
				metadata: {
					...payload.metadata,
					supports: { install: true },
					catalog: { resource: "shared", maintenance: ["upgrade"] },
					itemFromOperand: [rule],
				},
			},
			"webhook",
		);
		const data = await current();
		expect(data.supports).toEqual({
			install: true,
			catalog: { resource: "shared", maintenance: ["upgrade"] },
			item_from_operand: [rule],
		});
		expect(data).not.toHaveProperty("itemFromOperand");
		expect(data).not.toHaveProperty("catalog");
	});
	it("retains an older release without changing latest or metadata", async () => {
		const old = await db.orm.public.Plugin.create({
			...plugin,
			latestVersion: "9.0.0",
			updatedAt: new Date(0),
		});
		await expect(recordPluginRelease(db, payload, "sync")).resolves.toEqual({
			pluginId: old.id,
			versionCreated: true,
			latestChanged: false,
		});
		expect(await current()).toEqual(old);
		expect(await release()).toMatchObject({ source: "sync" });
	});
	it("refreshes an equal version idempotently including latest binaries", async () => {
		await db.orm.public.Plugin.create({
			...plugin,
			latestVersion: payload.version,
		});
		await db.orm.public.PluginVersion.create({
			pluginId: plugin.id,
			version: payload.version,
			tag: payload.tag,
		});
		for (let i = 0; i < 2; i++) {
			await expect(
				recordPluginRelease(db, payload, "webhook"),
			).resolves.toEqual({
				pluginId: plugin.id,
				versionCreated: false,
				latestChanged: true,
			});
			expect((await current()).binaries).toEqual(payload.binaries);
			expect(await db.orm.public.PluginVersion.all()).toMatchObject([
				{
					pluginId: plugin.id,
					version: payload.version,
					binaries: payload.binaries,
				},
			]);
		}
		expect(
			statements.filter(
				(sql) => sql.startsWith("UPDATE") && sql.includes('"plugins"'),
			),
		).toHaveLength(2);
	});
	it.each(["1.0.0", "latest"])(
		"never makes prereleases latest even with current %s",
		async (current) => {
			const old = await db.orm.public.Plugin.create({
				...plugin,
				version: current,
				latestVersion: current === "latest" ? null : current,
			});
			await expect(
				recordPluginRelease(
					db,
					{ ...payload, version: "99.0.0-rc.1", prerelease: true },
					"webhook",
				),
			).resolves.toMatchObject({ latestChanged: false });
			expect(await db.orm.public.Plugin.first()).toEqual(old);
		},
	);
	it("invalidates only after the transaction commits", async () => {
		const committed = vi.fn();
		vi.mocked(invalidateOnDataChange).mockImplementationOnce(async () => {
			committed(await release());
		});
		const result = await recordPluginRelease(db, payload, "webhook");
		expect(
			statements.some((sql) => sql.includes("pg_advisory_xact_lock")),
		).toBe(true);
		expect(committed).toHaveBeenCalledWith(
			expect.objectContaining({ pluginId: result.pluginId }),
		);
		expect(invalidateOnDataChange).toHaveBeenCalledWith(
			"update",
			"plugin",
			result.pluginId,
		);
	});
	it("does not invalidate a failed transaction", async () => {
		beforeStatement.mockImplementation((sql) => {
			if (sql.includes("plugin_versions")) throw connectionError("rollback");
		});
		await expect(recordPluginRelease(db, payload, "webhook")).rejects.toThrow(
			"rollback",
		);
		expect(invalidateOnDataChange).not.toHaveBeenCalled();
		expect(await db.orm.public.Plugin.first()).toBeNull();
	});
	it("leaves outer transaction commit and invalidation to its caller", async () => {
		const transaction = vi.spyOn(db, "transaction");
		await db.transaction(async (tx) => {
			await recordPluginRelease(tx, payload, "sync");
		});
		expect(transaction).toHaveBeenCalledTimes(1);
		expect(invalidateOnDataChange).not.toHaveBeenCalled();
		expect((await release()).source).toBe("sync");
	});
});
