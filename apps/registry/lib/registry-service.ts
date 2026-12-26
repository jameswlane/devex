import { dbCircuitBreaker } from "./db-health";
import { getDailyDownloads } from "./download-stats";
import { logger } from "./logger";
import { PLUGIN_LIST_ORDER } from "./plugin-order";
import { attachReleaseTags } from "./plugins/release-tags";
import { prisma } from "./prisma";
import {
	applicationSearch,
	flagDescending,
	pluginSearch,
} from "./query-filters";
import { computeRegistryStats } from "./registry-stats";

// Registry service with optimized queries and caching
export class RegistryService {
	// Get paginated registry data with optimized queries
	async getPaginatedRegistry(params: {
		page: number;
		limit: number;
		resource?: "all" | "plugins" | "applications" | "configs" | "stacks";
	}) {
		const { page, limit, resource = "all" } = params;
		const skip = (page - 1) * limit;

		// Rolling 24h downloads, read the same way as /api/v1/stats (#483)
		const dailyDownloadsPromise = getDailyDownloads();

		const result = await dbCircuitBreaker.execute(() =>
			prisma.transaction(async (tx) => {
				// Use Promise.all for parallel execution with optimized queries
				const [data, stats] = await Promise.all([
					Promise.all([
						resource === "all" || resource === "plugins"
							? tx.orm.public.Plugin.where({ status: "active" })
									.orderBy(PLUGIN_LIST_ORDER)
									.offset(skip)
									.limit(limit)
									.select(
										"id",
										"name",
										"description",
										"type",
										"priority",
										"status",
										"supports",
										"platforms",
										"version",
										"latestVersion",
										"binaries",
										"author",
										"license",
										"homepage",
										"repository",
										"dependencies",
										"conflicts",
										"sdkVersion",
										"apiVersion",
										"provides",
										"roles",
										"requires",
										"githubUrl",
										"githubPath",
										"downloadCount",
										"lastDownload",
									)
									.all()
							: [],
						resource === "all" || resource === "applications"
							? tx.orm.public.Application.orderBy([
									flagDescending("official"),
									flagDescending("default"),
									(p) => p.name.asc(),
								])
									.offset(skip)
									.limit(limit)
									.select(
										"name",
										"description",
										"category",
										"official",
										"default",
										"tags",
										"desktopEnvironments",
										"githubPath",
										"platforms",
									)
									.all()
							: [],
						resource === "all" || resource === "configs"
							? tx.orm.public.Config.orderBy([
									(p) => p.category.asc(),
									(p) => p.name.asc(),
								])
									.offset(skip)
									.limit(limit)
									.select(
										"name",
										"description",
										"category",
										"type",
										"platforms",
										"content",
										"schema",
										"githubPath",
										"downloadCount",
										"lastDownload",
									)
									.all()
							: [],
						resource === "all" || resource === "stacks"
							? tx.orm.public.Stack.orderBy([
									(p) => p.category.asc(),
									(p) => p.name.asc(),
								])
									.offset(skip)
									.limit(limit)
									.select(
										"name",
										"description",
										"category",
										"applications",
										"configs",
										"plugins",
										"platforms",
										"desktopEnvironments",
										"prerequisites",
										"githubPath",
										"downloadCount",
										"lastDownload",
									)
									.all()
							: [],
					]),

					// Same definition as /api/v1/stats (#483)
					computeRegistryStats(tx),
				]);

				const [plugins, applications, configs, stacks] = data;

				return {
					plugins,
					applications,
					configs,
					stacks,
					stats,
					totalCounts: {
						plugins:
							resource === "all" || resource === "plugins"
								? stats.totals.plugins
								: 0,
						applications:
							resource === "all" || resource === "applications"
								? stats.totals.applications
								: 0,
						configs:
							resource === "all" || resource === "configs"
								? stats.totals.configs
								: 0,
						stacks:
							resource === "all" || resource === "stacks"
								? stats.totals.stacks
								: 0,
					},
				};
			}),
		);

		return {
			...result,
			plugins: await attachReleaseTags(result.plugins),
			dailyDownloads: await dailyDownloadsPromise,
		};
	}

	// Search across resources with full-text search
	async searchRegistry(params: {
		query: string;
		resource?: "all" | "plugins" | "applications" | "configs" | "stacks";
		limit?: number;
	}) {
		const { query, resource = "all", limit = 50 } = params;

		return await dbCircuitBreaker.execute(() =>
			prisma.transaction(async (tx) => {
				const results = await Promise.all([
					resource === "all" || resource === "plugins"
						? tx.orm.public.Plugin.where({ status: "active" })
								.where(pluginSearch(query))
								.orderBy([
									(p) => p.priority.asc(),
									(p) => p.downloadCount.desc(),
								])
								.limit(limit)
								.select(
									"name",
									"description",
									"type",
									"platforms",
									"downloadCount",
								)
								.all()
						: [],
					resource === "all" || resource === "applications"
						? tx.orm.public.Application.where(applicationSearch(query))
								.orderBy([
									flagDescending("official"),
									flagDescending("default"),
								])
								.limit(limit)
								.select("name", "description", "category", "official", "tags")
								.all()
						: [],
				]);

				return {
					plugins: results[0] || [],
					applications: results[1] || [],
				};
			}),
		);
	}

	// Get popular/trending items with caching
	async getPopularItems(limit: number = 20) {
		return await dbCircuitBreaker.execute(() =>
			prisma.transaction(async (tx) => {
				const [plugins, applications, configs, stacks] = await Promise.all([
					tx.orm.public.Plugin.where({ status: "active" })
						.orderBy([
							(p) => p.downloadCount.desc(),
							(p) => p.lastDownload.desc(),
						])
						.limit(limit)
						.select(
							"name",
							"description",
							"type",
							"downloadCount",
							"lastDownload",
						)
						.all(),
					tx.orm.public.Application.orderBy([
						flagDescending("official"),
						(p) => p.name.asc(),
					])
						.limit(limit)
						.select("name", "description", "category", "official")
						.all(),
					tx.orm.public.Config.orderBy([
						(p) => p.downloadCount.desc(),
						(p) => p.lastDownload.desc(),
					])
						.limit(limit)
						.select("name", "description", "category", "downloadCount")
						.all(),
					tx.orm.public.Stack.orderBy([
						(p) => p.downloadCount.desc(),
						(p) => p.lastDownload.desc(),
					])
						.limit(limit)
						.select("name", "description", "category", "downloadCount")
						.all(),
				]);

				return { plugins, applications, configs, stacks };
			}),
		);
	}

	// Invalidate cache when data changes using the new unified strategy
	async invalidateCache(
		tags: string[],
		specificItems?: { type: string; names: string[] }[],
	) {
		try {
			const { invalidateRegistryCache, invalidateOnDataChange } = await import(
				"./cache-invalidation"
			);

			// Use the new unified cache invalidation strategy
			if (specificItems && specificItems.length > 0) {
				// Invalidate specific items
				for (const item of specificItems) {
					const resourceType = item.type.replace(/s$/, "") as
						| "plugin"
						| "application"
						| "config"
						| "stack";

					for (const name of item.names) {
						await invalidateRegistryCache(resourceType, name, {
							invalidateCDN: false, // Don't invalidate CDN for bulk operations
							waitForCompletion: false,
						});
					}
				}
			} else {
				// Invalidate by tags
				for (const tag of tags) {
					const resourceType = tag.replace(/s$/, "") as
						| "plugin"
						| "application"
						| "config"
						| "stack"
						| "stats"
						| "all";
					await invalidateRegistryCache(resourceType, undefined, {
						tags,
						invalidateCDN: tags.includes("registry") || tags.includes("all"),
						waitForCompletion: false,
					});
				}
			}

			logger.debug("Cache invalidation completed", { tags, specificItems });
		} catch (error) {
			logger.error(
				"Cache invalidation failed",
				{ error: error instanceof Error ? error.message : String(error) },
				error instanceof Error ? error : undefined,
			);
		}
	}

	// Update download counters (with cache invalidation)
	async incrementDownloadCount(
		resource: "plugin" | "application" | "config" | "stack",
		name: string,
	) {
		const now = new Date();

		try {
			switch (resource) {
				case "plugin":
					if (
						!(await prisma.orm.public.Plugin.where({ name }).updateFirst(
							(p, { fns }) => ({
								downloadCount: fns.raw`${p.downloadCount} + 1`.returns(
									"pg/int4@1",
								),
								lastDownload: now,
							}),
						))
					)
						throw new Error("Resource disappeared");
					break;
				case "application":
					// Applications don't have download tracking in the current schema
					break;
				case "config":
					if (
						!(await prisma.orm.public.Config.where({ name }).updateFirst(
							(p, { fns }) => ({
								downloadCount: fns.raw`${p.downloadCount} + 1`.returns(
									"pg/int4@1",
								),
								lastDownload: now,
							}),
						))
					)
						throw new Error("Resource disappeared");
					break;
				case "stack":
					if (
						!(await prisma.orm.public.Stack.where({ name }).updateFirst(
							(p, { fns }) => ({
								downloadCount: fns.raw`${p.downloadCount} + 1`.returns(
									"pg/int4@1",
								),
								lastDownload: now,
							}),
						))
					)
						throw new Error("Resource disappeared");
					break;
			}

			// Use the new cache invalidation strategy
			const { invalidateRegistryCache } = await import("./cache-invalidation");
			await invalidateRegistryCache(resource, name, {
				tags: ["popular", "stats"],
				invalidateCDN: false, // Don't invalidate CDN for download count updates
				waitForCompletion: false,
			});
		} catch (error) {
			logger.error(
				"Failed to increment download count",
				{
					resource,
					name,
					error: error instanceof Error ? error.message : String(error),
				},
				error instanceof Error ? error : undefined,
			);
		}
	}
}

// Global service instance
export const registryService = new RegistryService();
