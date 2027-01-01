export const catalog = [
	{ name: "Go", description: "Go programming language", tool: "go" },
	{ name: "git", description: "Version control" },
	{ name: "tmux", description: "Terminal multiplexer" },
	{ name: "ripgrep", description: "Fast text search" },
	{ name: "curl", description: "Transfer files and data" },
	{
		name: "Python",
		description: "Python programming language",
		tool: "python",
	},
	{ name: "Rust", description: "Rust programming language", tool: "rust" },
	{ name: "fzf", description: "Fuzzy finder" },
	{ name: "zsh", description: "Interactive shell" },
	{ name: "wget", description: "File downloader" },
] as const;

export type AppName = (typeof catalog)[number]["name"];
export type Setup = {
	name: string;
	platform: "ubuntu" | "debian";
	apps: AppName[];
	tags: string[];
};
export const examples: Setup[] = [
	{
		name: "Go workstation",
		platform: "ubuntu",
		apps: ["Go", "git", "tmux", "ripgrep", "curl"],
		tags: ["backend", "work"],
	},
	{
		name: "Python development",
		platform: "debian",
		apps: ["Python", "git", "fzf"],
		tags: ["python"],
	},
	{
		name: "Minimal terminal",
		platform: "ubuntu",
		apps: ["zsh", "tmux", "fzf", "git"],
		tags: ["shell"],
	},
];
export function entry(name: AppName) {
	const app = catalog.find((item) => item.name === name);
	if (!app) throw new Error("Unsupported application");
	return app;
}
export function toYaml(setup: Setup) {
	const lines = ["applications:"];
	for (const name of setup.apps) {
		const app = entry(name);
		lines.push(`  - name: ${name}`, "    install:");
		if ("tool" in app) {
			lines.push(
				"      - provider: mise",
				"        mise:",
				"          tools:",
				`            - tool: ${app.tool}`,
				"              version: latest",
			);
		} else {
			lines.push(
				"      - provider: apt",
				`        platforms: [${setup.platform}]`,
				"        apt:",
				`          packages: [${name}]`,
			);
		}
	}
	return `${lines.join("\n")}\n`;
}

export const storageKey = "devex.workspace";
export function snapshot(setups: Setup[]) {
	return JSON.stringify({ version: 1, setups });
}

function isRecord(value: unknown): value is Record<string, unknown> {
	return typeof value === "object" && value !== null && !Array.isArray(value);
}
function validSetup(value: unknown): value is Setup {
	if (!isRecord(value)) return false;
	const { name, platform, tags, apps } = value;
	return (
		Object.keys(value).length === 4 &&
		typeof name === "string" &&
		name.length > 0 &&
		name === name.trim() &&
		name.length <= 60 &&
		(platform === "ubuntu" || platform === "debian") &&
		Array.isArray(tags) &&
		tags.length <= 6 &&
		new Set(tags).size === tags.length &&
		tags.every((t) => typeof t === "string" && /^[\w-]{1,20}$/.test(t)) &&
		Array.isArray(apps) &&
		apps.length <= catalog.length &&
		new Set(apps).size === apps.length &&
		apps.every((n) => catalog.some((a) => a.name === n))
	);
}

export function restore(raw: string): Setup[] {
	const data: unknown = JSON.parse(raw);
	if (
		!isRecord(data) ||
		data.version !== 1 ||
		!Array.isArray(data.setups) ||
		!data.setups.length ||
		data.setups.length > 50 ||
		!data.setups.every(validSetup) ||
		new Set(data.setups.map((s) => s.name.toLowerCase())).size !==
			data.setups.length
	) {
		throw new Error("Unsupported or damaged backup");
	}
	return data.setups;
}
