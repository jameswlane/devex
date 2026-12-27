import { formatErrorMessage, NetworkError } from "../utils/error-handling";

const REGISTRY_URL = "https://registry.devex.sh/api/v1/registry";
const PAGE_SIZE = 100; // The registry's maximum
const TIMEOUT_MS = 10_000;

const RESOURCES = ["applications", "plugins", "configs", "stacks"] as const;

export type RegistryData = Record<(typeof RESOURCES)[number], any[]> & {
	stats?: { total?: any; platforms?: any };
};

async function fetchPage(page: number, signal: AbortSignal): Promise<any> {
	const response = await fetch(
		`${REGISTRY_URL}?limit=${PAGE_SIZE}&page=${page}`,
		{
			next: { revalidate: 300 }, // Next.js cache for 5 minutes
			signal,
		},
	);
	if (!response.ok) {
		throw new NetworkError(`Registry request failed: ${response.status}`);
	}
	return response.json();
}

/**
 * Loads every page of the registry. Throws a NetworkError if any page fails,
 * so callers never mistake a partial or empty list for the whole registry.
 */
export async function fetchRegistry(): Promise<RegistryData> {
	try {
		const signal = AbortSignal.timeout(TIMEOUT_MS);
		const first = await fetchPage(1, signal);
		const totalPages: number = first.pagination?.totalPages ?? 1;
		const rest = await Promise.all(
			Array.from({ length: Math.max(totalPages - 1, 0) }, (_, index) =>
				fetchPage(index + 2, signal),
			),
		);

		const items = (resource: (typeof RESOURCES)[number]): any[] =>
			[first, ...rest].flatMap((page) =>
				Object.values((page.data ?? page)[resource] ?? {}),
			);

		return {
			applications: items("applications"),
			plugins: items("plugins"),
			configs: items("configs"),
			stacks: items("stacks"),
			stats: first.stats,
		};
	} catch (error) {
		if (error instanceof NetworkError) throw error;
		throw new NetworkError(
			`Registry request failed: ${formatErrorMessage(error)}`,
		);
	}
}
