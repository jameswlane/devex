import { invalidateOnDataChange } from "@/lib/cache-invalidation";
import type { Database, Transaction } from "@/lib/database";
import { compareVersions } from "@/lib/version-compare";
import type { ReleasePayload } from "./contract";

export interface RecordedRelease {
	pluginId: string;
	versionCreated: boolean;
	latestChanged: boolean;
}

async function recordInTransaction(
	db: Transaction,
	payload: ReleasePayload,
	source: "webhook" | "sync",
): Promise<RecordedRelease> {
	// Serialize even the first release of a plugin. All release writers use this
	// transaction-scoped lock so concurrent older releases cannot regress latest.
	await db.query(
		db.raw
			.sql`SELECT pg_advisory_xact_lock(hashtextextended(${payload.plugin}, 0))::text AS lock`
			.returnsRow({ lock: "pg/text@1" })
			.build(),
	);
	const {
		distributions,
		itemFromOperand,
		detect,
		catalog,
		...payloadMetadata
	} = payload.metadata;
	const metadata = {
		...payloadMetadata,
		shortName: payload.metadata.shortName ?? null,
		author: payload.metadata.author ?? null,
		license: payload.metadata.license ?? null,
		homepage: payload.metadata.homepage ?? null,
		repository: payload.metadata.repository ?? null,
		sdkVersion: payload.metadata.sdkVersion ?? null,
		apiVersion: payload.metadata.apiVersion ?? null,
		// Distros live in supports, where the query endpoint filters on them.
		supports: {
			...(payload.metadata.supports ?? {}),
			...(distributions ? { distributions } : {}),
			...(catalog ? { catalog } : {}),
			// Served as supports.item_from_operand, like distributions (#1036).
			...(itemFromOperand
				? {
						// Zod checked the shape; the items are JSON from metadata.yaml.
						item_from_operand: itemFromOperand,
					}
				: {}),
			// Served as supports.detect, which the CLI's platform detection reads (#1034).
			...(detect ? { detect } : {}),
		},
		priority: payload.metadata.priority ?? 50,
	};
	const plugin = await db.orm.public.Plugin.upsert({
		conflictOn: ["name"],
		create: { name: payload.plugin, ...metadata },
		update: {},
	});
	const existing = await db.orm.public.PluginVersion.where({
		pluginId: plugin.id,
		version: payload.version,
	}).first();
	const versionData = {
		tag: payload.tag,
		prerelease: payload.prerelease,
		binaries: payload.binaries,
		checksumsUrl: payload.checksumsUrl ?? null,
		releaseUrl: payload.releaseUrl ?? null,
		commitSha: payload.commitSha ?? null,
		sdkVersion: payload.metadata.sdkVersion ?? null,
		apiVersion: payload.metadata.apiVersion ?? null,
		provides: payload.metadata.provides,
		roles: payload.metadata.roles,
		requires: payload.metadata.requires,
		source,
		publishedAt: new Date(payload.publishedAt),
	};
	await db.orm.public.PluginVersion.upsert({
		conflictOn: ["pluginId", "version"],
		create: { pluginId: plugin.id, version: payload.version, ...versionData },
		update: versionData,
	});
	const currentLatest = plugin.latestVersion ?? plugin.version;
	const latestChanged =
		!payload.prerelease &&
		(currentLatest === "latest" ||
			compareVersions(payload.version, currentLatest) >= 0);
	if (latestChanged) {
		const updated = await db.orm.public.Plugin.where({
			id: plugin.id,
		}).updateFirst({
			...metadata,
			version: payload.version,
			latestVersion: payload.version,
			binaries: payload.binaries,
		});
		if (!updated) throw new Error("Released plugin disappeared");
	}
	return { pluginId: plugin.id, versionCreated: !existing, latestChanged };
}

/**
 * Record a release atomically, retaining every historical version.
 * With a Database, invalidation runs after commit. With an existing
 * transaction, the caller MUST invalidateOnDataChange after outer commit;
 * Prisma transactions do not provide an after-commit hook.
 */
export async function recordPluginRelease(
	db: Database | Transaction,
	payload: ReleasePayload,
	source: "webhook" | "sync",
): Promise<RecordedRelease> {
	// Transaction clients support nested transactions but do not own the connection.
	if (!("close" in db)) {
		return recordInTransaction(db, payload, source);
	}
	const result = await db.transaction((tx) =>
		recordInTransaction(tx, payload, source),
	);
	await invalidateOnDataChange("update", "plugin", result.pluginId);
	return result;
}
