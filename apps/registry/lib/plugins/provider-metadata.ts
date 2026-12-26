import { stringList } from "@/lib/string-list";
/**
 * Provider metadata a plugin's metadata.yaml declares (#865). The CLI reads
 * install providers, their stack roles and requirements from these fields
 * instead of keeping its own list, so they are served under the same
 * snake_case names as the plugin manifest (`--plugin-info`).
 */
export interface ProviderMetadata {
	api_version: number | null;
	provides: string[];
	roles: string[];
	requires: string[];
}

/** The integer protocol version, or null when none or not an integer. */
export function apiVersionNumber(
	apiVersion: string | null | undefined,
): number | null {
	if (!apiVersion || !/^\d+$/.test(apiVersion.trim())) return null;
	const version = Number.parseInt(apiVersion.trim(), 10);
	// Clients decode api_version into an integer; a larger value would
	// break the whole registry response for them.
	return Number.isSafeInteger(version) ? version : null;
}

export function providerMetadata(row: {
	apiVersion: string | null;
	provides?: readonly (string | null)[] | null;
	roles?: readonly (string | null)[] | null;
	requires?: readonly (string | null)[] | null;
}): ProviderMetadata {
	return {
		api_version: apiVersionNumber(row.apiVersion),
		provides: stringList(row.provides),
		roles: stringList(row.roles),
		requires: stringList(row.requires),
	};
}
