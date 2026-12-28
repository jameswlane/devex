/**
 * Cache Revalidation API Endpoint
 *
 * Provides on-demand cache invalidation for Vercel Data Cache
 * Requires authentication via API key or webhook signature
 */

import type { NextRequest } from "next/server";
import { NextResponse } from "next/server";
import { REVALIDATE_API_KEY_ENV, withApiKey } from "@/lib/auth/require-api-key";
import { invalidateRegistryCache } from "@/lib/cache-invalidation";
import {
	CacheTags,
	revalidateCachePath,
	revalidateCacheTag,
	revalidateCacheTags,
	revalidateEntity,
	revalidateStatsCaches,
} from "@/lib/cache-revalidation";
import { withErrorHandling } from "@/lib/error-handler";
import { logger } from "@/lib/logger";
import { resolveRequestId } from "@/lib/request-id";

function errorResponse(
	requestId: string,
	status: number,
	error: string,
): NextResponse {
	return NextResponse.json(
		{ error },
		{ status, headers: { "X-Request-ID": requestId } },
	);
}

async function handleRevalidate(request: NextRequest): Promise<NextResponse> {
	const requestId = resolveRequestId(request.headers.get("x-request-id"));
	// Authentication is enforced by withApiKey before this handler runs
	const body = await request.json().catch(() => null);
	if (!body || typeof body !== "object") {
		return errorResponse(
			requestId,
			400,
			"Request body must be a valid JSON object",
		);
	}

	const { type, tags, path, entity } = body;

	try {
		switch (type) {
			case "plugin-cdn":
				// Standalone syncs can't reach this Function's caches; clear the
				// origin layers before the CDN so it doesn't refill with stale data.
				await invalidateRegistryCache("plugin", undefined, {
					waitForCompletion: true,
				});
				break;
			case "registry-cdn":
				await invalidateRegistryCache("all", undefined, {
					waitForCompletion: true,
				});
				break;
			case "tag":
				if (!tags || !Array.isArray(tags)) {
					return errorResponse(
						requestId,
						400,
						"Missing or invalid 'tags' array",
					);
				}
				await revalidateCacheTags(tags);
				logger.info("Cache tags revalidated via API", { tags });
				break;

			case "path":
				if (!path) {
					return errorResponse(requestId, 400, "Missing 'path' parameter");
				}
				await revalidateCachePath(path);
				logger.info("Cache path revalidated via API", { path });
				break;

			case "stats":
				await revalidateStatsCaches();
				logger.info("Stats caches revalidated via API");
				break;

			case "entity":
				if (!entity || !entity.type || !entity.id) {
					return errorResponse(
						requestId,
						400,
						"Missing entity.type or entity.id",
					);
				}
				await revalidateEntity(entity.type, entity.id);
				logger.info("Entity cache revalidated via API", entity);
				break;

			case "all":
				// Revalidate all major cache tags
				await revalidateCacheTags([
					CacheTags.STATS,
					CacheTags.REGISTRY_STATS,
					CacheTags.APPLICATIONS,
					CacheTags.PLUGINS,
					CacheTags.CONFIGS,
					CacheTags.STACKS,
					CacheTags.SEARCH,
					CacheTags.CATEGORIES,
				]);
				logger.info("All caches revalidated via API");
				break;

			default:
				return errorResponse(
					requestId,
					400,
					"Invalid 'type' parameter. Use: tag, path, stats, entity, all, plugin-cdn, or registry-cdn",
				);
		}

		return NextResponse.json({
			success: true,
			revalidated: type,
			timestamp: new Date().toISOString(),
		});
	} catch (error) {
		logger.error(
			"Cache revalidation failed",
			{
				requestId,
				type,
				error: error instanceof Error ? error.message : String(error),
			},
			error instanceof Error ? error : undefined,
		);

		return errorResponse(requestId, 500, "Cache revalidation failed");
	}
}

// Only allow POST requests, authenticated with REVALIDATE_API_KEY
export const POST = withApiKey(
	REVALIDATE_API_KEY_ENV,
	withErrorHandling(handleRevalidate, "revalidate-cache"),
	{ action: "revalidate-cache", resourceType: "cache" },
);
