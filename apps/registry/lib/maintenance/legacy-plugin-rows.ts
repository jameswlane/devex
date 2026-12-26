import type { Database } from "@/lib/database";

export interface LegacyPluginRow {
	legacyId: string;
	legacyName: string;
	pluginId: string;
	pluginName: string;
	downloadCount: number;
}

export interface LegacyCleanupResult {
	rows: LegacyPluginRow[];
	applied: boolean;
}

/**
 * Find rows that an old sync created under a plugin's short name ("apt"):
 * another plugin uses that name as its shortName, and the row has never
 * recorded a release (no latestVersion and no version rows).
 */
export async function findLegacyPluginRows(
	db: Database,
): Promise<LegacyPluginRow[]> {
	const aliased = await db.orm.public.Plugin.where((p) =>
		p.shortName.isNotNull(),
	)
		.select("id", "name", "shortName")
		.all();
	const byShortName = new Map(
		aliased.map((plugin) => [plugin.shortName as string, plugin]),
	);

	const candidates = await db.orm.public.Plugin.where((p) =>
		p.name.in([...byShortName.keys()]),
	)
		.where({ latestVersion: null })
		.where((p) => p.versions.none())
		.select("id", "name", "downloadCount")
		.all();
	return candidates.flatMap((legacy) => {
		const plugin = byShortName.get(legacy.name);
		if (!plugin || plugin.id === legacy.id) return [];
		return [
			{
				legacyId: legacy.id,
				legacyName: legacy.name,
				pluginId: plugin.id,
				pluginName: plugin.name,
				downloadCount: legacy.downloadCount,
			},
		];
	});
}

/**
 * Delete legacy short-name rows, first adding their download counts to the
 * plugin they duplicate. Without `apply`, only report what would change.
 */
export async function removeLegacyPluginRows(
	db: Database,
	{ apply }: { apply: boolean },
): Promise<LegacyCleanupResult> {
	const rows = await findLegacyPluginRows(db);
	if (!apply || rows.length === 0) return { rows, applied: false };

	await db.transaction(async (tx) => {
		for (const row of rows) {
			if (row.downloadCount > 0) {
				const updated = await tx.orm.public.Plugin.where({
					id: row.pluginId,
				}).updateFirst((p, { fns }) => ({
					downloadCount:
						fns.raw`${p.downloadCount} + ${row.downloadCount}`.returns(
							"pg/int4@1",
						),
				}));
				if (!updated) throw new Error("Canonical plugin disappeared");
			}
			const deleted = await tx.orm.public.Plugin.where({
				id: row.legacyId,
			}).deleteFirst();
			if (!deleted) throw new Error("Legacy plugin disappeared");
		}
	});
	return { rows, applied: true };
}
