import type { NextRequest } from "next/server";
import { REVALIDATE_API_KEY_ENV, withApiKey } from "@/lib/auth/require-api-key";
import { DatabaseRecovery, dbHealthMonitor } from "@/lib/db-health";
import { createApiError, isProductionEnvironment, logger } from "@/lib/logger";
import { resolveRequestId } from "@/lib/request-id";
import { getStartupHealth } from "@/lib/startup";

// GET /api/health - Basic health check
export async function GET(request: NextRequest) {
	const startTime = Date.now();

	try {
		// Add request-level timeout to prevent hanging (10 seconds max)
		const timeoutPromise = new Promise<never>((_, reject) => {
			setTimeout(
				() => reject(new Error("Health check timed out after 10 seconds")),
				10000,
			);
		});

		const healthCheckPromise = (async (): Promise<{
			startupHealth: any;
			dbHealth: any;
			detailed: boolean;
		}> => {
			// Check if this is a detailed health check (for internal monitoring).
			// Recovery is not available here: reconnecting the database is a
			// write action, so it lives behind the API key on POST.
			const url = new URL(request.url);
			const detailed = url.searchParams.get("detailed") === "true";

			// Get startup health information
			let startupHealth: Awaited<ReturnType<typeof getStartupHealth>>;
			try {
				startupHealth = await getStartupHealth();
			} catch (error) {
				logger.warn("Failed to get startup health information", {
					error: error instanceof Error ? error.message : "Unknown error",
				});
				startupHealth = {
					status: "failed" as const,
					uptime: process.uptime() * 1000,
				};
			}

			// Get database and Redis health
			const dbHealth = await dbHealthMonitor.checkHealth();

			return { startupHealth, dbHealth, detailed };
		})();

		const result = await Promise.race([timeoutPromise, healthCheckPromise]);

		const { startupHealth, dbHealth, detailed } = result;

		// Return enhanced health check response with startup information
		const responseTime = Date.now() - startTime;

		const response = {
			status: dbHealth.status,
			timestamp: dbHealth.timestamp,
			uptime: process.uptime() * 1000,
			responseTime,
			version: process.env.APP_VERSION || "1.0.0",
			environment: process.env.NODE_ENV || "development",
			startup: startupHealth,
			database: {
				status: dbHealth.status,
				latency: dbHealth.latency,
			},
			redis: dbHealth.redis,
			...(detailed && {
				// Check failures read "<check> failed: <driver message>"; in
				// production keep only the check name so internals stay in logs.
				errors: isProductionEnvironment()
					? dbHealth.errors.map((e: string) => e.split(":")[0])
					: dbHealth.errors,
			}),
		};

		// Log health check for monitoring
		const requestId = resolveRequestId(request.headers.get("x-request-id"));
		logger.info("Health check completed", {
			requestId,
			status: dbHealth.status,
			responseTime,
			startupStatus: startupHealth.status,
			detailed,
		});

		const httpStatus =
			dbHealth.status === "healthy"
				? 200
				: dbHealth.status === "degraded"
					? 200
					: 503;

		return Response.json(response, {
			status: httpStatus,
			headers: {
				"Content-Type": "application/json",
				"Cache-Control": "no-cache, no-store, must-revalidate",
				"X-Health-Status": dbHealth.status,
				"X-Startup-Status": startupHealth.status,
				"X-Response-Time": responseTime.toString(),
				"X-Request-ID": requestId,
			},
		});
	} catch (error) {
		const responseTime = Date.now() - startTime;

		logger.error(
			"Health check failed",
			{
				responseTime,
				error: error instanceof Error ? error.message : "Unknown error",
			},
			error instanceof Error ? error : undefined,
		);

		return createApiError(
			"Health check failed",
			500,
			undefined,
			{
				responseTime,
			},
			"/api/health",
		);
	}
}

// POST /api/health - Force refresh health cache (requires REVALIDATE_API_KEY).
// With ?recovery=true it also reconnects the database when it is unhealthy.
async function handleRefreshHealth(request: NextRequest) {
	try {
		const recovery =
			new URL(request.url).searchParams.get("recovery") === "true";

		let recovered: boolean | undefined;
		if (recovery && (await DatabaseRecovery.isRecoveryNeeded())) {
			recovered = await DatabaseRecovery.attemptRecovery();
			if (!recovered) {
				return createApiError("Database recovery failed", 503);
			}
		}

		// Clear cache and force fresh health check
		dbHealthMonitor.clearCache();
		const health = await dbHealthMonitor.checkHealth(true);

		return Response.json({
			message: "Health cache refreshed",
			status: health.status,
			timestamp: health.timestamp,
			...(recovery && { recovered: recovered ?? false }),
		});
	} catch (error) {
		return createApiError("Failed to refresh health cache", 500);
	}
}

export const POST = withApiKey(REVALIDATE_API_KEY_ENV, handleRefreshHealth, {
	action: "refresh-health-cache",
	resourceType: "health",
});
