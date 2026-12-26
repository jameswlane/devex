const SUPPORTS_LIST_KEYS = ["categories", "desktops", "distributions"] as const;

export type SupportsListKey = (typeof SUPPORTS_LIST_KEYS)[number];

function isPlainObject(value: unknown): value is Record<string, unknown> {
	return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function supportsList(
	supports: unknown,
	key: SupportsListKey,
): string[] {
	if (!isPlainObject(supports)) {
		return [];
	}
	const value = supports[key];
	return Array.isArray(value)
		? value.filter((entry): entry is string => typeof entry === "string")
		: [];
}

export function supportsError(supports: unknown): string | undefined {
	if (!isPlainObject(supports)) {
		return "supports must be an object";
	}
	for (const key of SUPPORTS_LIST_KEYS) {
		const value = supports[key];
		if (value === undefined) {
			continue;
		}
		if (
			!Array.isArray(value) ||
			value.some((entry) => typeof entry !== "string")
		) {
			return `supports.${key} must be a list of strings`;
		}
	}
	return undefined;
}
