import { beforeEach, describe, expect, it } from "vitest";
import { db } from "@/__tests__/database";

beforeEach(async () => {
	const plugin = (
		name: string,
		type: string,
		supports?: { desktops: string[] },
	) => ({
		name,
		description: name,
		type,
		platforms: ["linux"],
		githubPath: `packages/${name}`,
		...(supports ? { supports } : {}),
	});

	await db.orm.public.Plugin.createAll([
		plugin("desktop-gnome", "desktop"),
		plugin("desktop-kde", "desktop"),
		plugin("tool-shell", "tool"),
		plugin("tool-gnome-extras", "tool", { desktops: ["gnome"] }),
	]);
}, 60_000);

describe("GET /api/v1/plugins/query?desktop= (Postgres)", () => {
	const names = async (params: string) => {
		const { GET } = await import("@/app/api/v1/plugins/query/route");
		const response = await GET(
			new Request(`http://localhost/api/v1/plugins/query?${params}`),
		);
		expect(response.status).toBe(200);
		const body = await response.json();
		return body.plugins.map((p: { name: string }) => p.name).sort();
	};

	it("binds an OS with a closing brace and comma as one JSON key", async () => {
		const os = "linux},macos";
		await db.orm.public.Plugin.create({
			name: "odd-key",
			type: "tool",
			description: "odd",
			platforms: [],
			supports: { [os]: null },
		});
		expect(await names(`os=${encodeURIComponent(os)}`)).toEqual(["odd-key"]);
	});
	it("matches the desktop plugin by name and plugins that list the desktop", async () => {
		expect(await names("desktop=gnome")).toEqual([
			"desktop-gnome",
			"tool-gnome-extras",
		]);
	});

	it("matches the desktop name case-insensitively", async () => {
		expect(await names("desktop=KDE")).toEqual(["desktop-kde"]);
	});

	it("returns nothing for an unknown desktop", async () => {
		expect(await names("desktop=sway")).toEqual([]);
	});

	it.each(["gno_e", "%"])("matches desktop=%s literally", async (desktop) => {
		expect(await names(`desktop=${encodeURIComponent(desktop)}`)).toEqual([]);
	});

	it.each(["tool_shell", "%"])(
		"matches q=%s literally without LIKE wildcards",
		async (q) => {
			expect(await names(`q=${encodeURIComponent(q)}`)).toEqual([]);
		},
	);

	it("finds a literal underscore and backslash in q case-insensitively", async () => {
		const name = "tool_literal\\";
		await db.orm.public.Plugin.create({
			name,
			type: "tool",
			description: "literal",
			platforms: ["linux"],
		});
		expect(await names(`q=${encodeURIComponent("L_LITERAL\\")}`)).toEqual([
			name,
		]);
	});
});
