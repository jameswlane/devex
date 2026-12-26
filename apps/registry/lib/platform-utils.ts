import type { Database } from "./database";
/**
 * Platform utilities for maintaining synchronized platform support data
 * Ensures boolean columns stay in sync with catalog v2 JSON platform data
 */

import {
	type PlatformDocuments,
	platformSupportFlags,
} from "./application-platforms";

export type PlatformData = PlatformDocuments;

export interface PlatformSupport {
	supportsLinux: boolean;
	supportsMacOS: boolean;
	supportsWindows: boolean;
}

/**
 * Extract platform support flags from JSON platform data
 */
export function extractPlatformSupport(platforms: unknown): PlatformSupport {
	return platformSupportFlags(platforms);
}

/**
 * Create application data with synchronized platform support
 * Use this when creating new applications to ensure consistency
 */
export function createApplicationDataWithPlatforms(
	applicationData: any,
	platforms: PlatformData,
): any {
	const platformSupport = extractPlatformSupport(platforms);

	return {
		...applicationData,
		platforms,
		...platformSupport,
	};
}

/**
 * Validate catalog v2 platform data structure
 */
export function validatePlatformData(platforms: unknown): boolean {
	if (!platforms || typeof platforms !== "object" || Array.isArray(platforms)) {
		return false;
	}
	const record = platforms as Record<string, unknown>;
	if (!Array.isArray(record.install)) {
		return false;
	}
	for (const option of record.install) {
		if (!option || typeof option !== "object" || Array.isArray(option)) {
			return false;
		}
		const opt = option as Record<string, unknown>;
		if (typeof opt.provider !== "string" || !opt.provider.trim()) {
			return false;
		}
		if (
			opt.platforms !== undefined &&
			(!Array.isArray(opt.platforms) ||
				opt.platforms.some((value) => typeof value !== "string"))
		) {
			return false;
		}
		if (opt.official !== undefined && typeof opt.official !== "boolean") {
			return false;
		}
	}
	return true;
}

/**
 * Generate platform statistics for analytics
 * Used by the stats API to provide platform distribution data
 */
export function calculatePlatformStats(
	applications: Array<{
		supportsLinux: boolean;
		supportsMacOS: boolean;
		supportsWindows: boolean;
	}>,
): { linux: number; macos: number; windows: number } {
	return applications.reduce(
		(stats, app) => ({
			linux: stats.linux + (app.supportsLinux ? 1 : 0),
			macos: stats.macos + (app.supportsMacOS ? 1 : 0),
			windows: stats.windows + (app.supportsWindows ? 1 : 0),
		}),
		{ linux: 0, macos: 0, windows: 0 },
	);
}

/**
 * Migration utility to update existing records
 * Use this to backfill platform support columns from JSON data
 */
export async function syncPlatformColumns(
	prisma: Database,
): Promise<{ updated: number; errors: number }> {
	let updated = 0;
	let errors = 0;

	try {
		// Get all applications with their platform data
		const applications = await prisma.orm.public.Application.select(
			"id",
			"platforms",
			"supportsLinux",
			"supportsMacOS",
			"supportsWindows",
		).all();

		// Update each application with correct platform support flags
		for (const app of applications) {
			try {
				const platformSupport = extractPlatformSupport(app.platforms);

				// Only update if there's a mismatch
				if (
					app.supportsLinux !== platformSupport.supportsLinux ||
					app.supportsMacOS !== platformSupport.supportsMacOS ||
					app.supportsWindows !== platformSupport.supportsWindows
				) {
					if (
						!(await prisma.orm.public.Application.where({
							id: app.id,
						}).updateFirst(platformSupport))
					)
						throw new Error("Application disappeared");
					updated++;
				}
			} catch (error) {
				console.error(`Error updating application ${app.id}:`, error);
				errors++;
			}
		}

		return { updated, errors };
	} catch (error) {
		console.error("Error in syncPlatformColumns:", error);
		throw error;
	}
}
