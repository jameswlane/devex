/**
 * Catalog v2 platform documents for applications.
 *
 * The sync stores each application's `install` option list and app-level base
 * fields (`depends_on`, `conflicts`, `hooks`, `verify`, `system_requirements`,
 * `config_files`, `themes`, `sandbox_prerequisites`, `setup_hint`) inside the
 * `platforms` JSON column, and every API response serves that document
 * unchanged so list, detail, and registry responses all use the same shape.
 */

export type InstallOptionDocument = Record<string, unknown> & {
	provider: string;
	platforms?: string[];
};

export type PlatformDocuments = Record<string, unknown> & {
	install: InstallOptionDocument[];
};

/** YAML catalog keys the sync reads for one application. */
export interface ApplicationYaml {
	install?: unknown;
	depends_on?: unknown;
	conflicts?: unknown;
	hooks?: unknown;
	verify?: unknown;
	system_requirements?: unknown;
	config_files?: unknown;
	themes?: unknown;
	sandbox_prerequisites?: unknown;
	setup_hint?: unknown;
	desktop_environments?: unknown;
}

const APP_LEVEL_FIELDS = [
	"depends_on",
	"conflicts",
	"hooks",
	"verify",
	"system_requirements",
	"config_files",
	"themes",
	"sandbox_prerequisites",
	"setup_hint",
] as const;

function isObject(value: unknown): value is Record<string, unknown> {
	return typeof value === "object" && value !== null && !Array.isArray(value);
}

function osFamilyForPlatformSpec(
	spec: string,
): "linux" | "macos" | "windows" | null {
	const withoutArch = spec.split(/[/:]/)[0];
	const target = withoutArch.split("@")[0].trim().toLowerCase();
	if (!target) return null;
	if (target === "macos" || target === "darwin") return "macos";
	if (target === "windows") return "windows";
	return "linux";
}

function normalizeInstallOptions(value: unknown): InstallOptionDocument[] {
	if (!Array.isArray(value)) return [];
	return value.filter(
		(entry): entry is InstallOptionDocument =>
			isObject(entry) &&
			typeof entry.provider === "string" &&
			entry.provider.trim().length > 0,
	);
}

/** Builds the response platforms document from the stored JSON column. */
export function platformDocuments(platforms: unknown): PlatformDocuments {
	const stored = isObject(platforms) ? platforms : {};
	return {
		...stored,
		install: normalizeInstallOptions(stored.install),
	};
}

/**
 * Derives the supportsLinux/MacOS/Windows columns from a stored platforms
 * document. Every writer of `platforms` sets these columns through this helper,
 * so the platform filters and stats match the stored install options.
 */
export function platformSupportFlags(platforms: unknown) {
	const stored = isObject(platforms) ? platforms : {};
	const options = normalizeInstallOptions(stored.install);
	let supportsLinux = false;
	let supportsMacOS = false;
	let supportsWindows = false;

	for (const option of options) {
		if (!Array.isArray(option.platforms) || option.platforms.length === 0) {
			supportsLinux = true;
			supportsMacOS = true;
			supportsWindows = true;
			continue;
		}
		for (const raw of option.platforms) {
			if (typeof raw !== "string") continue;
			const family = osFamilyForPlatformSpec(raw);
			if (family === "linux") supportsLinux = true;
			else if (family === "macos") supportsMacOS = true;
			else if (family === "windows") supportsWindows = true;
		}
	}

	return {
		supportsLinux,
		supportsMacOS,
		supportsWindows,
	};
}

/** Builds the stored platform data for one YAML application definition. */
export function applicationPlatformData(app: ApplicationYaml) {
	const install = normalizeInstallOptions(app.install);
	const platforms: PlatformDocuments = { install };

	for (const field of APP_LEVEL_FIELDS) {
		if (app[field] !== undefined) {
			platforms[field] = app[field];
		}
	}

	const desktopEnvironments = Array.isArray(app.desktop_environments)
		? app.desktop_environments.filter(
				(value): value is string => typeof value === "string",
			)
		: [];

	return {
		platforms,
		...platformSupportFlags(platforms),
		desktopEnvironments,
	};
}
