import { randomUUID } from "node:crypto";
import { realpathSync } from "node:fs";
import {
	mkdir,
	readdir,
	readFile,
	rename,
	rm,
	writeFile,
} from "node:fs/promises";
import path from "node:path";
import { setTimeout } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { load } from "js-yaml";

const platforms = ["linux", "macos", "windows"];
const appLevelPlatformFields = [
	"depends_on",
	"conflicts",
	"hooks",
	"verify",
	"system_requirements",
	"config_files",
	"themes",
	"sandbox_prerequisites",
	"setup_hint",
];
const webRoot = fileURLToPath(new URL("../", import.meta.url));

async function yamlFiles(directory) {
	const entries = await readdir(directory, { withFileTypes: true });
	const files = await Promise.all(
		entries.map((entry) => {
			const target = path.join(directory, entry.name);
			if (entry.isDirectory()) return yamlFiles(target);
			return entry.isFile() && entry.name.endsWith(".yaml") ? [target] : [];
		}),
	);
	return files.flat().sort();
}

function optionalBoolean(config, field) {
	if (Object.hasOwn(config, field) && typeof config[field] !== "boolean") {
		throw new Error(`${field} must be a boolean`);
	}
}

function osFamilyForPlatformSpec(spec) {
	const withoutArch = spec.split(/[/:]/)[0];
	const target = withoutArch.split("@")[0].trim().toLowerCase();
	if (!target) return null;
	if (target === "macos" || target === "darwin") return "macos";
	if (target === "windows") return "windows";
	return "linux";
}

function supportedOSFamilies(installOptions) {
	const supported = { linux: false, macos: false, windows: false };
	for (const option of installOptions) {
		if (!Array.isArray(option.platforms) || option.platforms.length === 0) {
			supported.linux = true;
			supported.macos = true;
			supported.windows = true;
			continue;
		}
		for (const raw of option.platforms) {
			const family = osFamilyForPlatformSpec(raw);
			if (family) supported[family] = true;
		}
	}
	return supported;
}

function validateInstallOptions(install) {
	if (!Array.isArray(install) || install.length === 0) {
		throw new Error("application requires a nonempty install array");
	}
	for (const option of install) {
		if (!option || typeof option !== "object" || Array.isArray(option)) {
			throw new Error("install entry must be an object");
		}
		if (typeof option.provider !== "string" || !option.provider.trim()) {
			throw new Error("install entry requires a nonempty provider string");
		}
		if (
			Object.hasOwn(option, "platforms") &&
			(!Array.isArray(option.platforms) ||
				option.platforms.some((value) => typeof value !== "string"))
		) {
			throw new Error("install entry platforms must be an array of strings");
		}
		optionalBoolean(option, "official");
		optionalBoolean(option, "self_updating");
	}
	return install;
}

// Windows briefly denies replacing a file that another process is replacing or
// reading (EPERM, EACCES or EBUSY), so retry before reporting the error.
async function replaceFile(from, to) {
	for (let attempt = 1; ; attempt++) {
		try {
			return await rename(from, to);
		} catch (error) {
			const busy = ["EPERM", "EACCES", "EBUSY"].includes(error.code);
			if (process.platform !== "win32" || !busy || attempt === 10) throw error;
			await setTimeout(attempt * 10);
		}
	}
}

/** Generate the application catalog consumed by registry seeding. */
export async function generateTools({
	inputDirectory = path.resolve(webRoot, "../cli/config/applications"),
	outputDirectory = path.join(webRoot, "app/generated"),
} = {}) {
	const files = await yamlFiles(inputDirectory);
	if (files.length === 0) throw new Error("No application YAML files found");
	const tools = [];
	const names = new Set();
	for (const file of files) {
		try {
			const app = load(await readFile(file, "utf8"));
			for (const field of ["name", "description", "category"]) {
				if (typeof app?.[field] !== "string" || !app[field].trim()) {
					throw new Error(`application requires a nonempty ${field} string`);
				}
			}
			for (const field of ["tags", "desktop_environments"]) {
				if (
					Object.hasOwn(app, field) &&
					(!Array.isArray(app[field]) ||
						app[field].some((value) => typeof value !== "string"))
				) {
					throw new Error(`${field} must be an array of strings`);
				}
			}
			for (const field of ["official", "default"]) optionalBoolean(app, field);
			if (names.has(app.name))
				throw new Error(`Duplicate application: ${app.name}`);
			names.add(app.name);
			const install = validateInstallOptions(app.install);
			const platformData = { install };
			for (const field of appLevelPlatformFields) {
				if (Object.hasOwn(app, field) && app[field] !== undefined) {
					platformData[field] = app[field];
				}
			}
			tools.push({
				name: app.name,
				description: app.description,
				category: app.category,
				type: "application",
				official: app.official ?? false,
				default: app.default ?? false,
				platforms: platformData,
				tags: app.tags ?? [],
				desktopEnvironments: app.desktop_environments ?? [],
			});
		} catch (error) {
			throw new Error(`${file}: ${error.message}`, { cause: error });
		}
	}
	const counts = Object.fromEntries(
		platforms.map((platform) => [
			platform,
			tools.filter(
				(tool) => supportedOSFamilies(tool.platforms.install)[platform],
			).length,
		]),
	);
	const catalog = {
		tools,
		categories: [...new Set(tools.map((tool) => tool.category))].sort(),
		stats: {
			total: tools.length,
			applications: tools.length,
			plugins: 0,
			platforms: {
				...counts,
				total: Object.values(counts).reduce((a, b) => a + b, 0),
			},
		},
	};
	// Validate every source before replacing the previous catalog. No timestamps:
	// identical inputs must produce identical cached artifacts.
	await mkdir(outputDirectory, { recursive: true });
	const target = path.join(outputDirectory, "tools.json");
	const temporary = `${target}.${randomUUID()}.tmp`;
	try {
		await writeFile(temporary, `${JSON.stringify(catalog, null, 2)}\n`, {
			flag: "wx",
		});
		await replaceFile(temporary, target);
	} finally {
		await rm(temporary, { force: true });
	}
	return catalog;
}

if (
	process.argv[1] &&
	realpathSync(process.argv[1]) === fileURLToPath(import.meta.url)
) {
	generateTools().catch((error) => {
		console.error(error.message);
		process.exitCode = 1;
	});
}
