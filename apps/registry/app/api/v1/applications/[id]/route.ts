import { type NextRequest, NextResponse } from "next/server";
import {
	platformDocuments,
	platformSupportFlags,
} from "@/lib/application-platforms";
import { ADMIN_API_KEY_ENV, withApiKey } from "@/lib/auth/require-api-key";
import { invalidateOnDataChange } from "@/lib/cache-invalidation";
import {
	missingMutationResponse,
	safeDatabase,
	withErrorHandling,
} from "@/lib/error-handler";
import { createApiError } from "@/lib/logger";
import { prisma } from "@/lib/prisma";

// GET /api/v1/applications/[id] - Get a specific application by name
async function handleGetApplication(
	request: NextRequest,
	{ params }: { params: Promise<{ id: string }> },
): Promise<NextResponse> {
	const { id: applicationName } = await params;

	const application = await safeDatabase(
		() =>
			prisma.orm.public.Application.where({ name: applicationName }).first(),
		{
			operation: "fetch-application",
			resource: "application",
			metadata: { name: applicationName },
		},
	);

	if (!application) {
		return createApiError("Application not found", 404);
	}

	const response = {
		...application,
		platforms: platformDocuments(application.platforms),
	};

	const cacheTags = [
		...(application.id ? [`application:${application.id}`] : []),
		"applications",
		"registry",
	];

	return NextResponse.json(response, {
		headers: {
			"Cache-Control": "public, max-age=60, must-revalidate",
			"Vercel-CDN-Cache-Control":
				"public, s-maxage=1200, stale-while-revalidate=1800",
			"Vercel-Cache-Tag": cacheTags.join(","),
			Vary: "Accept-Encoding",
		},
	});
}

// PUT /api/v1/applications/[id] - Update an application by name
async function handleUpdateApplication(
	request: NextRequest,
	{ params }: { params: Promise<{ id: string }> },
): Promise<NextResponse> {
	const { id: applicationName } = await params;
	const body = await request.json().catch(() => null);
	if (!body || typeof body !== "object") {
		return createApiError("Request body must be a valid JSON object", 400);
	}

	// Validate and sanitize input
	const updateData = {
		...(body.description && { description: body.description }),
		...(body.category && { category: body.category }),
		...(body.official !== undefined && { official: body.official }),
		...(body.default !== undefined && { default: body.default }),
		...(body.tags && { tags: body.tags }),
		...(body.desktopEnvironments && {
			desktopEnvironments: body.desktopEnvironments,
		}),
		...(body.platforms && {
			platforms: body.platforms,
			...platformSupportFlags(body.platforms),
		}),
	};

	const application = await safeDatabase(
		async () => {
			// Update the application by name
			const updated = await prisma.orm.public.Application.where({
				name: applicationName,
			}).updateFirst(updateData);
			if (!updated) return null;

			// Invalidate caches after successful update
			await invalidateOnDataChange("update", "application", updated.id);

			return updated;
		},
		{
			operation: "update-application",
			resource: "application",
			metadata: { name: applicationName },
		},
	);

	if (!application) {
		return missingMutationResponse(request, "update-application");
	}

	return NextResponse.json(application);
}

// DELETE /api/v1/applications/[id] - Delete an application by name
async function handleDeleteApplication(
	request: NextRequest,
	{ params }: { params: Promise<{ id: string }> },
): Promise<NextResponse> {
	const { id: applicationName } = await params;

	const result = await safeDatabase(
		async () => {
			// Delete the application by name
			const deleted = await prisma.orm.public.Application.where({
				name: applicationName,
			}).deleteFirst();
			if (!deleted) return null;

			// Invalidate caches after successful deletion
			await invalidateOnDataChange("delete", "application", deleted.id);

			return deleted;
		},
		{
			operation: "delete-application",
			resource: "application",
			metadata: { name: applicationName },
		},
	);

	if (!result) {
		return missingMutationResponse(request, "delete-application");
	}

	return NextResponse.json({
		success: true,
		message: "Application deleted successfully",
	});
}

// Export wrapped handlers with error handling
export const GET = withErrorHandling(handleGetApplication, "fetch-application");
export const PUT = withApiKey(
	ADMIN_API_KEY_ENV,
	withErrorHandling(handleUpdateApplication, "update-application"),
	{ action: "update-application", resourceType: "application" },
);
export const DELETE = withApiKey(
	ADMIN_API_KEY_ENV,
	withErrorHandling(handleDeleteApplication, "delete-application"),
	{ action: "delete-application", resourceType: "application" },
);
