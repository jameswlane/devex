import type { Database } from "@/lib/database";

type StatsClient = Pick<Database, "orm">;
/**
 * The single definition of registry stats (#483). Both /api/v1/registry and
 * /api/v1/stats report these numbers, and every writer of the RegistryStats
 * snapshot row stores them, so the endpoints cannot disagree.
 *
 * - plugins: active plugins only (the ones the registry serves)
 * - platforms: applications that support each OS
 * - totalDownloads: summed downloadCount of plugins, configs and stacks
 */
export interface RegistryStatsSnapshot {
	totals: {
		applications: number;
		plugins: number;
		configs: number;
		stacks: number;
	};
	platforms: {
		linux: number;
		macos: number;
		windows: number;
	};
	totalDownloads: number;
}

export async function computeRegistryStats(
	db: StatsClient,
): Promise<RegistryStatsSnapshot> {
	const [
		{ count: applications },
		{ count: plugins },
		{ count: configs },
		{ count: stacks },
		{ count: linux },
		{ count: macos },
		{ count: windows },
		pluginDownloads,
		configDownloads,
		stackDownloads,
	] = await Promise.all([
		db.orm.public.Application.aggregate((a) => ({ count: a.count() })),
		db.orm.public.Plugin.where({ status: "active" }).aggregate((a) => ({
			count: a.count(),
		})),
		db.orm.public.Config.aggregate((a) => ({ count: a.count() })),
		db.orm.public.Stack.aggregate((a) => ({ count: a.count() })),
		db.orm.public.Application.where({ supportsLinux: true }).aggregate((a) => ({
			count: a.count(),
		})),
		db.orm.public.Application.where({ supportsMacOS: true }).aggregate((a) => ({
			count: a.count(),
		})),
		db.orm.public.Application.where({ supportsWindows: true }).aggregate(
			(a) => ({ count: a.count() }),
		),
		db.orm.public.Plugin.aggregate((a) => ({
			downloadCount: a.sum("downloadCount"),
		})),
		db.orm.public.Config.aggregate((a) => ({
			downloadCount: a.sum("downloadCount"),
		})),
		db.orm.public.Stack.aggregate((a) => ({
			downloadCount: a.sum("downloadCount"),
		})),
	]);

	return {
		totals: { applications, plugins, configs, stacks },
		platforms: { linux, macos, windows },
		totalDownloads:
			(pluginDownloads.downloadCount ?? 0) +
			(configDownloads.downloadCount ?? 0) +
			(stackDownloads.downloadCount ?? 0),
	};
}

/**
 * Upserts today's RegistryStats row from computeRegistryStats. It never
 * writes dailyDownloads, so a sync cannot zero it.
 */
export async function recordRegistryStatsSnapshot(
	db: StatsClient,
): Promise<RegistryStatsSnapshot> {
	const stats = await computeRegistryStats(db);
	const today = new Date();
	today.setHours(0, 0, 0, 0);

	const values = {
		totalApplications: stats.totals.applications,
		totalPlugins: stats.totals.plugins,
		totalConfigs: stats.totals.configs,
		totalStacks: stats.totals.stacks,
		linuxSupported: stats.platforms.linux,
		macosSupported: stats.platforms.macos,
		windowsSupported: stats.platforms.windows,
		totalDownloads: stats.totalDownloads,
	};

	await db.orm.public.RegistryStats.upsert({
		conflictOn: ["date"],
		update: values,
		create: { date: today, ...values },
	});

	return stats;
}
