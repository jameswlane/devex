const REQUEST_ID_PATTERN = /^[A-Za-z0-9._:-]{1,128}$/;

export function isValidRequestId(candidate: unknown): candidate is string {
	return typeof candidate === "string" && REQUEST_ID_PATTERN.test(candidate);
}

/** Use the caller's x-request-id when it is well-formed, otherwise mint one. */
export function resolveRequestId(candidate?: string | null): string {
	return isValidRequestId(candidate) ? candidate : crypto.randomUUID();
}

/**
 * Resolve the current request's x-request-id header, falling back to a new UUID.
 *
 * `next/headers` is imported dynamically because `components/error-boundary.tsx`
 * (a client component) imports `lib/logger.ts`.
 */
export async function callerRequestId(): Promise<string> {
	try {
		const { headers } = await import("next/headers");
		return resolveRequestId((await headers()).get("x-request-id"));
	} catch {
		// `headers()` throws outside a Next.js request context (tests, scripts).
		return resolveRequestId();
	}
}
