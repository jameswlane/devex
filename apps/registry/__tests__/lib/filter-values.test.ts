import { describe, expect, it } from "vitest";
import { application, db, plugin, statements } from "@/__tests__/database";

import {
	distinctFilterValues,
	listApplicationCategories,
	listPluginTypes,
	matchFilterValue,
} from "@/lib/filter-values";

describe("filter values", () => {
	it("lists stored categories once each, ignoring case", async () => {
		await db.orm.public.Application.createAll(
			[
				"dependency",
				"Databases",
				"Dependency",
				"Development Tools",
				" ",
				"Dependency",
			].map((category, i) => ({ ...application(String(i)), category })),
		);
		await expect(listApplicationCategories()).resolves.toEqual([
			"Databases",
			"Dependency",
			"Development Tools",
		]);
		expect(statements.at(-1)).toMatch(
			/SELECT "applications"."category" AS "category" FROM .*PARTITION BY "applications"."category"/i,
		);
	});

	it("lists stored plugin types", async () => {
		await db.orm.public.Plugin.createAll(
			["package-manager", "desktop", "system"].map((type) => ({
				...plugin(type),
				type,
			})),
		);
		await expect(listPluginTypes()).resolves.toEqual([
			"desktop",
			"package-manager",
			"system",
		]);
	});

	it("matches input case-insensitively to the stored spelling", () => {
		const allowed = distinctFilterValues(["Databases", "system"]);
		expect(matchFilterValue("databases", allowed)).toBe("Databases");
		expect(matchFilterValue("  SYSTEM ", allowed)).toBe("system");
	});

	it("returns undefined for unknown or empty input", () => {
		expect(matchFilterValue("system-setup", ["system"])).toBeUndefined();
		expect(matchFilterValue("", ["system"])).toBeUndefined();
		expect(matchFilterValue(null, ["system"])).toBeUndefined();
	});
});
