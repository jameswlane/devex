import { createApiError, logDatabaseError } from "@/lib/logger";
import { prisma } from "@/lib/prisma";
import { hasKey } from "@/lib/query-filters";
import {
	createOptimizedResponse,
	ResponseType,
} from "@/lib/response-optimization";

/**
 * Registry metadata endpoint
 * Provides information about available plugins, platforms, and categories
 */
export async function GET(request: Request) {
	try {
		// Fetch aggregate data about the registry
		const [
			{ totalPlugins },
			{ activePlugins },
			pluginsByType,
			pluginsByPlatform,
			recentlyUpdated,
			mostDownloaded,
		] = await Promise.all([
			prisma.orm.public.Plugin.aggregate((a) => ({ totalPlugins: a.count() })),
			prisma.orm.public.Plugin.where({ status: "active" }).aggregate((a) => ({
				activePlugins: a.count(),
			})),
			prisma.orm.public.Plugin.where({ status: "active" })
				.groupBy("type")
				.aggregate((a) => ({ _count: a.count() })),
			prisma.query(
				prisma.raw.sql`
				SELECT
					platform,
					COUNT(*)::int as count
				FROM (
					SELECT unnest(platforms) as platform
					FROM "plugins"
					WHERE status = 'active'
				) as p
				GROUP BY platform
				ORDER BY count DESC, platform
			`
					.returnsRow({ platform: "pg/text@1", count: "pg/int4@1" })
					.build(),
			),
			prisma.orm.public.Plugin.where({ status: "active" })
				.orderBy((p) => p.updatedAt.desc())
				.limit(5)
				.select("name", "version", "updatedAt")
				.all(),
			prisma.orm.public.Plugin.where({ status: "active" })
				.where((p) => p.downloadCount.gt(0))
				.orderBy((p) => p.downloadCount.desc())
				.limit(10)
				.select("name", "downloadCount", "type")
				.all(),
		]);
		const pluginsWithCategories = await prisma.orm.public.Plugin.where(
			(p, { fns }) => hasKey(fns, p.supports, "categories"),
		)
			.select("supports")
			.all();

		// Process categories
		const categoryMap = new Map<string, number>();
		pluginsWithCategories.forEach((plugin) => {
			const categories =
				(plugin.supports as { categories?: string[] } | null)?.categories || [];
			categories.forEach((cat: string) => {
				categoryMap.set(cat, (categoryMap.get(cat) || 0) + 1);
			});
		});

		const categories: Record<string, number> = {};
		categoryMap.forEach((count, cat) => {
			categories[cat] = count;
		});

		// Get supported desktop environments. Desktop plugins have type
		// "desktop"; the environment is in the name (desktop-gnome).
		const desktopPlugins = await prisma.orm.public.Plugin.where({
			type: "desktop",
		})
			.select("name", "supports")
			.all();
		const desktopEnvironments = new Set<string>();
		desktopPlugins.forEach((plugin) => {
			// Extract from plugin name
			const match = plugin.name.match(/^desktop-(\w+)$/);
			if (match && match[1] !== "all") {
				desktopEnvironments.add(match[1]);
			}

			// Also extract from supports JSON if available
			const supportedDesktops =
				(plugin.supports as { desktops?: string[] } | null)?.desktops || [];
			supportedDesktops.forEach((desktop: string) => {
				if (desktop !== "all") {
					desktopEnvironments.add(desktop);
				}
			});
		});

		// Build metadata response
		const metadata = {
			version: "1.0.0",
			last_updated: new Date().toISOString(),
			total_plugins: totalPlugins,
			active_plugins: activePlugins,

			// Platform information
			platforms: ["linux", "macos", "windows", "freebsd", "openbsd"],

			// Architecture support
			architectures: ["amd64", "arm64", "386", "arm"],

			// Linux distributions
			distributions: [
				"ubuntu",
				"debian",
				"fedora",
				"rhel",
				"centos",
				"arch",
				"opensuse",
				"alpine",
				"gentoo",
			],

			// Desktop environments
			desktop_environments: Array.from(desktopEnvironments).sort(),

			// Plugin types and counts
			plugin_types: pluginsByType.reduce(
				(acc: Record<string, number>, item: any) => {
					acc[item.type] = item._count;
					return acc;
				},
				{},
			),

			// Platform statistics
			platform_statistics: pluginsByPlatform,

			// Categories with counts
			categories,

			// Package manager plugins available
			package_managers: [
				"apt",
				"dnf",
				"yum",
				"pacman",
				"zypper",
				"emerge",
				"apk",
				"brew",
				"port",
				"winget",
				"choco",
				"scoop",
				"flatpak",
				"snap",
				"appimage",
				"nix",
			],

			// Statistics
			statistics: {
				recently_updated: recentlyUpdated,
				most_downloaded: mostDownloaded,
			},

			// API information
			api: {
				version: "v1",
				endpoints: {
					plugins: "/api/v1/plugins",
					plugin_detail: "/api/v1/plugins/{id}",
					plugin_query: "/api/v1/plugins/query",
					applications: "/api/v1/applications",
					registry: "/api/v1/registry.json",
					metadata: "/api/v1/metadata",
					stats: "/api/v1/stats",
				},
				documentation: "https://docs.devex.sh/registry",
			},
		};

		// Return optimized response with caching
		return createOptimizedResponse(metadata, {
			type: ResponseType.STATIC,
			headers: {
				"Cache-Control": "public, max-age=3600", // Cache for 1 hour
				"X-Registry-Version": "1.0.0",
			},
		});
	} catch (error) {
		logDatabaseError(error, "metadata_fetch");
		return createApiError("Failed to fetch registry metadata", 500);
	}
}
