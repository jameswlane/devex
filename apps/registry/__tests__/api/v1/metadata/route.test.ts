import { beforeEach, describe, expect, it } from "vitest";
import { db } from "@/__tests__/database";

beforeEach(async () => {
	const plugin = (
		name: string,
		type: string,
		platforms: string[],
		downloadCount = 0,
	) => ({
		name,
		description: name,
		type,
		platforms,
		downloadCount,
		githubPath: `packages/${name}`,
	});

	await db.orm.public.Plugin.createAll([
		plugin("desktop-gnome", "desktop", ["linux"], 5),
		plugin("desktop-kde", "desktop", ["linux"]),
		plugin("package-manager-apt", "package-manager", ["linux"], 9),
		plugin("tool-git", "tool", ["linux", "macos", "windows"]),
	]);
}, 60_000);

describe("GET /api/v1/metadata (Postgres)", () => {
	it("returns registry metadata derived from the plugins table", async () => {
		const { GET } = await import("@/app/api/v1/metadata/route");

		const response = await GET(new Request("http://localhost/api/v1/metadata"));
		const body = await response.json();

		expect(response.status).toBe(200);
		expect(body.total_plugins).toBe(4);
		expect(body.platforms).toContain("macos");
		expect(body.platforms).not.toContain("darwin");
		expect(body.desktop_environments).toEqual(["gnome", "kde"]);
		expect(body.plugin_types).toEqual({
			desktop: 2,
			"package-manager": 1,
			tool: 1,
		});
		expect(body.platform_statistics).toEqual([
			{ platform: "linux", count: 4 },
			{ platform: "macos", count: 1 },
			{ platform: "windows", count: 1 },
		]);
		expect(
			body.statistics.most_downloaded.map((p: { name: string }) => p.name),
		).toEqual(["package-manager-apt", "desktop-gnome"]);
	});

	it("ignores non-list categories and desktops and non-string entries", async () => {
		await db.orm.public.Plugin.createAll([
			{
				name: "tool-bad-cat-string",
				description: "string category",
				type: "tool",
				platforms: ["linux"],
				supports: { categories: "tools" },
			},
			{
				name: "tool-bad-cat-bool",
				description: "boolean category",
				type: "tool",
				platforms: ["linux"],
				supports: { categories: true },
			},
			{
				name: "tool-mixed-cat",
				description: "mixed category",
				type: "tool",
				platforms: ["linux"],
				supports: { categories: ["editor", 5] },
			},
			{
				name: "desktop-invalid-env",
				description: "string desktop",
				type: "desktop",
				platforms: ["linux"],
				supports: { desktops: "gnome" },
			},
			{
				name: "desktop-valid-env",
				description: "valid desktop list",
				type: "desktop",
				platforms: ["linux"],
				supports: { desktops: ["xfce"] },
			},
		]);

		const { GET } = await import("@/app/api/v1/metadata/route");

		const response = await GET(new Request("http://localhost/api/v1/metadata"));
		const body = await response.json();

		expect(response.status).toBe(200);
		expect(body.categories).toEqual({ editor: 1 });
		expect(body.desktop_environments).toEqual(["gnome", "kde", "xfce"]);
	});
});
