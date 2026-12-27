import { NextResponse } from "next/server";
import { fetchRegistry } from "../../../services/registry";
import {
	AppError,
	formatErrorMessage,
	logError,
} from "../../../utils/error-handling";

// Cache for registry metadata
let registryMetadataCache: {
	categories: string[];
	stats: any;
	timestamp: number;
} | null = null;
const CACHE_DURATION = 5 * 60 * 1000; // 5 minutes

async function getRegistryMetadata() {
	// Check cache first
	if (
		registryMetadataCache &&
		Date.now() - registryMetadataCache.timestamp < CACHE_DURATION
	) {
		return registryMetadataCache;
	}

	try {
		const { applications, plugins, configs, stacks, stats } =
			await fetchRegistry();

		const categories = new Set<string>();
		for (const item of [...applications, ...configs]) {
			if (item.category) {
				categories.add(item.category);
			}
		}
		if (plugins.length > 0) {
			categories.add("Plugin");
		}

		// Use stats from API (most accurate) as primary source
		const transformedStats = {
			total: stats?.total || {
				applications: applications.length,
				plugins: plugins.length,
				configs: configs.length,
				stacks: stacks.length,
				all:
					applications.length + plugins.length + configs.length + stacks.length,
			},
			platforms: stats?.platforms || {
				linux: 0,
				macos: 0,
				windows: 0,
			},
		};

		const metadata = {
			categories: Array.from(categories).sort(),
			stats: transformedStats,
			timestamp: Date.now(),
		};

		// Update cache
		registryMetadataCache = metadata;
		return metadata;
	} catch (error) {
		// GET answers 503; ToolSearch can't render metadata without stats
		if (!registryMetadataCache) throw error;
		logError(error, {
			endpoint: "/api/tools/metadata",
			servingStaleData: true,
		});
		return registryMetadataCache;
	}
}

export async function GET() {
	try {
		// Get metadata from registry
		const { categories, stats } = await getRegistryMetadata();

		return NextResponse.json(
			{
				categories,
				stats,
				generated: new Date().toISOString(),
			},
			{
				headers: {
					"Cache-Control": "public, max-age=3600, s-maxage=86400",
					"CDN-Cache-Control": "public, max-age=86400",
					"Vercel-CDN-Cache-Control": "public, max-age=86400",
				},
			},
		);
	} catch (error) {
		logError(error, { endpoint: "/api/tools/metadata" });

		if (error instanceof AppError) {
			return NextResponse.json(
				{ error: formatErrorMessage(error), code: error.code },
				{ status: error.statusCode },
			);
		}

		return NextResponse.json(
			{ error: "Internal server error", code: "INTERNAL_ERROR" },
			{ status: 500 },
		);
	}
}
