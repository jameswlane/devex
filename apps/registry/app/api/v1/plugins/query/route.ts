import { and, or } from "@prisma/orm-postgres/orm-client";
import { PLUGIN_CACHE_CONTROL, pluginCacheTags } from "@/lib/cdn-cache";
import { createApiError, logDatabaseError } from "@/lib/logger";
import { prisma } from "@/lib/prisma";
import {
	arrayContains,
	contains,
	equals,
	has,
	hasKey,
} from "@/lib/query-filters";
import {
	createOptimizedResponse,
	ResponseType,
} from "@/lib/response-optimization";
import { stringList } from "@/lib/string-list";
import type { PlatformBinary } from "@/lib/types/registry";

function pluginDistributions(supports: unknown): string[] {
	if (
		!supports ||
		typeof supports !== "object" ||
		Array.isArray(supports) ||
		!("distributions" in supports)
	) {
		return [];
	}
	const distributions = supports.distributions;
	return Array.isArray(distributions)
		? distributions.filter((d): d is string => typeof d === "string")
		: [];
}

/**
 * Advanced plugin query endpoint for smart plugin selection
 * Supports filtering by OS, distribution, desktop environment, and categories
 */
export async function GET(request: Request) {
	try {
		const { searchParams } = new URL(request.url);

		// Extract query parameters
		const os = searchParams.get("os");
		const distribution = searchParams.get("distribution");
		const desktop = searchParams.get("desktop");
		const type = searchParams.get("type");
		const categories = searchParams.getAll("category");
		const includeBeta = searchParams.get("include_beta") === "true";
		const includeConflicts = searchParams.get("include_conflicts") === "true";
		const searchQuery =
			searchParams.get("q") ||
			searchParams.get("search") ||
			searchParams.get("name");

		const matchingPlugins = await prisma.orm.public.Plugin.with(
			(q) => !includeBeta && q.where({ status: "active" }),
		)
			.with(
				(q) =>
					searchQuery &&
					q.where((p, { fns }) =>
						or(
							contains(fns, p.name, searchQuery),
							contains(fns, p.shortName, searchQuery),
						),
					),
			)
			.with(
				(q) =>
					os &&
					q.where((p, { fns }) =>
						or(
							has(fns, p.platforms, os),
							has(fns, p.platforms, "all"),
							hasKey(fns, p.supports, os),
						),
					),
			)
			.with(
				(q) =>
					desktop &&
					q.where((p, { fns }) =>
						or(
							and(
								p.type.eq("desktop"),
								equals(fns, p.name, `desktop-${desktop}`),
							),
							arrayContains(fns, p.supports, "desktops", desktop),
						),
					),
			)
			.with((q) => type && q.where((p, { fns }) => contains(fns, p.type, type)))
			.with(
				(q) =>
					categories.length > 0 &&
					q.where((p, { fns }) =>
						or(
							...categories.map((cat) =>
								arrayContains(fns, p.supports, "categories", cat),
							),
						),
					),
			)
			.orderBy([
				(p) => p.priority.asc(),
				(p) => p.downloadCount.desc(),
				(p) => p.name.asc(),
			])
			.all();

		// Distribution filtering (Linux only). Plugins with no distro list, such
		// as mise or pip, work on any distro; the rest must list this one.
		const wantedDistribution =
			distribution && os === "linux" ? distribution.toLowerCase() : undefined;
		const plugins = wantedDistribution
			? matchingPlugins.filter((plugin) => {
					const distributions = pluginDistributions(plugin.supports);
					return (
						distributions.length === 0 ||
						distributions.some(
							(name) => name.toLowerCase() === wantedDistribution,
						)
					);
				})
			: matchingPlugins;

		// Transform and enrich plugin data
		const enrichedPlugins = await Promise.all(
			plugins.map(async (plugin) => {
				// Calculate compatibility score based on query parameters
				let compatibilityScore = 100;

				// Reduce score if plugin doesn't exactly match the platform
				if (os && !plugin.platforms?.includes(os)) {
					compatibilityScore -= 20;
				}

				// Reduce score for beta/experimental plugins
				if (plugin.status !== "active") {
					compatibilityScore -= 30;
				}

				// Extract dependencies and conflicts from database fields
				const dependencies = plugin.dependencies || [];
				const conflicts = plugin.conflicts || [];

				// Parse binaries JSON field
				const binariesData =
					(plugin.binaries as Record<string, Partial<PlatformBinary>>) || {};
				const binariesArray = Object.entries(binariesData).map(
					([platform, data]) => ({
						platform,
						url: data.url || "",
						checksum: data.checksum || "",
						size: data.size || 0,
					}),
				);

				return {
					id: plugin.id,
					name: plugin.name,
					shortName: plugin.shortName,
					type: plugin.type,
					description: plugin.description,
					version: plugin.version,
					priority: plugin.priority,
					status: plugin.status,
					platforms: stringList(plugin.platforms),
					binaries: binariesArray,
					dependencies,
					conflicts: includeConflicts ? conflicts : undefined,
					compatibilityScore,
					metadata: {
						downloadCount: plugin.downloadCount || 0,
						lastDownload: plugin.lastDownload,
						lastUpdated: plugin.updatedAt,
						categories:
							(plugin.supports as { categories?: string[] } | null)
								?.categories || [],
						desktops:
							(plugin.supports as { desktops?: string[] } | null)?.desktops ||
							[],
						distributions: pluginDistributions(plugin.supports),
					},
				};
			}),
		);

		// Sort by compatibility score if platform was specified
		if (os) {
			enrichedPlugins.sort(
				(a, b) => b.compatibilityScore - a.compatibilityScore,
			);
		}

		// Return optimized response
		return createOptimizedResponse(
			{
				plugins: enrichedPlugins,
				query: {
					search: searchQuery,
					os,
					distribution,
					desktop,
					type,
					categories,
					includeBeta,
				},
				total: enrichedPlugins.length,
			},
			{
				type: ResponseType.STATIC,
				headers: {
					"Cache-Control": PLUGIN_CACHE_CONTROL,
					"Vercel-Cache-Tag": pluginCacheTags().join(","),
					"X-Plugin-Count": String(enrichedPlugins.length),
					"X-Query-Complexity": "advanced",
				},
			},
		);
	} catch (error) {
		logDatabaseError(error, "plugins_query_advanced");
		return createApiError("Failed to query plugins", 500);
	}
}
